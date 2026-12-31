package trendnetrest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func (d *device) IGMPFastLeave(ctx context.Context) ([]switches.MulticastFastLeave, error) {
	return d.multicastFastLeave(ctx, trafficIGMP)
}

func (d *device) MLDFastLeave(ctx context.Context) ([]switches.MulticastFastLeave, error) {
	return d.multicastFastLeave(ctx, trafficMLD)
}

func (d *device) multicastFastLeave(ctx context.Context, protocol multicastProtocol) ([]switches.MulticastFastLeave, error) {
	if !d.hasStockLayer2Reads() {
		return nil, switches.ErrUnsupported
	}
	type portTable struct {
		Ports []nativeMulticastPort `json:"port"`
	}
	var reply struct {
		IGMP portTable `json:"igmpConfs"`
		MLD  portTable `json:"mldConfs"`
	}
	if err := d.get(ctx, protocol.path, &reply); err != nil {
		return nil, err
	}
	rows := reply.IGMP.Ports
	if protocol == trafficMLD {
		rows = reply.MLD.Ports
	}
	if err := d.orderMulticastPorts(rows); err != nil {
		return nil, err
	}
	out := make([]switches.MulticastFastLeave, len(rows))
	for i, row := range rows {
		out[i] = switches.MulticastFastLeave{Port: strconv.Itoa(row.ID), Enabled: *row.FastLeave}
	}
	return out, nil
}

func (d *device) orderMulticastPorts(rows []nativeMulticastPort) error {
	if len(rows) != d.profile.physicalPorts {
		return errors.New("TRENDnet multicast snooping port table is incomplete")
	}
	seen := make(map[int]bool, len(rows))
	for _, row := range rows {
		if row.ID < 1 || row.ID > d.profile.physicalPorts || seen[row.ID] || row.FastLeave == nil {
			return errors.New("TRENDnet multicast snooping port table contains an invalid or duplicate row")
		}
		seen[row.ID] = true
	}
	slices.SortFunc(rows, func(a, b nativeMulticastPort) int { return a.ID - b.ID })
	return nil
}

func (d *device) UpdateIGMPFastLeave(ctx context.Context, intent switches.MulticastFastLeaveIntent, apply bool) (switches.Result, error) {
	return d.updateMulticastFastLeave(ctx, trafficIGMP, intent, apply)
}

func (d *device) UpdateMLDFastLeave(ctx context.Context, intent switches.MulticastFastLeaveIntent, apply bool) (switches.Result, error) {
	return d.updateMulticastFastLeave(ctx, trafficMLD, intent, apply)
}

func (d *device) updateMulticastFastLeave(ctx context.Context, protocol multicastProtocol, intent switches.MulticastFastLeaveIntent, apply bool) (switches.Result, error) {
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	port := d.profile.portNumber(intent.Port)
	if port == 0 {
		return switches.Result{}, switches.ErrNotFound
	}
	if port > d.profile.physicalPorts {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet fast leave requires a physical port", switches.ErrUnsupported)
	}
	return applyTrafficEdit(ctx, d, apply, func(ctx context.Context) (multicastState, error) {
		return d.readMulticastWriteBaseline(ctx, protocol)
	}, func(before multicastState) (trafficEdit[multicastState], error) {
		edit := trafficEdit[multicastState]{path: protocol.path, desired: before}
		if before.native.Ports == nil {
			return edit, errors.New("TRENDnet fast-leave port table is missing")
		}
		row := before.native.Ports[port-1]
		old := switches.MulticastFastLeave{Port: intent.Port, Enabled: *row.FastLeave}
		after := switches.MulticastFastLeave{Port: intent.Port, Enabled: *intent.Enabled}
		result, err := trafficResult(old, after, intent.Expected)
		if err != nil {
			return edit, err
		}
		edit.result = result
		edit.desired.native.Ports = slices.Clone(before.native.Ports)
		row.FastLeave = &after.Enabled
		edit.desired.native.Ports[port-1] = row
		edit.payload = struct {
			Ports []nativeMulticastPort `json:"port"`
		}{Ports: []nativeMulticastPort{row}}
		edit.check = func(state writeState) error { return checkFastLeavePort(state, before.config, intent.Port) }
		return edit, nil
	})
}

func checkFastLeavePort(state writeState, config switches.MulticastSnoopingConfig, port string) error {
	if err := checkTrafficPorts(state, []string{port}); err != nil {
		return err
	}
	if !trafficVLANInventoryMatches(state, config.VLANs, func(v switches.MulticastSnoopingVLAN) int { return v.ID }) {
		return fmt.Errorf("%w: TRENDnet multicast and VLAN inventory views disagree", switches.ErrConflict)
	}
	// A configured VLAN may override global snooping state. Do not use the
	// global bit to skip VLAN protection.
	for _, row := range config.VLANs {
		vlan := state.vlans[row.ID]
		if !row.Enabled || (!slices.Contains(vlan.Tagged, port) && !slices.Contains(vlan.Untagged, port) && state.ports[port].PVID != row.ID) {
			continue
		}
		if _, err := trafficVLANMembers(state, row.ID); err != nil {
			return err
		}
	}
	return nil
}
