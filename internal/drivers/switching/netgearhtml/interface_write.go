package netgearhtml

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

func (d *device) mutateInterface(ctx context.Context, serial string, intent switches.InterfaceIntent, apply bool) (switches.Result, error) {
	index := interfaceNumber(intent.Port) - 1
	if index >= physicalPorts {
		return d.mutateLAGDescription(ctx, intent, index-physicalPorts, apply)
	}
	if index < 0 {
		return switches.Result{}, switches.ErrInvalidRequest
	}
	before, err := d.readWriteState(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if err := intent.CheckBaseline(before.ports[index].PortVLAN); err != nil {
		return switches.Result{}, err
	}
	steps, err := before.planInterface(index, intent)
	if err != nil {
		return switches.Result{}, err
	}
	var warnings []string
	if len(steps) > 0 {
		if before.isLAGMemberAdmin(index, intent) {
			if !d.supportsLAGMemberAdmin(ctx) {
				return switches.Result{}, switches.MissingCapability("LAG member administrative state")
			}
			if err := d.checkQualifiedWriteIdentity(ctx, serial); err != nil {
				return switches.Result{}, err
			}
			groups, err := d.liveLAGGroups(ctx)
			if err != nil {
				return switches.Result{}, err
			}
			warning, err := before.qualifyLAGMemberAdmin(index, groups, &steps[0])
			if err != nil {
				return switches.Result{}, err
			}
			warnings = []string{warning}
		} else if err := before.checkPort(index); err != nil {
			return switches.Result{}, err
		}
	}
	after, err := d.runXUISteps(ctx, before, steps, []int{index}, apply)
	if err != nil {
		return switches.Result{Warnings: warnings}, err
	}
	return switches.Result{
		Changed:  len(steps) > 0,
		Before:   switches.InterfaceFromPort(before.ports[index].PortVLAN, before.status[index].PortStatus),
		After:    switches.InterfaceFromPort(after.ports[index].PortVLAN, after.status[index].PortStatus),
		Warnings: warnings,
	}, nil
}

func (d *device) supportsLAGMemberAdmin(ctx context.Context) bool {
	return d.identity.Boot == rebootBootloader && d.serial != "" && !d.verifiedOnly && !webmgmt.VerifiedOnly(ctx)
}

func (s writeState) isLAGMemberAdmin(index int, intent switches.InterfaceIntent) bool {
	return s.status[index].kind == "Trunk Member" && intent.Enabled != nil &&
		intent.PVID == nil && intent.Admission == nil && intent.Description == nil && intent.Isolated == nil && !intent.Force
}

func (s writeState) qualifyLAGMemberAdmin(index int, groups []switches.LAG, step *xuiStep) (string, error) {
	port := s.status[index]
	group := slices.IndexFunc(groups, func(group switches.LAG) bool { return slices.Contains(group.Members, port.Port) })
	if group < 0 || port.LinkUp == nil {
		return "", fmt.Errorf("%w: NETGEAR could not confirm EtherChannel membership or link state for %s", switches.ErrConflict, port.Port)
	}
	if !*step.after.status[index].Enabled {
		if err := s.checkLAGMemberShutdown(index, groups[group], groups); err != nil {
			return "", err
		}
	}
	step.lags, step.memberAdminLAG = groups, groups[group].ID
	return fmt.Sprintf("%s is a member of EtherChannel %s; changing its administrative state may interrupt traffic.", port.Port, step.memberAdminLAG), nil
}

func (s writeState) checkLAGMemberShutdown(index int, group switches.LAG, groups []switches.LAG) error {
	lag := s.ports[interfaceNumber(group.ID)-1]
	management := s.vlans[s.vlanIndex(s.management)]
	if !lag.membershipKnown {
		return fmt.Errorf("%w: NETGEAR could not confirm management VLAN membership for EtherChannel %s", switches.ErrConflict, group.ID)
	}
	// VLAN Status can omit a detached LAG. Include its configured VLANs
	// and PVID even when it is absent from the effective membership table.
	if lag.PVID != s.management && !slices.Contains(lag.tagged, s.management) &&
		!slices.Contains(lag.untagged, s.management) && !slices.Contains(lag.dynamic, s.management) &&
		membershipSlot(management, group.ID) == "0" {
		return nil
	}
	for _, member := range group.ActiveMembers {
		i := interfaceNumber(member) - 1
		port := s.status[i]
		if i != index && port.kind == "Trunk Member" && port.Enabled != nil && *port.Enabled &&
			port.LinkUp != nil && *port.LinkUp {
			return nil
		}
	}
	if s.hasActiveStandaloneManagementPort(groups) {
		return nil
	}
	return fmt.Errorf("%w: no confirmed alternate management path for EtherChannel %s", switches.ErrConflict, group.ID)
}

func (s writeState) planInterface(index int, intent switches.InterfaceIntent) ([]xuiStep, error) {
	oldVLAN := s.ports[index]
	vlan := oldVLAN
	if intent.PVID != nil {
		if *intent.PVID < 1 || *intent.PVID > 4093 || *intent.PVID == 4089 {
			return nil, switches.ErrInvalidRequest
		}
		vlan.PVID = *intent.PVID
	}
	nativeAdmission := ""
	if intent.Admission != nil {
		for native, label := range frameAdmission {
			if switches.NormalizeAdmission(label) == *intent.Admission {
				vlan.Admission, nativeAdmission = label, native
				break
			}
		}
		if nativeAdmission == "" {
			return nil, switches.ErrInvalidRequest
		}
	}
	var steps []xuiStep
	if oldVLAN.PVID != vlan.PVID || oldVLAN.Admission != vlan.Admission {
		indexVLAN := s.vlanIndex(vlan.PVID)
		if indexVLAN < 0 || !slices.Contains(s.vlans[indexVLAN].Untagged, intent.Port) {
			return nil, &switches.ConflictError{Reason: switches.ConflictPVIDMembership, VLAN: *intent.PVID, Message: fmt.Sprintf("NETGEAR PVID requires an existing untagged membership on %s", intent.Port)}
		}
		if !oldVLAN.membershipKnown || len(oldVLAN.dynamic) != 0 || len(oldVLAN.forbidden) != 0 {
			return nil, fmt.Errorf("%w: NETGEAR port has dynamic, forbidden, or unverified VLANs", switches.ErrConflict)
		}
		s.ports = slices.Clone(s.ports)
		s.ports[index] = vlan
		steps = append(steps, xuiStep{path: pvidPath, item: "port VLANs", after: s, form: portVLANForm(oldVLAN, vlan, nativeAdmission)})
	}
	old := s.status[index]
	desired := old
	if intent.Enabled != nil {
		enabled := *intent.Enabled
		desired.Enabled = &enabled
		desired.Admin = "Disable"
		if enabled {
			desired.Admin = "Enable"
		}
	}
	if intent.Description != nil {
		description := *intent.Description
		if !validInterfaceDescription(description) {
			return nil, switches.ErrInvalidRequest
		}
		desired.Description = &description
	}
	if !samePortConfiguration(old, desired) {
		s.status = slices.Clone(s.status)
		s.status[index] = desired
		steps = append(steps, xuiStep{path: statusPath, item: "port config", after: s, form: portSettingsForm(old, desired)})
	}
	return steps, nil
}

func validInterfaceDescription(description string) bool {
	return len(description) <= 64 && strings.TrimSpace(description) == description &&
		!strings.ContainsFunc(description, func(r rune) bool { return r < ' ' || r > '~' })
}

func physicalPortForm(values url.Values, form *goquery.Selection, port, searchColumn string, columns ...string) (string, error) {
	row, prefix, err := findXUIRow(form.Find("table#tbl1"), "1_2", "1", port)
	if err != nil {
		return "", err
	}
	if err := xuiRowValues(values, row, prefix, "1_2", columns...); err != nil {
		return "", err
	}
	values.Set("v_1_1_1_extn", "1")
	values.Set("v_1_1_1", "1")
	values.Set("v_1_1_2", "^Physical$")
	values.Set("v_1_3_1_extn", "1")
	values.Set("v_1_3_1", "1")
	values.Set("inputBox_interface_1_1_"+searchColumn, "")
	values.Set("inputBox_interface_1_3_"+searchColumn, "")
	return prefix + "v_1_2_", nil
}

func portVLANForm(old, desired portVLANRow, nativeAdmission string) func(*goquery.Selection, url.Values) error {
	return func(form *goquery.Selection, values url.Values) error {
		prefix, err := physicalPortForm(values, form, old.Port, "2", "1", "4", "41", "42", "40", "5", "6", "10", "11", "12", "13", "14", "8")
		if err != nil {
			return err
		}
		if vlanNumber(values.Get(prefix+"4")) != old.PVID || frameAdmission[values.Get(prefix+"5")] != old.Admission ||
			[2]string{values.Get(prefix + "6"), values.Get(prefix + "8")} != old.settings {
			return fmt.Errorf("%w: NETGEAR physical port VLAN form is stale", switches.ErrConflict)
		}
		tagged, taggedErr := numberList(values.Get(prefix+"42"), vlanNumber)
		members, memberErr := numberList(values.Get(prefix+"41"), vlanNumber)
		slices.Sort(tagged)
		expectedTagged := slices.Clone(old.tagged)
		slices.Sort(expectedTagged)
		expectedMembers := append(slices.Clone(old.tagged), old.untagged...)
		slices.Sort(expectedMembers)
		slices.Sort(members)
		if taggedErr != nil || memberErr != nil || !slices.Equal(tagged, expectedTagged) ||
			!slices.Equal(members, expectedMembers) || values.Get(prefix+"13") != "None" || values.Get(prefix+"14") != "None" {
			return fmt.Errorf("%w: NETGEAR physical port VLAN membership form disagrees with inventory", switches.ErrConflict)
		}
		values.Set(prefix+"4", strconv.Itoa(desired.PVID))
		if nativeAdmission != "" {
			values.Set(prefix+"5", nativeAdmission)
		}
		values.Set(prefix+"40", "0")
		values.Set("v_3_1_2", "Apply")
		return nil
	}
}

func portSettingsForm(old, desired portStatusRow) func(*goquery.Selection, url.Values) error {
	return func(form *goquery.Selection, values url.Values) error {
		prefix, err := physicalPortForm(values, form, old.Port, "null", "1", "2", "6", "7", "17", "18", "10", "11", "12", "20", "15", "16", "13")
		if err != nil {
			return err
		}
		link := values.Get(prefix + "10")
		if strings.TrimSpace(values.Get(prefix+"2")) != *old.Description || values.Get(prefix+"6") != old.Admin ||
			[3]string{values.Get(prefix + "7"), values.Get(prefix + "11"), values.Get(prefix + "12")} != old.settings ||
			link != "Link Down" && link != "Link Up" {
			return fmt.Errorf("%w: NETGEAR physical port form is stale or link state is unknown", switches.ErrConflict)
		}
		selector, hasSelector := xuiInput(form, "v_1_4_1")
		filter, hasFilter := xuiInput(form, "v_1_5_1")
		if !hasSelector || !hasFilter || interfaceNumber(selector) < 1 || interfaceNumber(selector) > physicalPorts || filter != "" {
			return errors.New("incomplete NETGEAR physical port configuration selector")
		}
		if *old.Description != *desired.Description {
			values.Set(prefix+"2", *desired.Description)
		}
		values.Set(prefix+"6", desired.Admin)
		values.Set("v_1_4_1", selector)
		values.Set("v_1_5_1", filter)
		values.Set("v_2_1_2", "Apply")
		return nil
	}
}
