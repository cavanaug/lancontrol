package tplinkeasymanaged

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"slices"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

type writableLoopState struct {
	enabled, spanningTree bool
	recovery              string
	policy                []int
	running               state
}

var loopRecoveryValue = regexp.MustCompile(`^[0-9]{2}:[0-5][0-9]$`)

func (d *device) MutateLoopDetection(ctx context.Context, intent switches.LoopDetectionIntent, apply bool) (switches.Result, error) {
	if err := intent.ValidateEnabled(); err != nil {
		return switches.Result{}, err
	}
	if d.mac == "" || webmgmt.VerifiedOnly(ctx) {
		return switches.Result{}, switches.ErrUnsupported
	}
	if apply {
		lock, err := d.lockApply()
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
	protected, err := d.readProtectedLoopState(ctx, desired.Enabled)
	if err != nil {
		return switches.Result{}, err
	}
	if protected.enabled != before.Enabled {
		return switches.Result{}, fmt.Errorf("%w: TP-Link loop settings changed before validation", switches.ErrConflict)
	}
	if !apply {
		return result, nil
	}
	fresh, err := d.readProtectedLoopState(ctx, desired.Enabled)
	if err != nil {
		return switches.Result{}, err
	}
	if protected.enabled != fresh.enabled || !protected.samePolicy(fresh) {
		return switches.Result{}, fmt.Errorf("%w: TP-Link loop or protected switch state changed before apply", switches.ErrConflict)
	}
	if err := ctx.Err(); err != nil {
		return switches.Result{}, err
	}
	value := "0"
	if desired.Enabled {
		value = "1"
	}
	_, sendErr := d.exchange(ctx, "/loop_prevention_set.cgi", "/"+loopPage, url.Values{"lpEn": {value}}, nil)
	actual, readErr := d.readProtectedLoopState(ctx, desired.Enabled)
	if sendErr != nil || readErr != nil || actual.enabled != desired.Enabled || !fresh.samePolicy(actual) {
		return switches.Result{}, fmt.Errorf("%w: could not verify TP-Link loop prevention and port policy", switches.ErrApplyUncertain)
	}
	return result, nil
}

func (a writableLoopState) samePolicy(b writableLoopState) bool {
	return a.spanningTree == b.spanningTree && a.recovery == b.recovery &&
		slices.Equal(a.policy, b.policy) && sameIGMPProtectedState(a.running, b.running)
}

func (d *device) readProtectedLoopState(ctx context.Context, enabling bool) (writableLoopState, error) {
	var protected writableLoopState
	page, err := d.read(ctx, loopPage)
	if err != nil {
		return protected, err
	}
	protected.enabled, err = loopEnabled(page)
	if err != nil {
		return protected, err
	}
	var recovery []string
	var ports []int
	if parseData(page, "recTime", &recovery) != nil || len(recovery) != 1 || !loopRecoveryValue.MatchString(recovery[0]) ||
		parseData(page, "portState", &ports) != nil || !enumRow(ports, d.profile.ports, 0, 0) {
		return protected, fmt.Errorf("%w: TP-Link loop timer or physical loop state is not clear", switches.ErrConflict)
	}
	protected.recovery = recovery[0]
	if d.profile.omadaV2 && (parseData(page, "lpPortEn", &protected.policy) != nil || !enumRow(protected.policy, d.profile.ports, 0, 1)) {
		return protected, fmt.Errorf("%w: TP-Link per-port loop policy is incomplete", switches.ErrConflict)
	}
	page, err = d.read(ctx, "cfg_STP_Config.html")
	if err != nil {
		return protected, err
	}
	var stp struct{ State *int }
	if parseData(page, "stp_ds", &stp) != nil || stp.State == nil || (*stp.State != 0 && *stp.State != 1) {
		return protected, fmt.Errorf("%w: TP-Link spanning-tree state is unknown", switches.ErrConflict)
	}
	protected.spanningTree = *stp.State == 1
	if enabling && protected.spanningTree {
		return protected, fmt.Errorf("%w: disable spanning tree before enabling TP-Link loop prevention", switches.ErrConflict)
	}
	protected.running, err = d.writeState(ctx)
	if err != nil {
		return protected, err
	}
	if protected.running.ip.Effective == nil {
		return protected, fmt.Errorf("%w: TP-Link effective management IPv4 is unknown", switches.ErrConflict)
	}
	for _, port := range protected.running.ports {
		if port.link != 0 || port.lag != 0 || port.loopState != 0 {
			return protected, fmt.Errorf("%w: TP-Link loop prevention requires all links down and no LAGs or loop-protected ports", switches.ErrConflict)
		}
	}
	return protected, nil
}
