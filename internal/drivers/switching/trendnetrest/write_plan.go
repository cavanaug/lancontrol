package trendnetrest

import (
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/cavanaug/switchctl/internal/switches"
)

const vlanWritePath = "/api/customize_vlan"

var (
	vlanName        = regexp.MustCompile(`^[A-Za-z0-9]{1,32}$`)
	portDescription = regexp.MustCompile(`^[A-Za-z0-9_ -]{0,127}$`)
)

func (s writeState) planVLAN(action string, intent switches.VLANIntent) ([]writeStep, error) {
	if !validVLAN(intent.ID) {
		return nil, switches.ErrInvalidRequest
	}
	old, exists := s.vlans[intent.ID]
	if s.protected[intent.ID] || (exists && !old.static) {
		return nil, fmt.Errorf("%w: TRENDnet VLAN is protected or non-static", switches.ErrConflict)
	}
	if action == "delete" {
		if !exists {
			return nil, nil
		}
		for _, port := range s.ports {
			if port.PVID == intent.ID {
				return nil, fmt.Errorf("%w: TRENDnet VLAN is in use as a PVID", switches.ErrConflict)
			}
		}
		affected := s.membershipDelta(old, writeVLAN{})
		s.vlans = maps.Clone(s.vlans)
		delete(s.vlans, intent.ID)
		return []writeStep{{http.MethodPost, "/api/delete_vlans", []vlanBinding{{ID: intent.ID}}, affected, s}}, nil
	}
	if action != "create" && action != "update" {
		return nil, switches.ErrInvalidRequest
	}
	if action == "create" && exists {
		return nil, fmt.Errorf("%w: TRENDnet VLAN already exists", switches.ErrConflict)
	}
	if action == "update" && !exists {
		return nil, switches.ErrNotFound
	}
	desired := old
	if !exists {
		if intent.Name == nil {
			return nil, switches.ErrInvalidRequest
		}
		desired = writeVLAN{
			VLAN:      switches.VLAN{ID: intent.ID, Tagged: []string{}, Untagged: []string{}},
			advertise: true, forbidden: []string{}, static: true,
		}
	}
	if intent.Name != nil {
		if !vlanName.MatchString(*intent.Name) {
			return nil, switches.ErrInvalidRequest
		}
		desired.Name = *intent.Name
	}
	if intent.Tagged != nil {
		desired.Tagged = s.orderedPorts(append([]string{}, (*intent.Tagged)...))
	}
	if intent.Untagged != nil {
		desired.Untagged = s.orderedPorts(append([]string{}, (*intent.Untagged)...))
	}
	if err := s.validateMembership(desired); err != nil {
		return nil, err
	}
	if reflect.DeepEqual(old, desired) {
		return nil, nil
	}
	for id, port := range s.ports {
		if port.PVID == intent.ID && slices.Contains(old.Untagged, id) && !slices.Contains(desired.Untagged, id) {
			return nil, fmt.Errorf("%w: TRENDnet port %s still uses this VLAN as its PVID", switches.ErrConflict, id)
		}
		if port.PVID == intent.ID && slices.Contains(old.Tagged, id) &&
			!slices.Contains(desired.Tagged, id) && !slices.Contains(desired.Untagged, id) {
			return nil, fmt.Errorf("%w: TRENDnet port %s would lose membership in its PVID VLAN", switches.ErrConflict, id)
		}
	}
	s.vlans = maps.Clone(s.vlans)
	affected := s.membershipDelta(old, desired)
	steps := make([]writeStep, 0, 2)
	if !exists {
		// The stock UI creates an empty VLAN before editing membership.
		created := desired
		created.Tagged, created.Untagged = []string{}, []string{}
		s.vlans[created.ID] = created
		steps = append(steps, writeStep{http.MethodPost, vlanWritePath, []nativeVLAN{created.native()}, affected, s})
		if reflect.DeepEqual(created, desired) {
			return steps, nil
		}
		s.vlans = maps.Clone(s.vlans)
	}
	s.vlans[desired.ID] = desired
	return append(steps, writeStep{http.MethodPatch, vlanWritePath, []nativeVLAN{desired.native()}, affected, s}), nil
}

func (v writeVLAN) native() nativeVLAN {
	tagged, untagged, forbidden := strings.Join(v.Tagged, ","), strings.Join(v.Untagged, ","), strings.Join(v.forbidden, ",")
	return nativeVLAN{ID: v.ID, Name: &v.Name, Tagged: &tagged, Untagged: &untagged, Forbidden: &forbidden, Advertise: &v.advertise}
}

func (p portLayout) validateMembership(v writeVLAN) error {
	seen := make(map[string]bool)
	for _, group := range [][]string{v.Tagged, v.Untagged, v.forbidden} {
		for _, id := range group {
			if p.portNumber(id) == 0 || seen[id] {
				return fmt.Errorf("%w: TRENDnet VLAN membership contains an unknown or repeated port", switches.ErrInvalidRequest)
			}
			seen[id] = true
		}
	}
	return nil
}

func (p portLayout) membershipDelta(before, after writeVLAN) []string {
	diff := make(map[string]bool)
	for _, pair := range [][2][]string{{before.Tagged, after.Tagged}, {before.Untagged, after.Untagged}, {before.forbidden, after.forbidden}} {
		for _, id := range pair[0] {
			if !slices.Contains(pair[1], id) {
				diff[id] = true
			}
		}
		for _, id := range pair[1] {
			if !slices.Contains(pair[0], id) {
				diff[id] = true
			}
		}
	}
	return p.orderedPorts(slices.Collect(maps.Keys(diff)))
}

func (s writeState) checkPorts(affected []string) error {
	return s.checkPhysicalPorts(affected, true)
}

func (s writeState) checkPhysicalPorts(affected []string, requireDown bool) error {
	for _, id := range affected {
		number := s.portNumber(id)
		port, ok := s.ports[id]
		if number == 0 || number > s.physicalPorts || !ok || s.blocked[id] {
			return fmt.Errorf("%w: TRENDnet port %s is not standalone or is protected", switches.ErrConflict, id)
		}
		if requireDown && linkUp(port) {
			return fmt.Errorf("%w: TRENDnet port %s link is up", switches.ErrConflict, id)
		}
	}
	return nil
}

func (s writeState) planPort(intent switches.InterfaceIntent) ([]writeStep, error) {
	number := s.portNumber(intent.Port)
	if number == 0 || number > s.physicalPorts {
		return nil, switches.ErrInvalidRequest
	}
	before := s.ports[intent.Port]
	after := before
	if intent.PVID != nil {
		if !validVLAN(*intent.PVID) {
			return nil, switches.ErrInvalidRequest
		}
		after.PVID = *intent.PVID
	}
	if intent.Admission != nil {
		after.Admission = ""
		for native, label := range admissionModes {
			if strings.EqualFold(switches.NormalizeAdmission(label), *intent.Admission) {
				after.Admission = native
				break
			}
		}
		if after.Admission == "" {
			return nil, switches.ErrInvalidRequest
		}
	}
	if intent.Description != nil {
		if !portDescription.MatchString(*intent.Description) {
			return nil, switches.ErrInvalidRequest
		}
		after.Description = intent.Description
	}
	if intent.Enabled != nil {
		after.Enabled = intent.Enabled
	}
	if intent.Isolated != nil {
		if !s.profile.is3102Stock() {
			return nil, switches.ErrUnsupported
		}
		after.Isolation = intent.Isolated
	}
	if reflect.DeepEqual(before, after) {
		return nil, nil
	}
	if after.PVID != before.PVID || (after.Admission != before.Admission && after.Admission != "taggedOnly") {
		if !slices.Contains(s.vlans[after.PVID].Untagged, after.ID) {
			return nil, fmt.Errorf("%w: TRENDnet PVID requires untagged membership in its VLAN", switches.ErrConflict)
		}
	}
	affected := []string{after.ID}
	var steps []writeStep
	if after.PVID != before.PVID || after.Admission != before.Admission {
		pvidState := s
		pvidState.ports = maps.Clone(s.ports)
		intermediate := before
		intermediate.PVID, intermediate.Admission = after.PVID, after.Admission
		pvidState.ports[after.ID] = intermediate
		payload := []map[string]any{{"portID": after.ID, "pvid": after.PVID, "ingressFilter": *after.Ingress, "acceptFrameType": after.Admission}}
		steps = append(steps, writeStep{http.MethodPatch, "/api/ports", payload, affected, pvidState})
	}
	if *before.Enabled != *after.Enabled || *before.Description != *after.Description {
		if s.extendedPortForm && (before.BPDU == nil || before.EAP == nil) {
			return nil, fmt.Errorf("%w: TRENDnet port %s lacks BPDU forwarding or EAP passthrough settings", switches.ErrConflict, before.ID)
		}
		s.ports = maps.Clone(s.ports)
		s.ports[after.ID] = after
		// The physical settings form preserves PVID and admission from the previous step.
		native := after
		native.LinkSpeed = after.ConfigSpeed
		if !s.extendedPortForm {
			native.BPDU, native.EAP = nil, nil
		}
		steps = append(steps, writeStep{http.MethodPatch, "/api/ports", []nativePort{native}, affected, s})
	} else if *before.Isolation != *after.Isolation {
		s.ports = maps.Clone(s.ports)
		s.ports[after.ID] = after
		payload := []map[string]any{{"portID": after.ID, "isolation": *after.Isolation}}
		steps = append(steps, writeStep{http.MethodPatch, "/api/ports", payload, affected, s})
	}
	return steps, nil
}
