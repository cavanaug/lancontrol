package netgearhtml

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const (
	membershipPath   = "/switching/dot1q/vlan_port_cfg.html"
	membershipAction = "/switching/dot1q/vlan_port_cfg_rw.html"
)

type lagMembershipBaseline struct {
	state  writeState
	groups []switches.LAG
}

func (d *device) mutateMembership(ctx context.Context, intent switches.VLANIntent, apply bool, baseline *lagMembershipBaseline) (switches.Result, error) {
	before, err := d.readWriteState(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	index := before.vlanIndex(intent.ID)
	var oldVLAN switches.VLAN
	if index >= 0 {
		oldVLAN = before.vlans[index]
	}
	if err := intent.CheckBaseline(oldVLAN); err != nil {
		return switches.Result{}, err
	}
	if index < 0 {
		return switches.Result{}, switches.ErrNotFound
	}
	desired, affected, err := before.planMembership(oldVLAN, intent, d.lagDraft)
	if err != nil {
		return switches.Result{}, err
	}
	result := switches.Result{Changed: len(affected) != 0, Before: oldVLAN, After: desired}
	if !result.Changed {
		return result, nil
	}
	logicalChange := hasLogicalMemberChange(affected)
	var groups []switches.LAG
	if logicalChange {
		groups, err = d.liveLAGGroups(ctx)
		if err != nil {
			return switches.Result{}, err
		}
		if err := before.checkMembershipPorts(affected, groups); err != nil {
			return switches.Result{}, err
		}
	}
	if baseline != nil && (!baseline.state.sameConfig(before) || !sameLAGConfiguration(baseline.groups, groups) ||
		!sameLAGMemberVLANs(baseline.state, before, affected, baseline.groups)) {
		return switches.Result{}, fmt.Errorf("%w: NETGEAR LAG or VLAN state changed before membership validation", switches.ErrConflict)
	}
	current, err := d.readWriteState(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if !before.sameConfig(current) {
		return switches.Result{}, fmt.Errorf("%w: NETGEAR configuration changed during validation", switches.ErrConflict)
	}
	form, err := d.membershipView(ctx, intent.ID)
	if err != nil {
		return switches.Result{}, err
	}
	if err := matchMembershipForm(form, oldVLAN); err != nil {
		return switches.Result{}, err
	}
	bitmap, _ := strings.CutSuffix(form.Get("hiddenMem"), ",")
	slots := strings.Split(bitmap, ",")
	if baseline != nil {
		// Apply submits the whole bitmap. A multi-step operation must pin
		// untouched slots too, since a stale slot could change another port.
		for i, port := range current.ports {
			if !sameMembershipSlot(slots[i], membershipSlot(oldVLAN, port.Port)) {
				return switches.Result{}, fmt.Errorf("%w: NETGEAR membership bitmap disagrees with port inventory", switches.ErrConflict)
			}
		}
	}
	for _, index := range affected {
		label := current.ports[index].Port
		if !sameMembershipSlot(slots[index], membershipSlot(oldVLAN, label)) {
			return switches.Result{}, errors.New("NETGEAR membership bitmap disagrees with port inventory")
		}
		slots[index] = membershipSlot(desired, label)
	}
	if logicalChange {
		fresh, err := d.liveLAGGroups(ctx)
		if err != nil {
			return switches.Result{}, err
		}
		if !sameLAGConfiguration(groups, fresh) || !sameLAGMemberVLANs(before, current, affected, groups) {
			return switches.Result{}, fmt.Errorf("%w: NETGEAR LAG or member VLAN state changed during validation", switches.ErrConflict)
		}
	}
	status, err := d.loadPortStatusRows(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if !slices.EqualFunc(current.status, status, samePortConfiguration) {
		return switches.Result{}, fmt.Errorf("%w: NETGEAR port configuration changed after reading membership form", switches.ErrConflict)
	}
	current.status = status
	if err := current.checkMembershipPorts(affected, groups); err != nil {
		return switches.Result{}, err
	}
	if !apply {
		return result, nil
	}
	form.Set("hiddenMem", strings.Join(slots, ",")+",")
	form.Set("hiddenTagged", "")
	form.Set("hiddenUnTagged", "")
	form.Set("submt", "16")
	if err := ctx.Err(); err != nil {
		return switches.Result{}, err
	}
	response, writeErr := d.postChange(ctx, "Apply VLAN membership", membershipAction, membershipAction, form)
	actual, readErr := d.readWriteState(ctx)
	current.vlans[index] = desired
	if writeErr != nil || !membershipAck(response) || readErr != nil || !current.sameConfig(actual) {
		return switches.Result{}, fmt.Errorf("%w: could not verify NETGEAR VLAN membership", switches.ErrApplyUncertain)
	}
	native, err := d.membershipView(ctx, intent.ID)
	if err != nil || matchMembershipForm(native, desired) != nil || !sameMembershipBitmap(native.Get("hiddenMem"), slots) {
		return switches.Result{}, fmt.Errorf("%w: could not verify NETGEAR VLAN membership bitmap", switches.ErrApplyUncertain)
	}
	if logicalChange {
		fresh, err := d.liveLAGGroups(ctx)
		if err != nil || !sameLAGConfiguration(groups, fresh) ||
			!sameLAGMemberVLANs(current, actual, affected, groups) || actual.checkMembershipPorts(affected, fresh) != nil {
			return switches.Result{}, fmt.Errorf("%w: could not verify NETGEAR LAG and member VLAN state", switches.ErrApplyUncertain)
		}
	}
	result.After = actual.vlans[index]
	return result, nil
}

func hasLogicalMemberChange(affected []int) bool {
	return slices.ContainsFunc(affected, func(index int) bool { return index >= physicalPorts })
}

func (s writeState) planMembership(before switches.VLAN, intent switches.VLANIntent, allowTaggedLAG bool) (switches.VLAN, []int, error) {
	desired := before
	if intent.Tagged != nil {
		desired.Tagged = *intent.Tagged
	}
	if intent.Untagged != nil {
		desired.Untagged = *intent.Untagged
	}
	seen := make(map[string]bool, len(desired.Tagged)+len(desired.Untagged))
	for _, members := range [][]string{desired.Tagged, desired.Untagged} {
		for _, port := range members {
			if interfaceNumber(port) == 0 || seen[port] {
				return switches.VLAN{}, nil, switches.ErrInvalidRequest
			}
			seen[port] = true
		}
	}
	ordered := desired
	ordered.Tagged, ordered.Untagged = []string{}, []string{}
	var affected []int
	for index, port := range s.ports {
		slot := membershipSlot(desired, port.Port)
		switch slot {
		case "1":
			ordered.Tagged = append(ordered.Tagged, port.Port)
		case "2":
			ordered.Untagged = append(ordered.Untagged, port.Port)
		}
		if old := membershipSlot(before, port.Port); slot != old {
			affected = append(affected, index)
			if index < physicalPorts || !allowTaggedLAG || old == "2" || slot == "2" {
				if err := s.checkPort(index); err != nil {
					return switches.VLAN{}, nil, err
				}
			}
			if port.PVID == before.ID && (old == "2" || old == "1" && slot == "0") {
				return switches.VLAN{}, nil, fmt.Errorf("%w: move NETGEAR port %s PVID before removing its current membership", switches.ErrConflict, port.Port)
			}
		}
	}
	if len(affected) == 0 {
		return ordered, nil, nil
	}
	if before.ID == 1 || before.ID == 4089 || before.ID == s.management {
		return switches.VLAN{}, nil, fmt.Errorf("%w: protected NETGEAR VLAN", switches.ErrConflict)
	}
	if err := s.checkStaticMembership(before.ID); err != nil {
		return switches.VLAN{}, nil, err
	}
	return ordered, affected, nil
}

func (s writeState) checkMembershipPorts(affected []int, groups []switches.LAG) error {
	for _, index := range affected {
		if index < physicalPorts {
			if err := s.checkPort(index); err != nil {
				return err
			}
			continue
		}

		id := s.ports[index].Port
		group := slices.IndexFunc(groups, func(group switches.LAG) bool { return group.ID == id })
		if group < 0 || len(groups[group].Members) < 2 {
			return fmt.Errorf("%w: NETGEAR LAG %s must have at least two configured members", switches.ErrConflict, id)
		}
		for _, member := range groups[group].Members {
			port := s.status[interfaceNumber(member)-1]
			if port.kind != "Trunk Member" || port.LinkUp == nil {
				return fmt.Errorf("%w: NETGEAR LAG member %s or its link state is unconfirmed", switches.ErrConflict, member)
			}
		}
	}
	return nil
}

func sameLAGConfiguration(before, after []switches.LAG) bool {
	return slices.EqualFunc(before, after, func(a, b switches.LAG) bool {
		return a.ID == b.ID && a.Mode == b.Mode && slices.Equal(a.Members, b.Members)
	})
}

func sameLAGMemberVLANs(before, after writeState, affected []int, groups []switches.LAG) bool {
	for _, index := range affected {
		if index < physicalPorts {
			continue
		}
		id := before.ports[index].Port
		for _, group := range groups {
			if group.ID != id {
				continue
			}
			for _, member := range group.Members {
				i := interfaceNumber(member) - 1
				if !reflect.DeepEqual(before.ports[i], after.ports[i]) {
					return false
				}
			}
		}
	}
	return true
}

func (s writeState) checkStaticMembership(id int) error {
	for _, port := range s.ports {
		if !port.membershipKnown || slices.Contains(port.forbidden, id) || slices.Contains(port.dynamic, id) {
			return fmt.Errorf("%w: NETGEAR VLAN membership is dynamic, forbidden, or unverified", switches.ErrConflict)
		}
	}
	return nil
}

func membershipSlot(vlan switches.VLAN, port string) string {
	switch {
	case slices.Contains(vlan.Tagged, port):
		return "1"
	case slices.Contains(vlan.Untagged, port):
		return "2"
	default:
		return "0"
	}
}

func sameMembershipSlot(a, b string) bool {
	return a == b || a == "0" && b == "3" || a == "3" && b == "0"
}

func sameMembershipBitmap(bitmap string, expected []string) bool {
	trimmed, ok := strings.CutSuffix(bitmap, ",")
	return ok && slices.EqualFunc(strings.Split(trimmed, ","), expected, sameMembershipSlot)
}

func (d *device) membershipView(ctx context.Context, id int) (url.Values, error) {
	page, err := d.page(ctx, "Read VLAN membership", membershipPath, loginPath, nil)
	if err != nil {
		return nil, err
	}
	form, err := membershipForm(page)
	if err != nil {
		return nil, err
	}
	vid := strconv.Itoa(id)
	if form.Get("vlanId") != vid {
		// The stock selector resets the two display-only lists and submits
		// submt=0. Apply is the distinct submt=16 operation.
		form.Set("vlanId", vid)
		form.Set("hiddenTagged", "")
		form.Set("hiddenUnTagged", "")
		page, err = d.page(ctx, "Select VLAN", membershipAction, membershipPath, form)
		if err != nil {
			return nil, err
		}
		form, err = membershipForm(page)
		if err != nil {
			return nil, err
		}
	}
	if form.Get("vlanId") != vid {
		return nil, errors.New("NETGEAR membership view returned the wrong VLAN")
	}
	return form, nil
}

func membershipAck(page *goquery.Document) bool {
	if page == nil {
		return false
	}
	form := page.Find(`form[action="` + membershipAction + `"]`)
	flag := form.Find(`input[type=hidden][name=err_flag]`)
	msg := form.Find(`input[type=hidden][name=err_msg]`)
	flagValue, _ := flag.Attr("value")
	msgValue, hasMsg := msg.Attr("value")
	return isPostForm(form) && flag.Length() == 1 && flagValue == "0" &&
		msg.Length() == 1 && hasMsg && msgValue == ""
}

func membershipForm(page *goquery.Document) (url.Values, error) {
	if !membershipAck(page) {
		return nil, errors.New("NETGEAR did not return a valid VLAN membership form")
	}
	form := page.Find(`form[action="` + membershipAction + `"]`)
	token, err := csrfToken(form)
	if err != nil {
		return nil, err
	}
	values := url.Values{"CSRFToken": {token}}
	for _, name := range []string{
		"vlan_name", "vlan_type", "err_msg", "hiddenTagged", "hiddenUnTagged", "hiddenMem", "submt",
		"cncel", "port_id", "selectedPorts", "ignoreMouseUp", "mouseX", "mouseY", "processedClick", "unitRowState",
	} {
		input := form.Find(`input[name="` + name + `"]`)
		value, ok := input.Attr("value")
		if input.Length() != 1 || !ok || input.Is("[disabled]") {
			return nil, errors.New("incomplete NETGEAR VLAN membership form")
		}
		values.Set(name, value)
	}
	for _, name := range []string{"vlanId", "select"} {
		option := form.Find(`select[name="` + name + `"] > option[selected]`)
		value, ok := option.Attr("value")
		if option.Length() != 1 || !ok {
			return nil, errors.New("incomplete NETGEAR VLAN membership selector")
		}
		values.Set(name, value)
	}
	bitmap, trailing := strings.CutSuffix(values.Get("hiddenMem"), ",")
	slots := strings.Split(bitmap, ",")
	if values.Get("submt") != "0" || values.Get("port_id") != "0" || values.Get("unitRowState") != "1" ||
		values.Get("select") != "UntagAll" || vlanNumber(values.Get("vlanId")) == 0 || !trailing ||
		len(slots) != physicalPorts+logicalPorts || slices.ContainsFunc(slots, func(slot string) bool {
		return slot != "0" && slot != "1" && slot != "2" && slot != "3"
	}) {
		return nil, errors.New("unqualified NETGEAR VLAN membership form")
	}
	return values, nil
}

func matchMembershipForm(form url.Values, vlan switches.VLAN) error {
	if form.Get("vlan_type") != "Static" {
		return fmt.Errorf("%w: NETGEAR VLAN is not static", switches.ErrConflict)
	}
	if form.Get("vlan_name") != vlan.Name ||
		!sameMembershipList(form.Get("hiddenTagged"), vlan.Tagged) ||
		!sameMembershipList(form.Get("hiddenUnTagged"), vlan.Untagged) {
		return fmt.Errorf("%w: NETGEAR membership form disagrees with VLAN status", switches.ErrConflict)
	}
	return nil
}

func sameMembershipList(native string, expected []string) bool {
	if native == "" {
		return len(expected) == 0
	}
	trimmed, ok := strings.CutSuffix(native, ",")
	if !ok {
		return false
	}
	wanted := make([]string, 0, len(expected))
	for _, label := range expected {
		if n := interfaceNumber(label); n <= physicalPorts {
			wanted = append(wanted, "0/"+strconv.Itoa(n))
		} else {
			wanted = append(wanted, "3/"+strconv.Itoa(n-physicalPorts))
		}
	}
	actual := strings.Split(trimmed, ",")
	slices.Sort(wanted)
	slices.Sort(actual)
	return slices.Equal(actual, wanted)
}
