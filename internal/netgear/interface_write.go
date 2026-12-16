package netgear

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/switchctl/internal/switches"
)

type interfaceWriteState struct {
	vlan  vlanWriteState
	ports []physicalPortRow
}

func (d *device) readInterfaceWriteState(ctx context.Context) (interfaceWriteState, error) {
	vlan, err := d.readVLANWriteState(ctx)
	if err != nil {
		return interfaceWriteState{}, err
	}
	ports, err := d.physicalPortRows(ctx)
	if err != nil {
		return interfaceWriteState{}, err
	}
	return interfaceWriteState{vlan: vlan, ports: ports}, nil
}

func (s interfaceWriteState) equal(other interfaceWriteState) bool {
	return s.vlan.equal(other.vlan) && reflect.DeepEqual(s.vlan.native, other.vlan.native) &&
		slices.EqualFunc(s.ports, other.ports, samePortConfiguration)
}

func samePortConfiguration(a, b physicalPortRow) bool {
	// Carrier and negotiated speed can change independently of configuration.
	// Carrier is checked separately before writing.
	a.Link, b.Link = nil, nil
	a.Physical, b.Physical = "", ""
	return reflect.DeepEqual(a, b)
}

func (s interfaceWriteState) result(index int) switches.Interface {
	port, vlan := s.ports[index], s.vlan.ports[index]
	result := switches.Interface{
		Port: vlan.Port, PVID: &vlan.PVID, Admission: switches.NormalizeAdmission(vlan.Admission),
		Description: port.Description,
	}
	if *port.Admin != 2 {
		enabled := *port.Admin == 1
		result.Enabled = &enabled
	}
	if port.Link != nil {
		up := *port.Link == 1
		result.LinkUp = &up
	}
	return result
}

func (d *device) mutateInterface(ctx context.Context, request switches.Mutation, apply bool, token string) (switches.Result, error) {
	intent := request.Interface
	if request.Action != "update" || intent == nil {
		return switches.Result{}, switches.ErrInvalidRequest
	}
	index := slices.Index(d.portLabels[:d.profile.ports], intent.Port)
	if index < 0 {
		return switches.Result{}, switches.ErrInvalidRequest
	}
	before, err := d.readInterfaceWriteState(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if err := intent.CheckBaseline(before.vlan.ports[index]); err != nil {
		return switches.Result{}, err
	}
	steps, err := before.plan(index, *intent)
	if err != nil {
		return switches.Result{}, err
	}
	after, err := runConfigurationSteps(ctx, d, before, steps, []string{intent.Port}, apply, token, d.readInterfaceWriteState, interfaceWriteState.equal)
	if err != nil {
		return switches.Result{}, err
	}
	return switches.Result{Changed: len(steps) != 0, Before: before.result(index), After: after.result(index)}, nil
}

func (s interfaceWriteState) plan(index int, intent switches.InterfaceIntent) ([]configurationStep[interfaceWriteState], error) {
	var steps []configurationStep[interfaceWriteState]
	oldVLAN := s.vlan.native[index]
	vlan := oldVLAN
	if intent.PVID != nil {
		if *intent.PVID < 1 || *intent.PVID > 4093 {
			return nil, switches.ErrInvalidRequest
		}
		vlan.PVID = *intent.PVID
	}
	if intent.Admission != nil {
		admission := slices.IndexFunc(portAdmissionLabels[:], func(label string) bool {
			return switches.NormalizeAdmission(label) == strings.ToLower(*intent.Admission)
		})
		if admission < 0 {
			return nil, switches.ErrInvalidRequest
		}
		vlan.Admission = &admission
	}
	if vlan.PVID != oldVLAN.PVID || *vlan.Admission != *oldVLAN.Admission {
		target := s.vlan.vlans[vlan.PVID].value
		if (vlan.PVID != oldVLAN.PVID || *vlan.Admission != 1) && !slices.Contains(target.Untagged, intent.Port) {
			return nil, fmt.Errorf("%w: NETGEAR PVID must have the port as an untagged member", switches.ErrConflict)
		}
		form, err := vlan.portForm(index)
		if err != nil {
			return nil, err
		}
		s.vlan.native = slices.Clone(s.vlan.native)
		s.vlan.native[index] = vlan
		s.vlan.ports = slices.Clone(s.vlan.ports)
		s.vlan.ports[index].PVID, s.vlan.ports[index].Admission = vlan.PVID, portAdmissionLabels[*vlan.Admission]
		steps = append(steps, configurationStep[interfaceWriteState]{"vlan_intf", form, s})
	}
	oldPort := s.ports[index]
	port := oldPort
	if intent.Enabled != nil {
		enabled := 0
		if *intent.Enabled {
			enabled = 1
		}
		port.Admin = &enabled
	}
	if intent.Description != nil {
		if !validName(*intent.Description, 64) {
			return nil, switches.ErrInvalidRequest
		}
		description := *intent.Description
		port.Description = &description
	}
	if !samePortConfiguration(oldPort, port) {
		if !enumValue(oldPort.Admin, 2) {
			return nil, fmt.Errorf("%w: NETGEAR port has an operational admin override", switches.ErrConflict)
		}
		form, err := port.portForm(index)
		if err != nil {
			return nil, err
		}
		s.ports = slices.Clone(s.ports)
		s.ports[index] = port
		steps = append(steps, configurationStep[interfaceWriteState]{"port_port", form, s})
	}
	return steps, nil
}

func (row portVLANRow) portForm(index int) (url.Values, error) {
	if row.Members == nil || row.Tagged == nil || row.Dynamic == nil || row.Forbidden == nil ||
		!enumValue(row.Ingress, 2) || !enumValue(row.Priority, 8) {
		return nil, errors.New("incomplete NETGEAR port VLAN configuration")
	}
	if *row.Dynamic != "" || *row.Forbidden != "" {
		return nil, fmt.Errorf("%w: NETGEAR port has dynamic or forbidden VLAN memberships", switches.ErrConflict)
	}
	none := "0"
	if *row.Tagged == "" {
		none = "1"
	}
	return url.Values{
		"selEntry": {strconv.Itoa(index)}, "pvid": {strconv.Itoa(row.PVID)}, "af": {strconv.Itoa(*row.Admission)},
		"mbrStr": {*row.Members}, "tagMbrStr": {*row.Tagged}, "tagMbrNone": {none},
		"if": {strconv.Itoa(*row.Ingress)}, "ppri": {strconv.Itoa(*row.Priority)},
	}, nil
}

func (row portVLANRow) validateMembershipForm() error {
	if row.Members == nil {
		return errors.New("missing NETGEAR port VLAN membership form")
	}
	members, memberErr := vlanIDs(*row.Members)
	tagged, taggedErr := vlanIDs(*row.Tagged)
	untagged, untaggedErr := vlanIDs(*row.Untagged)
	if memberErr != nil || taggedErr != nil || untaggedErr != nil {
		return errors.New("invalid NETGEAR port VLAN membership form")
	}
	slices.Sort(members)
	allMembers := append(tagged, untagged...)
	slices.Sort(allMembers)
	if !slices.Equal(members, allMembers) {
		return errors.New("NETGEAR port VLAN membership form disagrees with inventory")
	}
	return nil
}

func (row physicalPortRow) portForm(index int) (url.Values, error) {
	if row.Description == nil || !enumValue(row.Auto, 2) || !enumValue(row.Trap, 2) || row.MaxFrame < 1 {
		return nil, errors.New("incomplete NETGEAR physical port configuration")
	}
	return url.Values{
		"selEntry": {strconv.Itoa(index)}, "descp": {*row.Description}, "admin": {strconv.Itoa(*row.Admin)},
		"autoNego": {strconv.Itoa(*row.Auto)}, "speed": {row.Speed}, "duplex": {strconv.Itoa(*row.Duplex)},
		"trap": {strconv.Itoa(*row.Trap)}, "flowCtrl": {strconv.Itoa(*row.Flow)}, "maxFrm": {""},
	}, nil
}
