package tplinkjetstream

import (
	"context"
	"fmt"
	"slices"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func (p profile) eosTrunkQualified() bool {
	return p.model == "SG2008" && p.hardware == "4.30" && p.firmware == "4.30.0 Build 20251111 Rel.67974"
}

func (s *fixtureSession) TrunkVLANs(ctx context.Context) ([]switches.TrunkVLAN, error) {
	state, err := s.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	var rows []switches.TrunkVLAN
	for i := 1; i <= state.profile.ports(); i++ {
		if trunk, ok := state.eosTrunk(portLabel(i)); ok {
			rows = append(rows, trunk)
		}
	}
	return rows, nil
}

func (s snapshotState) eosTrunk(label string) (switches.TrunkVLAN, bool) {
	// decodePorts establishes complete tables and excludes LAG membership.
	port, ok := s.ports[label]
	if !s.profile.eosTrunkQualified() || !ok || port.ingress != 1 || port.frameType != 0 {
		return switches.TrunkVLAN{}, false
	}
	trunk := switches.TrunkVLAN{Port: label, Native: port.pvid}
	for _, vlan := range s.vlans {
		untagged := slices.Contains(vlan.Untagged, label)
		tagged := slices.Contains(vlan.Tagged, label)
		if untagged != (vlan.ID == port.pvid) || untagged && tagged {
			return switches.TrunkVLAN{}, false
		}
		if untagged || tagged {
			trunk.Allowed = append(trunk.Allowed, vlan.ID)
		}
	}
	slices.Sort(trunk.Allowed)
	return trunk, true
}

func (s snapshotState) planTrunkVLAN(action string, want *switches.TrunkVLAN) (switches.Result, []replayStep, error) {
	if action != "update" || want == nil || !validVID(want.Native) || !slices.Contains(want.Allowed, want.Native) {
		return switches.Result{}, nil, switches.ErrInvalidRequest
	}
	before, ok := s.eosTrunk(want.Port)
	if !ok || before.Native != want.Native {
		return switches.Result{}, nil, fmt.Errorf("%w: TP-Link replay requires an EOS-equivalent port with the same native VLAN", switches.ErrUnsupported)
	}
	allowed := make(map[int]bool, len(want.Allowed))
	for i, id := range want.Allowed {
		if !validVID(id) || i != 0 && id <= want.Allowed[i-1] {
			return switches.Result{}, nil, switches.ErrInvalidRequest
		}
		if _, exists := s.vlans[id]; !exists {
			return switches.Result{}, nil, fmt.Errorf("%w: VLAN %d does not exist", switches.ErrConflict, id)
		}
		allowed[id] = true
	}
	var steps []replayStep
	// Add before removing. All changes pass the existing VLAN guards before
	// any write, and each native step verifies the entire replay snapshot.
	for _, add := range []bool{true, false} {
		for _, vlan := range s.sortedVLANs() {
			id := vlan.ID
			if id == want.Native || allowed[id] != add || slices.Contains(vlan.Tagged, want.Port) == add {
				continue
			}
			tags := slices.DeleteFunc(slices.Clone(vlan.Tagged), func(port string) bool { return port == want.Port })
			if add {
				tags = append(tags, want.Port)
			}
			_, native, err := s.planVLAN("update", &switches.VLANIntent{ID: id, Tagged: &tags})
			if err != nil {
				return switches.Result{}, nil, err
			}
			steps = append(steps, native...)
			s = native[len(native)-1].want
		}
	}
	after, ok := s.eosTrunk(want.Port)
	if !ok || !after.Equal(*want) {
		return switches.Result{}, nil, fmt.Errorf("%w: TP-Link replay could not plan the requested trunk", switches.ErrUnsupported)
	}
	return switches.Result{Before: before, After: after, Changed: len(steps) != 0}, steps, nil
}
