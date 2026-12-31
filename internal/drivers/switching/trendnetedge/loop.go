package trendnetedge

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const loopDetectionBoot = "1.00.003"

type protectedLoopState struct {
	enabled, spanningTree int
	interval, recovery    int
	policy                [][]*int
	management            nativeManagementIPv4
	running               writeState
}

func (d *device) MutateLoopDetection(ctx context.Context, intent switches.LoopDetectionIntent, apply bool) (switches.Result, error) {
	if err := intent.ValidateEnabled(); err != nil {
		return switches.Result{}, err
	}
	if d.identity.Boot != loopDetectionBoot || webmgmt.VerifiedOnly(ctx) {
		return switches.Result{}, switches.ErrUnsupported
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if apply {
		lock, err := lockApply(d.mac)
		if err != nil {
			return switches.Result{}, err
		}
		defer lock.Close()
	}
	data, err := d.script(ctx, "/DS/LBD.js")
	if err != nil {
		return switches.Result{}, err
	}
	enabled, err := data.number("ds_LBDEn", 0, 1)
	if err != nil {
		return switches.Result{}, err
	}
	before := switches.LoopDetectionConfig{Enabled: enabled == 1}
	if intent.Expected != nil && *intent.Expected != before {
		return switches.Result{}, fmt.Errorf("%w: EdgeSmart loop detection changed; abort and restage", switches.ErrConflict)
	}
	desired := switches.LoopDetectionConfig{Enabled: *intent.Enabled}
	result := switches.Result{Changed: before != desired, Before: before, After: desired}
	if !result.Changed {
		return result, nil
	}
	baseline, err := d.readProtectedLoopState(ctx, desired.Enabled)
	if err != nil {
		return switches.Result{}, err
	}
	if baseline.enabled != enabled {
		return switches.Result{}, fmt.Errorf("%w: EdgeSmart loop detection changed before validation", switches.ErrConflict)
	}
	if !apply {
		return result, nil
	}
	fresh, err := d.readProtectedLoopState(ctx, desired.Enabled)
	if err != nil {
		return switches.Result{}, err
	}
	if fresh.enabled != enabled || !baseline.samePolicy(fresh) {
		return switches.Result{}, fmt.Errorf("%w: EdgeSmart loop or protected switch state changed before apply", switches.ErrConflict)
	}
	form := url.Values{"lbdStatus": {"0"}}
	if desired.Enabled {
		form.Set("lbdStatus", "1")
		form.Set("lbdInterval", strconv.Itoa(fresh.interval))
		form.Set("lbdRecoverTime", strconv.Itoa(fresh.recovery))
	}
	if err := ctx.Err(); err != nil {
		return switches.Result{}, err
	}
	if _, err := d.request(ctx, http.MethodPost, "/cgi/lbdpersys.cgi", form); err != nil {
		return switches.Result{}, uncertain(err)
	}
	actual, err := d.readProtectedLoopState(ctx, desired.Enabled)
	if err != nil {
		return switches.Result{}, uncertain(err)
	}
	if (actual.enabled == 1) != desired.Enabled || !fresh.samePolicy(actual) {
		return switches.Result{}, uncertain(fmt.Errorf("native readback did not match the EdgeSmart loop detection change"))
	}
	return result, nil
}

func (a protectedLoopState) samePolicy(b protectedLoopState) bool {
	return a.spanningTree == b.spanningTree && a.interval == b.interval && a.recovery == b.recovery &&
		reflect.DeepEqual(a.policy, b.policy) && a.management == b.management &&
		a.running.sameConfig(b.running) && slices.Equal(a.running.ports, b.running.ports)
}

func (d *device) readProtectedLoopState(ctx context.Context, enabling bool) (protectedLoopState, error) {
	var protected protectedLoopState
	identity, mac, err := d.readIdentity(ctx)
	if err != nil {
		return protected, err
	}
	if identity != d.identity || mac != d.mac {
		return protected, fmt.Errorf("%w: EdgeSmart device identity changed", switches.ErrConflict)
	}
	data, err := d.script(ctx, "/DS/LBD.js")
	if err != nil {
		return protected, err
	}
	protected.enabled, err = data.number("ds_LBDEn", 0, 1)
	if err != nil {
		return protected, err
	}
	protected.interval, err = data.number("ds_LBDIntv", 1, 32767)
	if err != nil {
		return protected, err
	}
	protected.recovery, err = data.number("ds_LBDRecv", 0, 1000000)
	if err != nil || (protected.recovery != 0 && protected.recovery < 60) {
		return protected, fmt.Errorf("%w: EdgeSmart loop recovery timer cannot be preserved", switches.ErrConflict)
	}
	protected.policy, err = d.portStateTable(data, "ds_LBDList", 1, 0)
	if err != nil {
		return protected, fmt.Errorf("%w: EdgeSmart loop state is not clear: %v", switches.ErrConflict, err)
	}
	stp, err := d.script(ctx, "/DS/STP.js")
	if err != nil {
		return protected, err
	}
	protected.spanningTree, err = stp.number("ds_STPEn", 0, 1)
	if err != nil || (enabling && protected.spanningTree != 0) {
		return protected, fmt.Errorf("%w: EdgeSmart spanning tree must be confirmed disabled before enabling loop detection", switches.ErrConflict)
	}
	ipv4, management, err := d.readManagementIPv4(ctx)
	if err != nil {
		return protected, err
	}
	if ipv4.Effective == nil {
		return protected, fmt.Errorf("%w: EdgeSmart effective management IPv4 is unknown", switches.ErrConflict)
	}
	protected.management = management
	protected.running, err = d.readWriteState(ctx)
	if err != nil {
		return protected, err
	}
	for _, mask := range protected.running.trunks.enabledMasks() {
		if strings.Contains(mask, "1") {
			return protected, fmt.Errorf("%w: EdgeSmart loop detection requires no configured trunks", switches.ErrConflict)
		}
	}
	live := 0
	managementVLAN := protected.running.vlans[protected.running.management]
	for i, port := range protected.running.ports {
		if port.link == 0 {
			continue
		}
		live++
		if port.link != 2 || live > 1 || *protected.policy[i][0] != 0 || !protected.running.managementOn ||
			!managementMemberForLoop(managementVLAN, protected.running.pvids[i], i) {
			return protected, fmt.Errorf("%w: EdgeSmart loop detection permits only one live management port excluded from loop detection", switches.ErrConflict)
		}
	}
	return protected, nil
}

func managementMemberForLoop(vlan nativeVLAN, pvid, index int) bool {
	return vlan.id != 0 && (vlan.members[index] == 'T' || (vlan.members[index] == 'U' && pvid == vlan.id))
}
