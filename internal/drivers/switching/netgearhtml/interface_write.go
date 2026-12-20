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

	"github.com/cavanaug/switchctl/internal/switches"
)

func (d *device) mutateInterface(ctx context.Context, intent switches.InterfaceIntent, apply bool) (switches.Result, error) {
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
	if len(steps) > 0 {
		if err := before.checkPort(index); err != nil {
			return switches.Result{}, err
		}
	}
	after, err := d.runXUISteps(ctx, before, steps, []int{index}, apply)
	if err != nil {
		return switches.Result{}, err
	}
	return switches.Result{
		Changed: len(steps) > 0,
		Before:  switches.InterfaceFromPort(before.ports[index].PortVLAN, before.status[index].PortStatus),
		After:   switches.InterfaceFromPort(after.ports[index].PortVLAN, after.status[index].PortStatus),
	}, nil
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
		steps = append(steps, xuiStep{path: pvidPath, after: s, form: portVLANForm(oldVLAN, vlan, nativeAdmission)})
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
		steps = append(steps, xuiStep{path: statusPath, after: s, form: portSettingsForm(old, desired)})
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
