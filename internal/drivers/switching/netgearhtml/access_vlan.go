package netgearhtml

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const logicalVLANWarning = "NETGEAR marks the previous VLAN forbidden on this LAG; removing this assignment does not clear the exclusion"

func (d *device) supportsLogicalAccessVLAN(ctx context.Context) bool {
	return d.lagDraft && !d.verifiedOnly && !webmgmt.VerifiedOnly(ctx) &&
		d.identity.Boot == rebootBootloader && d.serial != ""
}

func (d *device) AccessVLANs(ctx context.Context) ([]switches.AccessVLAN, error) {
	if !d.supportsLogicalAccessVLAN(ctx) {
		return nil, switches.ErrUnsupported
	}
	ports, err := d.portVLANRows(ctx)
	if err != nil {
		return nil, err
	}
	slots, err := d.lagSlots(ctx)
	if err != nil {
		return nil, err
	}
	groups, err := d.LinkAggregation(ctx)
	if err != nil {
		return nil, err
	}
	rows := make([]switches.AccessVLAN, 0, len(groups))
	for _, group := range groups {
		index := interfaceNumber(group.ID) - 1
		if len(group.Members) >= 2 && slots[index-physicalPorts].status.Admin == "Enabled" &&
			isLogicalAccessPort(ports[index]) && ports[index].PVID != 4089 && len(ports[index].forbidden) <= 1 {
			rows = append(rows, switches.AccessVLAN{Port: group.ID, VLAN: ports[index].PVID})
		}
	}
	return rows, nil
}

func isLogicalAccessPort(port portVLANRow) bool {
	return port.membershipKnown && slices.Equal(port.untagged, []int{port.PVID}) &&
		len(port.tagged) == 0 && len(port.dynamic) == 0 &&
		(port.Admission == "All" || port.Admission == "Untagged Only")
}

func (s writeState) accessVLAN(port int) switches.AccessVLAN {
	return switches.AccessVLAN{Port: s.ports[port].Port, VLAN: s.ports[port].PVID}
}

func (s changeSetState) planLogicalAccessVLAN(change changeSetStep, intent *switches.AccessVLAN, seen map[int]changeSetPortFields) (changeSetStep, error) {
	if intent == nil || intent.VLAN < 1 || intent.VLAN > 4093 || intent.VLAN == 4089 {
		return change, switches.ErrInvalidRequest
	}
	index := interfaceNumber(intent.Port) - 1
	if index < physicalPorts {
		return change, switches.MissingCapability("logical access VLAN")
	}
	if seen[index]&changeSetPVID != 0 {
		return change, fmt.Errorf("%w: NETGEAR change set repeats a LAG VLAN setting", switches.ErrConflict)
	}
	seen[index] |= changeSetPVID
	port := s.ports[index]
	if len(s.logical) != logicalPorts || s.logical[index-physicalPorts].status.Admin != "Enabled" ||
		!isLogicalAccessPort(port) || port.PVID == 4089 {
		return change, fmt.Errorf("%w: NETGEAR requires an enabled LAG with one static untagged VLAN matching its PVID", switches.ErrConflict)
	}
	if err := s.checkMembershipPorts([]int{index}, s.lags); err != nil {
		return change, err
	}
	change.preview.Before, change.preview.After = s.accessVLAN(index), *intent
	if port.PVID == intent.VLAN {
		return change, nil
	}
	// The captured native form can restore the previous VLAN when it is
	// forbidden. Do not submit a replacement list with any other exclusions.
	if len(port.forbidden) != 0 && !slices.Equal(port.forbidden, []int{intent.VLAN}) {
		return change, fmt.Errorf("%w: NETGEAR LAG has another forbidden VLAN", switches.ErrConflict)
	}
	from, to := s.vlanIndex(port.PVID), s.vlanIndex(intent.VLAN)
	if from < 0 || to < 0 {
		return change, switches.ErrNotFound
	}
	if membershipSlot(s.vlans[to], port.Port) != "0" {
		return change, fmt.Errorf("%w: NETGEAR destination has conflicting LAG membership", switches.ErrConflict)
	}
	if !s.hasAlternateLogicalVLANManagement(index, s.lags) {
		return change, fmt.Errorf("%w: no other active standalone untagged management port", switches.ErrConflict)
	}

	after := s.writeState
	after.vlans, after.ports = slices.Clone(s.vlans), slices.Clone(s.ports)
	after.vlans[from].Untagged = slices.DeleteFunc(slices.Clone(s.vlans[from].Untagged), func(member string) bool { return member == port.Port })
	group := s.lags[slices.IndexFunc(s.lags, func(group switches.LAG) bool { return group.ID == port.Port })]
	// VLAN Status suppresses the default assignment of a detached LAG.
	// The raw PVID table and bitmap still have to confirm the assignment.
	if intent.VLAN != 1 || len(group.ActiveMembers) != 0 {
		after.vlans[to].Untagged = append(slices.Clone(s.vlans[to].Untagged), port.Port)
		slices.SortFunc(after.vlans[to].Untagged, func(a, b string) int { return interfaceNumber(a) - interfaceNumber(b) })
	}
	desired := port
	desired.PVID, desired.untagged, desired.forbidden = intent.VLAN, []int{intent.VLAN}, []int{port.PVID}
	after.ports[index] = desired
	change.after, change.port = after, index
	change.xui = &xuiStep{
		path: pvidPath, item: "LAG access VLAN", after: after, lags: s.lags,
		form: logicalAccessVLANForm(port, desired), logicalAccess: true,
	}
	change.preview.Status = "planned"
	change.preview.Warnings = []string{logicalVLANWarning, changeSetPersistenceWarning}
	return change, nil
}

func (s writeState) hasAlternateLogicalVLANManagement(index int, groups []switches.LAG) bool {
	return s.ports[index].PVID != s.management || s.hasActiveStandaloneManagementPort(groups)
}

func (s writeState) hasActiveStandaloneManagementPort(groups []switches.LAG) bool {
	management := s.vlans[s.vlanIndex(s.management)]
	for i, status := range s.status {
		port := s.ports[i]
		if status.kind == "Normal" && status.LinkUp != nil && *status.LinkUp &&
			status.Enabled != nil && *status.Enabled && port.PVID == s.management &&
			port.membershipKnown && !slices.Contains(port.forbidden, s.management) && !slices.Contains(port.dynamic, s.management) &&
			port.Admission != "Tagged Only" && slices.Contains(management.Untagged, status.Port) {
			if !slices.ContainsFunc(groups, func(group switches.LAG) bool { return slices.Contains(group.Members, status.Port) }) {
				return true
			}
		}
	}
	return false
}

func logicalAccessVLANForm(old, desired portVLANRow) func(*goquery.Selection, url.Values) error {
	return func(form *goquery.Selection, values url.Values) error {
		row, prefix, err := findXUIRow(form.Find("table#tbl1"), "1_2", "1", old.Port)
		if err != nil {
			return err
		}
		if err := xuiRowValues(values, row, prefix, "1_2", "1", "4", "41", "42", "40", "5", "6", "10", "11", "12", "13", "14", "8"); err != nil {
			return err
		}
		prefix += "v_1_2_"
		oldPVID := strconv.Itoa(old.PVID)
		forbidden, err := numberList(values.Get(prefix+"13"), vlanNumber)
		if err != nil || !slices.Equal(forbidden, old.forbidden) ||
			values.Get(prefix+"4") != oldPVID || values.Get(prefix+"41") != oldPVID ||
			values.Get(prefix+"11") != oldPVID || values.Get(prefix+"42") != "None" ||
			values.Get(prefix+"12") != "None" || values.Get(prefix+"14") != "None" ||
			frameAdmission[values.Get(prefix+"5")] != old.Admission ||
			[2]string{values.Get(prefix + "6"), values.Get(prefix + "8")} != old.settings {
			return fmt.Errorf("%w: NETGEAR LAG VLAN form disagrees with native inventory", switches.ErrConflict)
		}
		values.Set(prefix+"4", strconv.Itoa(desired.PVID))
		values.Set(prefix+"41", strconv.Itoa(desired.PVID))
		values.Set(prefix+"40", "0")
		for key, value := range logicalPVIDView() {
			values[key] = value
		}
		return nil
	}
}

func logicalPVIDView() url.Values {
	return url.Values{
		"v_1_1_1_extn": {"LAG"}, "v_1_1_2": {"^Channel$"}, "inputBox_interface_1_1_2": {""},
		"v_1_3_1_extn": {"LAG"}, "inputBox_interface_1_3_2": {""},
	}
}

func (d *device) selectLogicalPVIDView(ctx context.Context, page *goquery.Document) (*goquery.Document, error) {
	token, err := csrfToken(page.Find(`form[action="` + pvidPath + `/a1"]`))
	if err != nil {
		return nil, err
	}
	values := logicalPVIDView()
	values.Set("CSRFToken", token)
	values.Set("v_g_1_2_40", "0")
	values.Set("submit_flag", "1")
	values.Set("submit_target", strings.TrimPrefix(pvidPath, "/"))
	values.Set("clazz_information", strings.TrimPrefix(pvidPath, "/"))
	values.Set("err_flag", "0")
	values.Set("err_msg", "")
	return d.page(ctx, "Select logical PVIDs", pvidPath+"/a1", pvidPath, values)
}

// The stock membership table distinguishes configured logical membership
// from VLAN Status, which can omit the configured VLAN of a detached LAG.
func (d *device) logicalVLANBitmapSlot(ctx context.Context, vlan switches.VLAN, index int) (string, error) {
	form, err := d.membershipView(ctx, vlan.ID)
	if err != nil {
		return "", err
	}
	kind := form.Get("vlan_type")
	if form.Get("vlan_name") != vlan.Name || kind != "Static" && (vlan.ID != 1 || kind != "Default") {
		return "", fmt.Errorf("%w: unqualified NETGEAR LAG VLAN membership form", switches.ErrConflict)
	}
	return strings.Split(form.Get("hiddenMem"), ",")[index], nil
}

func (d *device) checkLogicalVLANBitmaps(ctx context.Context, state writeState, index, source, target int) error {
	if !isLogicalAccessPort(state.ports[index]) {
		return fmt.Errorf("%w: NETGEAR LAG PVID and raw untagged membership disagree", switches.ErrConflict)
	}
	for _, vid := range []int{source, target} {
		vlan := state.vlans[state.vlanIndex(vid)]
		slot, err := d.logicalVLANBitmapSlot(ctx, vlan, index)
		if err != nil {
			return err
		}
		want := "0"
		if state.ports[index].PVID == vid {
			want = "2"
		}
		if !sameMembershipSlot(slot, want) {
			return fmt.Errorf("%w: NETGEAR LAG membership bitmap disagrees with its PVID", switches.ErrConflict)
		}
	}
	return nil
}
