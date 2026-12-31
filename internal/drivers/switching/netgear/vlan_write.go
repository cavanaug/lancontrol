package netgear

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
)

const staticVLAN = 2

type configuredVLAN struct {
	value switches.VLAN
	kind  int
}

type vlanWriteState struct {
	vlans    map[int]configuredVLAN
	ports    []switches.PortVLAN
	native   []portVLANRow
	reserved [3]int
	maxName  int
	limit    int
}

func (d *device) readVLANWriteState(ctx context.Context) (vlanWriteState, error) {
	var config struct {
		Management *int `json:"mgmtVid"`
		Voice      *int `json:"voiceVid"`
		Video      *int `json:"videoVid"`
		MaxName    int  `json:"maxlen"`
		Limit      int  `json:"maxvlans"`
		VLANs      []struct {
			ID   int `json:"vlan"`
			Name string
			Kind *int `json:"type"`
		}
	}
	if err := d.get(ctx, "vlan_conf", &config); err != nil {
		return vlanWriteState{}, err
	}
	if config.Management == nil || !validVID(*config.Management) ||
		!enumValue(config.Voice, 4095) || !enumValue(config.Video, 4095) ||
		config.MaxName < 1 || config.MaxName > 32 || config.Limit < 1 || len(config.VLANs) > config.Limit {
		return vlanWriteState{}, errors.New("incomplete NETGEAR VLAN configuration metadata")
	}
	vlans, ports, native, err := d.loadVLANViews(ctx)
	if err != nil {
		return vlanWriteState{}, err
	}
	if len(config.VLANs) != len(vlans) {
		return vlanWriteState{}, errors.New("NETGEAR VLAN configuration and status disagree")
	}
	for _, row := range native {
		if err := row.validateMembershipForm(); err != nil {
			return vlanWriteState{}, err
		}
	}
	state := vlanWriteState{
		vlans: make(map[int]configuredVLAN, len(vlans)), ports: ports, native: native,
		reserved: [3]int{*config.Management, *config.Voice, *config.Video},
		maxName:  config.MaxName, limit: config.Limit,
	}
	for _, vlan := range vlans {
		state.vlans[vlan.ID] = configuredVLAN{value: vlan}
	}
	for _, row := range config.VLANs {
		entry, ok := state.vlans[row.ID]
		if !ok || entry.kind != 0 || row.Kind == nil || *row.Kind <= 0 || entry.value.Name != row.Name {
			return vlanWriteState{}, errors.New("NETGEAR VLAN configuration and status disagree")
		}
		entry.kind = *row.Kind
		state.vlans[row.ID] = entry
	}
	return state, nil
}

func (s vlanWriteState) equal(other vlanWriteState) bool {
	return s.reserved == other.reserved && s.maxName == other.maxName && s.limit == other.limit &&
		slices.Equal(s.ports, other.ports) && slices.EqualFunc(s.native, other.native, sameVLANPortSettings) &&
		maps.EqualFunc(s.vlans, other.vlans, func(a, b configuredVLAN) bool {
			return a.kind == b.kind && a.value.Name == b.value.Name &&
				slices.Equal(a.value.Tagged, b.value.Tagged) && slices.Equal(a.value.Untagged, b.value.Untagged)
		})
}

func sameVLANPortSettings(a, b portVLANRow) bool {
	// Membership is compared against the named VLAN inventory.
	a.Members, a.Tagged, a.Untagged = nil, nil, nil
	b.Members, b.Tagged, b.Untagged = nil, nil, nil
	return reflect.DeepEqual(a, b)
}

func (s vlanWriteState) replace(vlan switches.VLAN) vlanWriteState {
	s.vlans = maps.Clone(s.vlans)
	s.vlans[vlan.ID] = configuredVLAN{value: vlan, kind: staticVLAN}
	return s
}

func (s vlanWriteState) result(vid int) any {
	row, ok := s.vlans[vid]
	if !ok {
		return nil
	}
	vlan := row.value
	vlan.Tagged = append([]string{}, vlan.Tagged...)
	vlan.Untagged = append([]string{}, vlan.Untagged...)
	return vlan
}

type configurationStep[T any] struct {
	command string
	form    url.Values
	after   T
}

func (d *device) mutateVLAN(ctx context.Context, request switches.Mutation, apply bool, token string) (switches.Result, error) {
	if request.VLAN == nil || request.VLAN.ID < 1 || request.VLAN.ID > 4093 {
		return switches.Result{}, switches.ErrInvalidRequest
	}
	before, err := d.readVLANWriteState(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if err := request.VLAN.CheckBaseline(before.vlans[request.VLAN.ID].value); err != nil {
		return switches.Result{}, err
	}
	steps, affected, err := d.planVLANWrite(before, request.Action, *request.VLAN)
	if err != nil {
		return switches.Result{}, err
	}
	after, err := runConfigurationSteps(ctx, d, before, steps, affected, apply, token, d.readVLANWriteState, vlanWriteState.equal)
	if err != nil {
		return switches.Result{}, err
	}
	return switches.Result{Changed: len(steps) != 0, Before: before.result(request.VLAN.ID), After: after.result(request.VLAN.ID)}, nil
}

func runConfigurationSteps[T any](ctx context.Context, d *device, before T, steps []configurationStep[T],
	affected []string, apply bool, token string, read func(context.Context) (T, error), equal func(T, T) bool) (T, error) {
	for i, step := range steps {
		if err := validateConfigurationStep(ctx, d, before, affected, token, read, equal); err != nil {
			return before, configurationError(i, err)
		}
		if !apply {
			return steps[len(steps)-1].after, nil
		}
		if err := ctx.Err(); err != nil {
			return before, configurationError(i, err)
		}
		actual, nextToken, err := writeConfigurationStep(ctx, d, step, token, read, equal)
		if err != nil {
			return before, err
		}
		token, before = nextToken, actual
	}
	return before, nil
}

func validateConfigurationStep[T any](ctx context.Context, d *device, before T, affected []string,
	token string, read func(context.Context) (T, error), equal func(T, T) bool) error {
	if !validFormToken(token) {
		return errors.New("NETGEAR did not issue a configuration form token")
	}
	if err := d.checkWritePorts(ctx, affected); err != nil {
		return err
	}
	current, err := read(ctx)
	if err != nil {
		return err
	}
	if !equal(before, current) {
		return fmt.Errorf("%w: NETGEAR configuration changed during validation", switches.ErrConflict)
	}
	return d.checkWritePorts(ctx, affected)
}

func writeConfigurationStep[T any](ctx context.Context, d *device, step configurationStep[T],
	token string, read func(context.Context) (T, error), equal func(T, T) bool) (T, string, error) {
	var ack struct{ Status, XSRF string }
	writeErr := d.postForm(ctx, step.command, step.form.Encode(), token, &ack)
	actual, readErr := read(ctx)
	if writeErr != nil || ack.Status != "ok" || readErr != nil || !equal(step.after, actual) {
		return actual, "", fmt.Errorf("%w: could not verify NETGEAR configuration change", switches.ErrApplyUncertain)
	}
	return actual, ack.XSRF, nil
}

func configurationError(completed int, err error) error {
	if completed > 0 {
		return fmt.Errorf("%w: %v", switches.ErrApplyUncertain, err)
	}
	return err
}

func (d *device) planVLANWrite(before vlanWriteState, action string, intent switches.VLANIntent) ([]configurationStep[vlanWriteState], []string, error) {
	old, exists := before.vlans[intent.ID]
	if intent.ID == 1 || slices.Contains(before.reserved[:], intent.ID) || (exists && old.kind != staticVLAN) {
		return nil, nil, fmt.Errorf("%w: protected or non-static NETGEAR VLAN", switches.ErrConflict)
	}
	switch action {
	case "delete":
		if !exists {
			return nil, nil, nil
		}
		if err := before.checkStaticMembership(intent.ID); err != nil {
			return nil, nil, err
		}
		for _, port := range before.ports {
			if port.PVID == intent.ID {
				return nil, nil, fmt.Errorf("%w: NETGEAR VLAN is in use as a PVID", switches.ErrConflict)
			}
		}
		affected, err := d.changedMembership(old.value, switches.VLAN{})
		if err != nil {
			return nil, nil, err
		}
		after := before
		after.vlans = maps.Clone(before.vlans)
		delete(after.vlans, intent.ID)
		form := url.Values{"selEntry": {strconv.Itoa(intent.ID)}, "name": {old.value.Name}}
		return []configurationStep[vlanWriteState]{{"vlan_confDel", form, after}}, affected, nil
	case "create":
		if exists || len(before.vlans) >= before.limit {
			return nil, nil, switches.ErrConflict
		}
		if intent.Name == nil {
			return nil, nil, switches.ErrInvalidRequest
		}
	case "update":
		if !exists {
			return nil, nil, switches.ErrNotFound
		}
	default:
		return nil, nil, switches.ErrInvalidRequest
	}

	desired := old.value
	desired.ID = intent.ID
	if intent.Name != nil {
		if !validName(*intent.Name, before.maxName) || *intent.Name == "" {
			return nil, nil, switches.ErrInvalidRequest
		}
		desired.Name = *intent.Name
	}
	if intent.Tagged != nil {
		desired.Tagged = *intent.Tagged
	}
	if intent.Untagged != nil {
		desired.Untagged = *intent.Untagged
	}
	if err := d.validateMembership(intent, desired); err != nil {
		return nil, nil, err
	}
	affected, err := d.changedMembership(old.value, desired)
	if err != nil {
		return nil, nil, err
	}
	for _, port := range before.ports {
		if port.PVID == intent.ID && slices.Contains(old.value.Untagged, port.Port) && !slices.Contains(desired.Untagged, port.Port) {
			return nil, nil, fmt.Errorf("%w: move the NETGEAR port PVID before removing its untagged membership", switches.ErrConflict)
		}
	}
	var steps []configurationStep[vlanWriteState]
	if !exists || old.value.Name != desired.Name {
		next := old.value
		next.ID, next.Name = desired.ID, desired.Name
		before = before.replace(next)
		command, field := "vlan_conf", "selEntry"
		if !exists {
			command, field = "vlan_confAdd", "vlan"
		}
		form := url.Values{field: {strconv.Itoa(next.ID)}, "name": {next.Name}}
		steps = append(steps, configurationStep[vlanWriteState]{command, form, before})
	}
	if len(affected) != 0 {
		if err := before.checkStaticMembership(desired.ID); err != nil {
			return nil, nil, err
		}
		form := url.Values{"vlan": {strconv.Itoa(desired.ID)}, "state": {"1"}}
		target := desired
		desired.Tagged, desired.Untagged = nil, nil
		// The native form includes every physical and LAG slot.
		for i, port := range d.portLabels {
			state := membershipCode(port, target)
			field := "vlan_"
			if i >= d.profile.ports {
				field = "vlanLag_"
			}
			form.Set(field+strconv.Itoa(i), state)
			if state == "2" {
				desired.Tagged = append(desired.Tagged, port)
			} else if state == "1" {
				desired.Untagged = append(desired.Untagged, port)
			}
		}
		steps = append(steps, configurationStep[vlanWriteState]{"vlan_membership", form, before.replace(desired)})
	}
	return steps, affected, nil
}

func (s vlanWriteState) checkStaticMembership(vid int) error {
	for _, port := range s.native {
		for _, list := range []*string{port.Dynamic, port.Forbidden} {
			if list == nil {
				return errors.New("incomplete NETGEAR dynamic or forbidden VLAN membership")
			}
			ids, err := vlanIDs(*list)
			if err != nil {
				return err
			}
			if slices.Contains(ids, vid) {
				return fmt.Errorf("%w: NETGEAR VLAN has dynamic or forbidden membership", switches.ErrConflict)
			}
		}
	}
	return nil
}

func validName(value string, max int) bool {
	return len(value) <= max && strings.TrimSpace(value) == value &&
		!strings.ContainsFunc(value, func(r rune) bool { return r < ' ' || r > '~' })
}

func (d *device) validateMembership(intent switches.VLANIntent, desired switches.VLAN) error {
	for _, members := range []*[]string{intent.Tagged, intent.Untagged} {
		if members == nil {
			continue
		}
		seen := make(map[string]bool, len(*members))
		for _, port := range *members {
			if !slices.Contains(d.portLabels[:d.profile.ports], port) || seen[port] {
				return switches.ErrInvalidRequest
			}
			seen[port] = true
		}
	}
	for _, port := range desired.Tagged {
		if slices.Contains(desired.Untagged, port) {
			return switches.ErrInvalidRequest
		}
	}
	return nil
}

func membershipCode(port string, vlan switches.VLAN) string {
	if slices.Contains(vlan.Tagged, port) {
		return "2"
	}
	if slices.Contains(vlan.Untagged, port) {
		return "1"
	}
	return "0"
}

func (d *device) changedMembership(before, after switches.VLAN) ([]string, error) {
	var affected []string
	for i, port := range d.portLabels {
		if slices.Contains(before.Tagged, port) != slices.Contains(after.Tagged, port) ||
			slices.Contains(before.Untagged, port) != slices.Contains(after.Untagged, port) {
			if i >= d.profile.ports {
				return nil, fmt.Errorf("%w: NETGEAR LAG membership cannot be changed", switches.ErrConflict)
			}
			affected = append(affected, port)
		}
	}
	return affected, nil
}

func (d *device) checkWritePorts(ctx context.Context, affected []string) error {
	if len(affected) == 0 {
		return nil
	}
	for lag := range d.profile.lags {
		ports, err := d.lagMembers(ctx, lag)
		if err != nil {
			return err
		}
		for i, port := range ports {
			if slices.Contains(affected, d.portLabels[i]) && (port.State == nil || *port.State != 0) {
				return fmt.Errorf("%w: NETGEAR port %s is a LAG member or its membership is unknown", switches.ErrConflict, d.portLabels[i])
			}
		}
	}
	ports, err := d.PortStatus(readsnapshot.Bypass(ctx))
	if err != nil {
		return err
	}
	for _, port := range ports {
		if slices.Contains(affected, port.Port) && port.LinkUp == nil {
			return fmt.Errorf("%w: NETGEAR port %s link state is unknown", switches.ErrConflict, port.Port)
		}
	}
	return nil
}
