package tplink

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

type protectedManagement struct {
	raw            json.RawMessage
	unresolvedDHCP bool
}

func (m protectedManagement) same(other protectedManagement) bool {
	return m.unresolvedDHCP == other.unresolvedDHCP && bytes.Equal(m.raw, other.raw)
}

func (d *device) MutateLoopDetection(ctx context.Context, intent switches.LoopDetectionIntent, apply bool) (switches.Result, error) {
	ctx = readsnapshot.Bypass(ctx)
	if err := intent.ValidateEnabled(); err != nil {
		return switches.Result{}, err
	}
	if d.mac == "" || webmgmt.VerifiedOnly(ctx) {
		return switches.Result{}, switches.ErrUnsupported
	}
	if apply {
		lock, err := lockDevice("apply", d.mac)
		if err != nil {
			return switches.Result{}, err
		}
		defer lock.Close()
	}
	before, err := d.LoopDetectionConfig(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if intent.Expected != nil && *intent.Expected != before {
		return switches.Result{}, fmt.Errorf("%w: TP-Link loop prevention changed; abort and restage", switches.ErrConflict)
	}
	desired := switches.LoopDetectionConfig{Enabled: *intent.Enabled}
	result := switches.Result{Changed: before != desired, Before: before, After: desired}
	if !result.Changed {
		return result, nil
	}
	baseline, management, err := d.readProtectedLoopState(ctx)
	if err != nil || !apply {
		return result, err
	}
	current, err := d.LoopDetectionConfig(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	fresh, freshManagement, err := d.readProtectedLoopState(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if current != before || !baseline.equalConfig(fresh) || !management.same(freshManagement) {
		return switches.Result{}, fmt.Errorf("%w: TP-Link loop or protected switch state changed before apply", switches.ErrConflict)
	}
	if err := ctx.Err(); err != nil {
		return switches.Result{}, err
	}
	value := "0"
	if desired.Enabled {
		value = "1"
	}
	_, sendErr := d.applyForm(ctx, "/loop_prevention_set.cgi", "/LoopPreventionRpm.htm",
		url.Values{"lpEn": {value}, "apply": {"Apply"}}, loopGroup, portGroup)
	actual, readErr := d.LoopDetectionConfig(ctx)
	protected, actualManagement, protectionErr := d.readProtectedLoopState(ctx)
	if sendErr != nil || readErr != nil || protectionErr != nil || actual != desired ||
		!fresh.equalConfig(protected) || !management.same(actualManagement) {
		return switches.Result{}, fmt.Errorf("%w: could not verify TP-Link loop prevention and protected state", switches.ErrApplyUncertain)
	}
	return result, nil
}

func (d *device) readProtectedLoopState(ctx context.Context) (writeState, protectedManagement, error) {
	running, management, err := d.readProtectedState(ctx)
	if err != nil {
		return writeState{}, protectedManagement{}, err
	}
	if management.unresolvedDHCP {
		return writeState{}, protectedManagement{}, fmt.Errorf("%w: TP-Link management IPv4 and VLAN are unconfirmed", switches.ErrConflict)
	}
	// This firmware can block any port and has no per-port exclusion or loop table.
	for i := range portCount {
		if running.ports.Negotiated[i] != 0 || running.ports.LAG[i] != 0 {
			return writeState{}, protectedManagement{}, fmt.Errorf("%w: TP-Link loop prevention requires all physical links down and no LAGs", switches.ErrConflict)
		}
	}
	return running, management, nil
}

func (d *device) readProtectedState(ctx context.Context) (writeState, protectedManagement, error) {
	mac, err := d.readIdentity(ctx)
	if err != nil {
		return writeState{}, protectedManagement{}, err
	}
	if mac != d.mac {
		return writeState{}, protectedManagement{}, fmt.Errorf("%w: TP-Link device identity changed", switches.ErrConflict)
	}
	// Keep the complete native declaration for comparison, including fields
	// the typed IPv4 reader does not expose.
	var management protectedManagement
	if err := d.readData(ctx, managementIPv4View, "ip_ds", &management.raw); err != nil {
		return writeState{}, protectedManagement{}, err
	}
	var data managementIPv4Data
	if err := json.Unmarshal(management.raw, &data); err != nil {
		return writeState{}, protectedManagement{}, fmt.Errorf("%w: invalid TP-Link management IPv4 layout", switches.ErrConflict)
	}
	ip, err := data.managementIPv4()
	management.unresolvedDHCP = ip.Mode == switches.IPv4DHCP && ip.Effective == nil
	if err != nil || (!management.unresolvedDHCP && (ip.Effective == nil || data.VLAN == nil)) ||
		(data.VLAN != nil && !validVLAN(*data.VLAN)) {
		return writeState{}, protectedManagement{}, fmt.Errorf("%w: TP-Link management IPv4 and VLAN are unconfirmed", switches.ErrConflict)
	}
	running, err := d.readWriteState(ctx)
	if err != nil {
		return writeState{}, protectedManagement{}, err
	}
	if data.VLAN != nil && running.vlanEnabled {
		if _, known := running.vlans[*data.VLAN]; !known {
			return writeState{}, protectedManagement{}, fmt.Errorf("%w: TP-Link management VLAN is absent from inventory", switches.ErrConflict)
		}
	}
	return running, management, nil
}
