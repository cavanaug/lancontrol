package trendnetrest

import (
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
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
	if s.vlanWriteProtected(intent.ID) {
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
		return []writeStep{{
			method: http.MethodPost, path: "/api/delete_vlans", body: []vlanBinding{{ID: intent.ID}},
			affected: affected, after: s,
		}}, nil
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
	if intent.Name != nil && !vlanName.MatchString(*intent.Name) {
		return nil, switches.ErrInvalidRequest
	}
	desired = s.vlanWithIntent(desired, intent)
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
		steps = append(steps, writeStep{
			method: http.MethodPost, path: vlanWritePath, body: []nativeVLAN{created.native()},
			affected: affected, after: s,
		})
		if reflect.DeepEqual(created, desired) {
			return steps, nil
		}
		s.vlans = maps.Clone(s.vlans)
	}
	s.vlans[desired.ID] = desired
	return append(steps, writeStep{
		method: http.MethodPatch, path: vlanWritePath, body: []nativeVLAN{desired.native()},
		affected: affected, after: s,
	}), nil
}

func (s writeState) vlanWriteProtected(id int) bool {
	row, exists := s.vlans[id]
	return s.protected[id] || exists && !row.static
}

func (s writeState) unchangedProtectedVLAN(intent switches.VLANIntent) bool {
	row, exists := s.vlans[intent.ID]
	return exists && s.vlanWriteProtected(intent.ID) && reflect.DeepEqual(row, s.vlanWithIntent(row, intent))
}

func (p portLayout) vlanWithIntent(row writeVLAN, intent switches.VLANIntent) writeVLAN {
	if intent.Name != nil {
		row.Name = *intent.Name
	}
	if intent.Tagged != nil {
		row.Tagged = p.orderedPorts(append([]string{}, (*intent.Tagged)...))
	}
	if intent.Untagged != nil {
		row.Untagged = p.orderedPorts(append([]string{}, (*intent.Untagged)...))
	}
	return row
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
	if err := s.checkPhysicalPorts(affected, false); err != nil {
		return err
	}
	for _, id := range affected {
		if linkUp(s.ports[id]) {
			return fmt.Errorf("%w: TRENDnet port %s link is up", switches.ErrConflict, id)
		}
	}
	return nil
}

func (s writeState) checkPhysicalPorts(affected []string, forceUplink bool) error {
	for _, id := range affected {
		number := s.portNumber(id)
		_, ok := s.ports[id]
		override := forceUplink && id == s.managementUplink && !s.uplinkInLAG
		if number == 0 || number > s.physicalPorts || !ok || s.blocked[id] && !override {
			return fmt.Errorf("%w: TRENDnet port %s is not standalone or is protected", switches.ErrConflict, id)
		}
	}
	return nil
}

func (s writeState) planPort(intent switches.InterfaceIntent) ([]writeStep, error) {
	number := s.portNumber(intent.Port)
	if number == 0 {
		return nil, switches.ErrInvalidRequest
	}
	if number > s.physicalPorts {
		return s.planLogicalDescription(intent)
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
		steps = append(steps, writeStep{
			method: http.MethodPatch, path: "/api/ports", body: payload, affected: affected, after: pvidState,
		})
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
		steps = append(steps, writeStep{
			method: http.MethodPatch, path: "/api/ports", body: []nativePort{native}, affected: affected, after: s,
		})
	} else if *before.Isolation != *after.Isolation {
		s.ports = maps.Clone(s.ports)
		s.ports[after.ID] = after
		payload := []map[string]any{{"portID": after.ID, "isolation": *after.Isolation}}
		steps = append(steps, writeStep{
			method: http.MethodPatch, path: "/api/ports", body: payload, affected: affected, after: s,
		})
	}
	return steps, nil
}

func (s writeState) checkUnusedLogicalPort(id string) error {
	slot := s.lagSlots[s.portNumber(id)-s.physicalPorts]
	if row, found := s.ports[id]; !found || s.blocked[id] || !slot.unused() || linkUp(row) {
		return fmt.Errorf("%w: TRENDnet logical port %s is missing, in use, or protected", switches.ErrConflict, id)
	}
	return nil
}

// A change set may assert the configured admin state and description of a
// logical port, including an active slot, without constructing a native write.
func (s writeState) planLogicalPortNoop(intent switches.InterfaceIntent) (func(writeState) any, error) {
	row, exists := s.ports[intent.Port]
	if !exists || intent.PVID != nil || intent.Admission != nil || intent.Isolated != nil ||
		len(intent.ExpectedLAGMembers) != 0 || intent.Enabled == nil && intent.Description == nil {
		return nil, switches.ErrUnsupported
	}
	if expected := intent.ExpectedDescription; expected != nil && (row.Description == nil || *row.Description != *expected) {
		return nil, fmt.Errorf("%w: staged port description changed; abort and restage", switches.ErrConflict)
	}
	if err := intent.CheckBaseline(switches.PortVLAN{
		Port: row.ID, PVID: row.PVID, Admission: admissionModes[row.Admission], Isolated: row.Isolation,
	}); err != nil {
		return nil, err
	}
	if intent.Enabled != nil && (row.Enabled == nil || *row.Enabled != *intent.Enabled) ||
		intent.Description != nil && (row.Description == nil || *row.Description != *intent.Description) {
		return nil, switches.ErrUnsupported
	}
	return func(state writeState) any {
		row := state.ports[intent.Port]
		return switches.Interface{Port: row.ID, Enabled: row.Enabled, Description: row.Description}
	}, nil
}

func (s writeState) planLogicalDescription(intent switches.InterfaceIntent) ([]writeStep, error) {
	if !portDescription.MatchString(*intent.Description) {
		return nil, switches.ErrInvalidRequest
	}
	if err := s.checkUnusedLogicalPort(intent.Port); err != nil {
		return nil, err
	}
	row := s.ports[intent.Port]
	if _, ok := s.vlans[row.PVID]; !ok || admissionModes[row.Admission] == "" || speedModes[row.ConfigSpeed] == "" ||
		row.Description == nil || row.Enabled == nil || row.FlowControl == nil || row.Ingress == nil ||
		row.Isolation == nil || row.Priority == nil || *row.Priority < 0 || *row.Priority > 7 || row.MTU == nil {
		return nil, fmt.Errorf("%w: TRENDnet logical port %s lacks verified configuration fields", switches.ErrConflict, row.ID)
	}
	if err := s.checkMembershipViews(row.ID); err != nil {
		return nil, err
	}
	if *row.Description == *intent.Description {
		return nil, nil
	}
	row.Description = intent.Description
	s.ports = maps.Clone(s.ports)
	s.ports[row.ID] = row

	// The stock form sends configured speed and omits security, BPDU, and EAP fields for the logical edit.
	native := row
	native.LinkSpeed = row.ConfigSpeed
	native.SecurityMax, native.BPDU, native.EAP = nil, nil, nil
	return []writeStep{{
		method: http.MethodPatch, path: "/api/ports", body: []nativePort{native},
		affected: []string{row.ID}, after: s, logicalPort: row.ID,
	}}, nil
}
