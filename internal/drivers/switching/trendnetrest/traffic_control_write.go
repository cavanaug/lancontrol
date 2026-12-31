package trendnetrest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func (d *device) hasTrafficControl() bool {
	return d.writeUI && d.profile.is3102Stock()
}

type trafficEdit[T any] struct {
	result  switches.Result
	desired T
	path    string
	payload any
	check   func(writeState) error
}

func trafficResult[T any](before, after T, expected *T) (switches.Result, error) {
	if expected != nil && !reflect.DeepEqual(*expected, before) {
		return switches.Result{}, fmt.Errorf("%w: traffic-control configuration changed; abort and restage", switches.ErrConflict)
	}
	return switches.Result{Changed: !reflect.DeepEqual(before, after), Before: before, After: after}, nil
}

func applyTrafficField[T any](field, value *T) {
	if value != nil {
		*field = *value
	}
}

// applyTrafficEdit compares the full policy baseline. Its readers leave out
// operational state such as the elected querier version and learned bindings.
func applyTrafficEdit[T any](ctx context.Context, d *device, apply bool, read func(context.Context) (T, error),
	plan func(T) (trafficEdit[T], error),
) (switches.Result, error) {
	if !d.hasTrafficControl() || !d.layer2DraftWrites || d.mac == "" {
		return switches.Result{}, switches.ErrUnsupported
	}
	if apply {
		lock, err := lockApply(d.mac)
		if err != nil {
			return switches.Result{}, err
		}
		defer lock.Close()
		if err := d.checkWriteIdentity(ctx); err != nil {
			return switches.Result{}, err
		}
	}
	before, err := read(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	edit, err := plan(before)
	if err != nil {
		return switches.Result{}, err
	}
	if !edit.result.Changed {
		return edit.result, nil
	}
	guard, err := d.readWriteState(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if err := edit.check(guard); err != nil {
		return switches.Result{}, err
	}
	if !apply {
		return edit.result, nil
	}

	latest, err := read(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if !reflect.DeepEqual(before, latest) {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet traffic-control policy changed before apply", switches.ErrConflict)
	}
	fresh, err := d.readWriteState(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if !guard.equalConfig(fresh) {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet protected state changed before apply", switches.ErrConflict)
	}
	if err := edit.check(fresh); err != nil {
		return switches.Result{}, err
	}
	body, err := json.Marshal(edit.payload)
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
	err = d.rest(ctx, http.MethodPatch, edit.path, d.token, body, nil)
	d.mu.RUnlock()
	if err != nil {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet traffic-control write to %s failed", switches.ErrApplyUncertain, edit.path)
	}
	actual, err := read(ctx)
	if err != nil || !reflect.DeepEqual(edit.desired, actual) {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet traffic-control readback differs at %s", switches.ErrApplyUncertain, edit.path)
	}
	actualGuard, err := d.readWriteState(ctx)
	if err != nil || !fresh.equalConfig(actualGuard) || edit.check(actualGuard) != nil {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet affected state could not be verified after %s", switches.ErrApplyUncertain, edit.path)
	}
	return edit.result, nil
}

func trafficVLANMembers(state writeState, id int) ([]string, error) {
	vlan, exists := state.vlans[id]
	if !exists {
		return nil, fmt.Errorf("%w: VLAN %d is missing from TRENDnet VLAN inventory", switches.ErrConflict, id)
	}
	if state.protected[id] || !vlan.static {
		return nil, fmt.Errorf("%w: TRENDnet VLAN %d is protected or non-static", switches.ErrConflict, id)
	}
	members := append(slices.Clone(vlan.Tagged), vlan.Untagged...)
	for port, row := range state.ports {
		if row.PVID == id && !slices.Contains(members, port) {
			return nil, fmt.Errorf("%w: TRENDnet port %s uses VLAN %d as its PVID without membership", switches.ErrConflict, port, id)
		}
	}
	return members, nil
}

func trafficVLANInventoryMatches[T any](state writeState, rows []T, id func(T) int) bool {
	if len(rows) != len(state.vlans) {
		return false
	}
	for _, row := range rows {
		if _, ok := state.vlans[id(row)]; !ok {
			return false
		}
	}
	return true
}

func checkTrafficPorts(state writeState, ports []string) error {
	if err := state.checkPorts(ports); err != nil {
		return err
	}
	return state.checkPortMembership(ports)
}
