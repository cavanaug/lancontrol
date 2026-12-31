package trendnetrest

import (
	"context"
	"fmt"
	"slices"
	"strconv"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func (d *device) supportsAccessVLAN() bool {
	p := d.profile
	return d.writeUI && d.mac != "" && p.model == "TEG-3102WS" &&
		p.hardware == "v1.0R" && p.firmware == "v1.00.16" && p.protocol == "v3.01.347"
}

// This service admits only the qualified access VLAN operation, including
// when the generic draft change-set service is unavailable.
type accessVLANChangeSet struct{ device *device }

func (s accessVLANChangeSet) PreviewChangeSet(ctx context.Context, ops []changeset.Operation[switches.Mutation]) (changeset.Preview, error) {
	if !s.accepts(ops) {
		return changeset.Preview{}, switches.ErrUnsupported
	}
	return s.device.previewChangeSet(ctx, ops)
}

func (s accessVLANChangeSet) CommitChangeSet(ctx context.Context, ops []changeset.Operation[switches.Mutation], preview *changeset.Preview) (changeset.Result, error) {
	return s.CommitGuardedChangeSet(ctx, ops, preview, nil)
}

func (s accessVLANChangeSet) CommitGuardedChangeSet(ctx context.Context, ops []changeset.Operation[switches.Mutation], preview *changeset.Preview, guard func(context.Context) error) (changeset.Result, error) {
	if !s.accepts(ops) {
		return changeset.Result{}, switches.ErrUnsupported
	}
	return s.device.commitChangeSet(ctx, ops, preview, guard)
}

func (s accessVLANChangeSet) accepts(ops []changeset.Operation[switches.Mutation]) bool {
	return s.device.supportsAccessVLAN() && !slices.ContainsFunc(ops, func(op changeset.Operation[switches.Mutation]) bool {
		return op.Mutation.Resource != "access_vlan"
	})
}

func (d *device) AccessVLANs(ctx context.Context) ([]switches.AccessVLAN, error) {
	if !d.supportsAccessVLAN() {
		return nil, switches.ErrUnsupported
	}
	if err := d.checkWriteIdentity(ctx); err != nil {
		return nil, err
	}
	state, err := d.readAccessState(ctx)
	if err != nil {
		return nil, err
	}
	rows := make([]switches.AccessVLAN, 0)
	for number := 1; number <= state.physicalPorts; number++ {
		id := strconv.Itoa(number)
		if state.blocked[id] || state.protected[state.ports[id].PVID] {
			continue
		}
		if err := state.checkMembershipViews(id); err != nil {
			return nil, err
		}
		if state.isAccessPort(id) {
			rows = append(rows, switches.AccessVLAN{Port: id, VLAN: state.ports[id].PVID})
		}
	}
	return rows, nil
}

// The caller reconciles the VLAN and port tables before using this check.
func (s writeState) isAccessPort(id string) bool {
	port := s.ports[id]
	if port.Ingress == nil || !s.vlans[port.PVID].static ||
		(port.Admission != "acceptAll" && port.Admission != "untaggedOnly") ||
		port.Tagged == nil || *port.Tagged != "" || port.Untagged == nil {
		return false
	}
	untagged, ok := portVLANIDs(*port.Untagged)
	return ok && len(untagged) == 1 && untagged[0] == port.PVID
}

func (s writeState) planAccessVLAN(req switches.Mutation) ([]writeStep, func(writeState) any, error) {
	intent := req.AccessVLAN
	if req.Action != "update" || intent == nil || !validVLAN(intent.VLAN) {
		return nil, nil, switches.ErrInvalidRequest
	}
	port, target := intent.Port, intent.VLAN
	if number := s.portNumber(port); number == 0 || number > s.physicalPorts {
		return nil, nil, switches.ErrInvalidRequest
	}
	if err := s.checkMembershipViews(port); err != nil {
		return nil, nil, err
	}
	if !s.isAccessPort(port) {
		return nil, nil, fmt.Errorf("%w: TRENDnet port %s needs one static untagged VLAN matching its PVID and known access-port settings", switches.ErrConflict, port)
	}
	// A standalone protected uplink can report an unchanged assignment.
	// Physical LAG members are not standalone access ports.
	if s.blocked[port] && (port != s.managementUplink || s.uplinkInLAG) {
		return nil, nil, fmt.Errorf("%w: TRENDnet port %s is a LAG member", switches.ErrConflict, port)
	}
	value := func(state writeState) any {
		return switches.AccessVLAN{Port: port, VLAN: state.ports[port].PVID}
	}
	source := s.ports[port].PVID
	if source == target {
		return nil, value, nil
	}
	if err := s.checkPhysicalPorts([]string{port}, false); err != nil {
		return nil, nil, err
	}
	dest, exists := s.vlans[target]
	if !exists {
		return nil, nil, switches.ErrNotFound
	}
	if s.protected[source] || s.protected[target] || !dest.static || slices.Contains(dest.forbidden, port) {
		return nil, nil, fmt.Errorf("%w: TRENDnet access move requires unprotected static VLANs and permitted destination membership", switches.ErrConflict)
	}

	// Add the new untagged membership before setting its PVID. Remove the
	// old membership only after the port no longer depends on that VLAN.
	members := append(slices.Clone(dest.Untagged), port)
	add, err := s.planVLAN("update", switches.VLANIntent{ID: target, Untagged: &members})
	if err != nil {
		return nil, nil, err
	}
	afterAdd := add[0].after.projectPortMembership(add[0].affected)
	pvid, err := afterAdd.planPort(switches.InterfaceIntent{Port: port, PVID: &target})
	if err != nil {
		return nil, nil, err
	}
	remaining := slices.DeleteFunc(slices.Clone(s.vlans[source].Untagged), func(id string) bool { return id == port })
	remove, err := pvid[0].after.planVLAN("update", switches.VLANIntent{ID: source, Untagged: &remaining})
	if err != nil {
		return nil, nil, err
	}
	return slices.Concat(add, pvid, remove), value, nil
}
