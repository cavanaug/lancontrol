package trendnetrest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

func (p profile) is7124Stock() bool {
	return p.model == "TEG-7124WS" && p.hardware == "v2.0R" &&
		p.firmware == "v2.00.12" && p.protocol == "v3.01.372" &&
		p.portLayout == (portLayout{physicalPorts: 12, fiberPorts: 4, trunkPorts: 8})
}

type advancedChange[T any] struct {
	result       switches.Result
	method, path string
	payload      any
	guard        func(T, writeState) error
	matches      func(T) bool
}

// applyAdvanced runs a single native operation. The mutation's verification
// function compares the entire writable scope, and may permit specifically
// qualified instance creation/deletion side effects.
func applyAdvanced[T any](ctx context.Context, d *device, apply, qualified bool,
	read func(context.Context) (T, error), plan func(T) (advancedChange[T], error),
) (switches.Result, error) {
	if !qualified || !d.writeUI || d.mac == "" || webmgmt.VerifiedOnly(ctx) {
		return switches.Result{}, switches.ErrUnsupported
	}
	if apply {
		lock, err := lockApply(d.mac)
		if err != nil {
			return switches.Result{}, err
		}
		defer lock.Close()
	}
	if err := d.checkWriteIdentity(ctx); err != nil {
		return switches.Result{}, err
	}
	before, err := read(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	change, err := plan(before)
	if err != nil {
		return switches.Result{}, err
	}
	if !change.result.Changed {
		return change.result, nil
	}
	guard := func(native T) (writeState, error) {
		state, err := d.readWriteState(ctx)
		if err == nil && change.guard != nil {
			err = change.guard(native, state)
		}
		return state, err
	}
	initial, err := guard(before)
	if err != nil {
		return switches.Result{}, err
	}
	if !apply {
		return change.result, nil
	}
	latest, err := read(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if !reflect.DeepEqual(latest, before) {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet configuration changed before apply", switches.ErrConflict)
	}
	fresh, err := guard(latest)
	if err != nil {
		return switches.Result{}, err
	}
	if !initial.equalConfig(fresh) {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet protected configuration changed before apply", switches.ErrConflict)
	}
	body, err := json.Marshal(change.payload)
	if err != nil {
		return switches.Result{}, err
	}
	if err := ctx.Err(); err != nil {
		return switches.Result{}, err
	}
	d.mu.RLock()
	if d.token == "" {
		d.mu.RUnlock()
		return switches.Result{}, errors.New("TRENDnet session is closed")
	}
	sendErr := d.rest(ctx, change.method, change.path, d.token, body, nil)
	d.mu.RUnlock()
	if sendErr != nil {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet %s write failed: %v", switches.ErrApplyUncertain, change.path, sendErr)
	}
	if err := d.checkWriteIdentity(ctx); err != nil {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet identity readback failed: %v", switches.ErrApplyUncertain, err)
	}
	actual, err := read(ctx)
	if err != nil {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet %s readback failed: %v", switches.ErrApplyUncertain, change.path, err)
	}
	if !change.matches(actual) {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet %s readback differs", switches.ErrApplyUncertain, change.path)
	}
	fresh, err = guard(actual)
	if err != nil {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet protected state could not be verified: %v", switches.ErrApplyUncertain, err)
	}
	if !initial.equalConfig(fresh) {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet protected state changed", switches.ErrApplyUncertain)
	}
	return change.result, nil
}

func checkAdvancedBaseline[T any](before T, expected *T) error {
	if expected != nil && !reflect.DeepEqual(before, *expected) {
		return fmt.Errorf("%w: staged configuration changed; abort and restage", switches.ErrConflict)
	}
	return nil
}

// checkAdvancedVLANs protects domain membership and ingress PVIDs, including
// ports missing from the VLAN membership view but still pointing to the VLAN.
func (s writeState) checkAdvancedVLANs(vlans []int) error {
	var affected []string
	for _, id := range vlans {
		vlan, exists := s.vlans[id]
		if !exists {
			return fmt.Errorf("%w: VLAN %d", switches.ErrNotFound, id)
		}
		if s.protected[id] || !vlan.static {
			return fmt.Errorf("%w: VLAN %d is protected or dynamic", switches.ErrConflict, id)
		}
		affected = append(affected, vlan.Tagged...)
		affected = append(affected, vlan.Untagged...)
		for port, row := range s.ports {
			if row.PVID == id && !slices.Contains(vlan.Tagged, port) && !slices.Contains(vlan.Untagged, port) {
				return fmt.Errorf("%w: port %s uses VLAN %d as a PVID without membership", switches.ErrConflict, port, id)
			}
		}
	}
	s.orderedPorts(affected)
	affected = slices.Compact(affected)
	if err := s.checkPorts(affected); err != nil {
		return err
	}
	return s.checkPortMembership(affected)
}
