package tplinkeasymanaged

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strconv"

	"github.com/cavanaug/lancontrol/internal/switches"
)

type writableIGMP struct {
	enabled, suppression, fastLeave, staticRouter, vlanState int
	portFastLeave                                            []int
}

func (d *device) readWritableIGMP(ctx context.Context) (writableIGMP, error) {
	page, data, err := d.readIGMPPage(ctx)
	if err != nil {
		return writableIGMP{}, err
	}
	if data.FastLeave == nil || (*data.FastLeave != 0 && *data.FastLeave != 1) ||
		data.StaticRouter == nil || *data.StaticRouter < 0 || *data.StaticRouter>>d.profile.ports != 0 ||
		data.VLANState == nil || *data.VLANState != 2 {
		return writableIGMP{}, fmt.Errorf("incomplete TP-Link writable IGMP configuration")
	}
	result := writableIGMP{
		enabled: *data.Enabled, suppression: *data.Suppression, fastLeave: *data.FastLeave,
		staticRouter: *data.StaticRouter, vlanState: *data.VLANState,
	}
	if d.profile.omadaV2 {
		if err := parseData(page, "fast_leave", &result.portFastLeave); err != nil {
			return writableIGMP{}, err
		}
		if !enumRow(result.portFastLeave, d.profile.ports, 0, 1) {
			return writableIGMP{}, fmt.Errorf("invalid TP-Link per-port IGMP fast-leave table")
		}
	}
	return result, nil
}

func (data writableIGMP) global() switches.MulticastSnoopingGlobal {
	return switches.MulticastSnoopingGlobal{Enabled: data.enabled == 1, ReportSuppression: &data.suppression}
}

func (a writableIGMP) equal(b writableIGMP) bool {
	return a.enabled == b.enabled && a.suppression == b.suppression &&
		a.fastLeave == b.fastLeave && a.staticRouter == b.staticRouter && a.vlanState == b.vlanState &&
		slices.Equal(a.portFastLeave, b.portFastLeave)
}

func (d *device) UpdateIGMP(ctx context.Context, intent switches.MulticastSnoopingIntent, apply bool) (switches.Result, error) {
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	if d.mac == "" || intent.Global == nil {
		return switches.Result{}, switches.ErrUnsupported
	}
	global := intent.Global
	if global.ReportSuppression != nil && *global.ReportSuppression > 1 {
		return switches.Result{}, switches.ErrInvalidRequest
	}
	if apply {
		lock, err := d.lockApply()
		if err != nil {
			return switches.Result{}, err
		}
		defer lock.Close()
	}
	d.igmpRead.Lock()
	defer d.igmpRead.Unlock()

	before, err := d.readWritableIGMP(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if expected := global.Expected; expected != nil &&
		(expected.ReportSuppression == nil || expected.Enabled != (before.enabled == 1) ||
			*expected.ReportSuppression != before.suppression || expected.ValidateIPv4Headers != nil || expected.Mode != "") {
		return switches.Result{}, fmt.Errorf("%w: TP-Link global IGMP settings changed", switches.ErrConflict)
	}

	desired := before
	form := url.Values{}
	if global.Enabled != nil && *global.Enabled != (before.enabled == 1) {
		desired.enabled = 0
		if *global.Enabled {
			desired.enabled = 1
		}
		form.Set("igmp_mode", strconv.Itoa(desired.enabled))
	}
	if global.ReportSuppression != nil && *global.ReportSuppression != before.suppression {
		desired.suppression = *global.ReportSuppression
		form.Set("reportSu_mode", strconv.Itoa(desired.suppression))
	}
	result := switches.Result{Changed: len(form) != 0, Before: before.global(), After: desired.global()}
	if !result.Changed {
		return result, nil
	}

	running, err := d.writeState(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	var live int
	for _, port := range running.ports {
		live += port.link
		if port.lag != 0 || port.loopState != 0 {
			return switches.Result{}, fmt.Errorf("%w: TP-Link global IGMP changes require no LAGs or loop-protected ports", switches.ErrConflict)
		}
	}
	if live > 1 || before.staticRouter != 0 {
		return switches.Result{}, fmt.Errorf("%w: TP-Link global IGMP changes require at most one live link and no static router ports", switches.ErrConflict)
	}
	if running.ip.Effective == nil {
		return switches.Result{}, fmt.Errorf("%w: TP-Link global IGMP changes require a known effective management IPv4 address", switches.ErrConflict)
	}
	if !apply {
		return result, nil
	}
	fresh, err := d.readWritableIGMP(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if !before.equal(fresh) {
		return switches.Result{}, fmt.Errorf("%w: TP-Link global IGMP settings changed before apply", switches.ErrConflict)
	}
	protected, err := d.writeState(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if !sameIGMPProtectedState(running, protected) {
		return switches.Result{}, fmt.Errorf("%w: TP-Link port, VLAN, or management state changed before IGMP apply", switches.ErrConflict)
	}
	if err := ctx.Err(); err != nil {
		return switches.Result{}, err
	}
	_, sendErr := d.exchange(ctx, "/igmpSnooping.cgi", "/"+igmpPage, form, nil)
	actual, readErr := d.readWritableIGMP(ctx)
	after, stateErr := d.writeState(ctx)
	if sendErr != nil || readErr != nil || stateErr != nil || !desired.equal(actual) || !sameIGMPProtectedState(protected, after) {
		return switches.Result{}, fmt.Errorf("%w: could not verify TP-Link global IGMP change", switches.ErrApplyUncertain)
	}
	result.After = actual.global()
	return result, nil
}

func sameIGMPProtectedState(before, after state) bool {
	return before.equalConfig(after) && before.ip.Effective != nil && after.ip.Effective != nil &&
		*before.ip.Effective == *after.ip.Effective &&
		slices.EqualFunc(before.ports, after.ports, func(a, b port) bool {
			return a.link == b.link && a.lag == b.lag && a.loopState == b.loopState
		})
}
