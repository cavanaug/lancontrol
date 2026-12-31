package trendnetrest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const (
	stormControlPath = "/api/ports/stormcontrol"
	portQoSPath      = "/api/system/settings/qos/ports"
)

func validStormRate(rate int) bool {
	return rate >= 0 && rate <= 10_000_000 && rate%16 == 0
}

func (d *device) StormControl(ctx context.Context) ([]switches.StormControl, error) {
	var reply struct {
		Rows []struct {
			Port      int  `json:"portNo"`
			Broadcast *int `json:"broadcast"`
			Multicast *int `json:"unknownMulticast"`
			Unicast   *int `json:"unknownUnicast"`
		} `json:"stormCtrlConfs"`
	}
	if err := d.get(ctx, stormControlPath, &reply); err != nil {
		return nil, err
	}
	rows := make([]switches.StormControl, len(reply.Rows))
	for i, row := range reply.Rows {
		if row.Broadcast == nil || row.Multicast == nil || row.Unicast == nil ||
			!validStormRate(*row.Broadcast) || !validStormRate(*row.Multicast) || !validStormRate(*row.Unicast) {
			return nil, errors.New("TRENDnet storm-control rates are incomplete or invalid")
		}
		rows[i] = switches.StormControl{
			Port: strconv.Itoa(row.Port), BroadcastKbps: *row.Broadcast,
			UnknownMulticastKbps: *row.Multicast, UnknownUnicastKbps: *row.Unicast,
		}
	}
	return orderedPolicyRows(d.profile, rows, func(row switches.StormControl) string { return row.Port })
}

func (d *device) PortQoS(ctx context.Context) ([]switches.PortQoS, error) {
	var reply struct {
		Rows []struct {
			Port  int   `json:"portID"`
			COS   *int  `json:"cosValue"`
			Trust *bool `json:"trustEnable"`
		} `json:"qosPortConfs"`
	}
	if err := d.get(ctx, portQoSPath, &reply); err != nil {
		return nil, err
	}
	rows := make([]switches.PortQoS, len(reply.Rows))
	for i, row := range reply.Rows {
		if row.COS == nil || *row.COS < 0 || *row.COS > 7 || row.Trust == nil {
			return nil, errors.New("TRENDnet port QoS settings are incomplete or invalid")
		}
		rows[i] = switches.PortQoS{Port: strconv.Itoa(row.Port), COS: *row.COS, Trust: *row.Trust}
	}
	return orderedPolicyRows(d.profile, rows, func(row switches.PortQoS) string { return row.Port })
}

func orderedPolicyRows[T any](p profile, rows []T, portID func(T) string) ([]T, error) {
	if len(rows) != p.physicalPorts {
		return nil, errors.New("TRENDnet port policy table is incomplete")
	}
	out, seen := make([]T, len(rows)), p.portSet()
	for _, row := range rows {
		number := p.portNumber(portID(row))
		if number == 0 || number > p.physicalPorts || seen[number] {
			return nil, errors.New("TRENDnet port policy table contains an invalid or duplicate port")
		}
		seen[number] = true
		out[number-1] = row
	}
	return out, nil
}

func (d *device) mutateStormControl(ctx context.Context, req switches.Mutation, apply bool) (switches.Result, error) {
	intent := req.StormControl
	if req.Action != "update" || intent == nil {
		return switches.Result{}, switches.ErrInvalidRequest
	}
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	for _, rate := range []*int{intent.BroadcastKbps, intent.UnknownMulticastKbps, intent.UnknownUnicastKbps} {
		if rate != nil && !validStormRate(*rate) {
			return switches.Result{}, fmt.Errorf("%w: storm-control rates must be multiples of 16 kbps, from 0 to 10000000", switches.ErrInvalidRequest)
		}
	}
	return applyPortPolicy(ctx, d, apply, stormControlPath, intent.Port, intent.Expected, d.StormControl, intent.Overlay,
		func(port int, row switches.StormControl) any {
			return []map[string]any{{
				"portNo": port, "broadcast": row.BroadcastKbps, "unknownMulticast": row.UnknownMulticastKbps,
				"unknownUnicast": row.UnknownUnicastKbps,
			}}
		})
}

func (d *device) mutatePortQoS(ctx context.Context, req switches.Mutation, apply bool) (switches.Result, error) {
	intent := req.PortQoS
	if req.Action != "update" || intent == nil {
		return switches.Result{}, switches.ErrInvalidRequest
	}
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	return applyPortPolicy(ctx, d, apply, portQoSPath, intent.Port, intent.Expected, d.PortQoS, intent.Overlay,
		func(port int, row switches.PortQoS) any {
			return []map[string]any{{"portNo": port, "cosValue": row.COS, "trustEnable": row.Trust}}
		})
}

func applyPortPolicy[T comparable](
	ctx context.Context, d *device, apply bool, path, port string, expected *T,
	read func(context.Context) ([]T, error), overlay func(T) T, payload func(int, T) any,
) (switches.Result, error) {
	if !d.profile.is3102Stock() {
		return switches.Result{}, switches.ErrUnsupported
	}
	number := d.profile.portNumber(port)
	if number == 0 || number > d.profile.physicalPorts {
		return switches.Result{}, switches.ErrNotFound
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
	rows, err := read(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	before := rows[number-1]
	if expected != nil && *expected != before {
		return switches.Result{}, fmt.Errorf("%w: staged port policy changed; abort and restage", switches.ErrConflict)
	}
	after := overlay(before)
	result := switches.Result{Changed: before != after, Before: before, After: after}
	if !result.Changed {
		return result, nil
	}
	guard, err := d.readWriteState(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if err := guard.checkPorts([]string{port}); err != nil {
		return switches.Result{}, err
	}
	if err := guard.checkPortMembership([]string{port}); err != nil {
		return switches.Result{}, err
	}
	if !apply {
		return result, nil
	}
	latest, err := read(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if !slices.Equal(rows, latest) {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet port policy table changed before apply", switches.ErrConflict)
	}
	fresh, err := d.readWriteState(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if !guard.equalConfig(fresh) {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet protected configuration changed before apply", switches.ErrConflict)
	}
	if err := fresh.checkPorts([]string{port}); err != nil {
		return switches.Result{}, err
	}
	if err := fresh.checkPortMembership([]string{port}); err != nil {
		return switches.Result{}, err
	}
	body, err := json.Marshal(payload(number, after))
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
	sendErr := d.rest(ctx, http.MethodPatch, path, d.token, body, nil)
	d.mu.RUnlock()
	if sendErr != nil {
		return switches.Result{}, fmt.Errorf("%w: could not verify TRENDnet port policy", switches.ErrApplyUncertain)
	}
	rows[number-1] = after
	actual, err := read(ctx)
	if err != nil || !slices.Equal(rows, actual) {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet port policy readback differs", switches.ErrApplyUncertain)
	}
	fresh, err = d.readWriteState(ctx)
	if err != nil || !guard.equalConfig(fresh) || fresh.checkPorts([]string{port}) != nil || fresh.checkPortMembership([]string{port}) != nil {
		return switches.Result{}, fmt.Errorf("%w: affected TRENDnet state could not be verified", switches.ErrApplyUncertain)
	}
	return result, nil
}
