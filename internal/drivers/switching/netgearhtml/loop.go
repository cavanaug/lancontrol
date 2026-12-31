package netgearhtml

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const (
	keepAlivePath = "/KeepAlive.html"
	keepAliveForm = `form[action="` + keepAlivePath + `/a1"]`
	keepAliveBoot = "B1.0.0.5"
)

type keepAliveGlobals struct {
	mode, interval, threshold, recovery string
}

type keepAlivePort struct {
	label, admin, detected, action, state string
	count                                 uint64
}

func (p keepAlivePort) status() string {
	switch {
	case p.state == "D-disabled" || p.detected == "Yes" && p.state == "Disable":
		return "D-disabled"
	case p.admin == "Enable" && p.state == "Enable":
		return "Enabled"
	default:
		return "Disabled"
	}
}

func (d *device) LoopDetectionConfig(ctx context.Context) (switches.LoopDetectionConfig, error) {
	_, globals, err := d.readKeepAlive(ctx)
	if err != nil {
		return switches.LoopDetectionConfig{}, err
	}
	return switches.LoopDetectionConfig{Enabled: globals.mode == "Enable"}, nil
}

func (d *device) LoopProtection(ctx context.Context) (switches.LoopStatus, error) {
	form, globals, err := d.readKeepAlive(ctx)
	if err != nil {
		return switches.LoopStatus{}, err
	}
	status := switches.LoopStatus{Mode: globals.mode + "d", Interval: globals.interval, Recovery: globals.recovery}
	// Some rendered pages supply the global table without an interface view.
	if form.Find(`[id="3_2_1"]`).Length() == 0 {
		return status, nil
	}
	ports, err := readKeepAlivePorts(form)
	if err != nil {
		return switches.LoopStatus{}, err
	}
	for _, port := range ports {
		status.Ports = append(status.Ports, switches.LoopPortStatus{Port: port.label, State: port.status()})
	}
	return status, nil
}

func (d *device) LoopDetectionPorts(ctx context.Context) ([]switches.LoopDetectionPortStatus, error) {
	form, _, err := d.readKeepAlive(ctx)
	if err != nil {
		return nil, err
	}
	ports, err := readKeepAlivePorts(form)
	if err != nil {
		return nil, err
	}
	result := make([]switches.LoopDetectionPortStatus, len(ports))
	for i, port := range ports {
		result[i] = switches.LoopDetectionPortStatus{Port: port.label, Status: port.status()}
	}
	return result, nil
}

func (d *device) readKeepAlive(ctx context.Context) (*goquery.Selection, keepAliveGlobals, error) {
	if d.identity.Boot != keepAliveBoot {
		return nil, keepAliveGlobals{}, switches.ErrUnsupported
	}
	page, err := d.page(ctx, "Read loop detection", keepAlivePath, loginPath, nil)
	if err != nil {
		return nil, keepAliveGlobals{}, err
	}
	form := page.Find(keepAliveForm)
	mode, modeOK := xuiInput(form, "v_1_1_1")
	interval, intervalOK := ntpFormNumber(form, "v_1_2_1", 1, 10)
	threshold, thresholdOK := ntpFormNumber(form, "v_1_3_1", 1, 10)
	recovery, recoveryOK := ntpFormNumber(form, "v_1_4_1", 0, 604800)
	if form.Length() != 1 || !isPostForm(form) || !modeOK || (mode != "Enable" && mode != "Disable") ||
		!intervalOK || !thresholdOK || !recoveryOK {
		return nil, keepAliveGlobals{}, errors.New("NETGEAR KeepAlive global settings are incomplete or invalid")
	}
	return form, keepAliveGlobals{mode: mode, interval: strconv.Itoa(interval), threshold: strconv.Itoa(threshold), recovery: strconv.Itoa(recovery)}, nil
}

func readKeepAlivePorts(form *goquery.Selection) ([physicalPorts]keepAlivePort, error) {
	var ports [physicalPorts]keepAlivePort
	rows := form.Find(`tr[id="3_2"]`).FilterFunction(func(_ int, row *goquery.Selection) bool {
		return row.ChildrenFiltered(`[id="3_2_1"]`).Find("input[type=hidden]").Length() != 0
	})
	for _, row := range rows.EachIter() {
		fields, err := tableFields(row, "3_2_", "1", "2", "3", "4", "6", "7")
		if err != nil {
			return ports, err
		}
		label, admin, detected, action, state := fields[0], fields[1], fields[2], fields[4], fields[5]
		index := interfaceNumber(label)
		count, countErr := strconv.ParseUint(fields[3], 10, 32)
		if index < 1 || index > physicalPorts || ports[index-1].label != "" ||
			(admin != "Enable" && admin != "Disable") || (detected != "No" && detected != "Yes") ||
			(action != "Log" && action != "Disable" && action != "Both") ||
			(state != "Enable" && state != "Disable" && state != "D-disabled") || countErr != nil {
			return ports, errors.New("invalid NETGEAR Keep Alive port state")
		}
		ports[index-1] = keepAlivePort{label: label, admin: admin, detected: detected, action: action, state: state, count: count}
	}
	if rows.Length() != physicalPorts {
		return ports, errors.New("incomplete NETGEAR Keep Alive port state")
	}
	return ports, nil
}

func (d *device) MutateLoopDetection(ctx context.Context, intent switches.LoopDetectionIntent, apply bool) (switches.Result, error) {
	if err := intent.ValidateEnabled(); err != nil {
		return switches.Result{}, err
	}
	unlock, err := d.beginQualifiedConfiguration(ctx, apply)
	if err != nil {
		return switches.Result{}, err
	}
	defer unlock()
	form, before, err := d.readKeepAlive(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	current := switches.LoopDetectionConfig{Enabled: before.mode == "Enable"}
	desired := switches.LoopDetectionConfig{Enabled: *intent.Enabled}
	if intent.Expected != nil && current != *intent.Expected {
		return switches.Result{}, fmt.Errorf("%w: NETGEAR Keep Alive changed; abort and restage", switches.ErrConflict)
	}
	result := switches.Result{Changed: current != desired, Before: current, After: desired}
	if !result.Changed {
		return result, nil
	}
	ports, err := readKeepAlivePorts(form)
	if err != nil {
		return switches.Result{}, err
	}
	if err := d.checkKeepAliveGuard(ctx, ports); err != nil {
		return switches.Result{}, err
	}
	after := before
	after.mode = "Disable"
	if desired.Enabled {
		after.mode = "Enable"
	}
	if apply {
		freshForm, fresh, err := d.readKeepAlive(ctx)
		if err != nil {
			return switches.Result{}, err
		}
		freshPorts, err := readKeepAlivePorts(freshForm)
		if err != nil {
			return switches.Result{}, err
		}
		if fresh != before || freshPorts != ports {
			return switches.Result{}, fmt.Errorf("%w: NETGEAR Keep Alive changed before Apply", switches.ErrConflict)
		}
		form = freshForm
	}
	values, err := keepAliveApply(form, after)
	if err != nil || !apply {
		return result, err
	}
	if err := ctx.Err(); err != nil {
		return switches.Result{}, err
	}
	reply, err := d.postChange(ctx, "Apply loop detection", keepAlivePath+"/a1", keepAlivePath, values)
	if err != nil || !xuiAck(reply, keepAlivePath) {
		return switches.Result{}, fmt.Errorf("%w: NETGEAR Keep Alive Apply was not acknowledged", switches.ErrApplyUncertain)
	}
	check, actual, err := d.readKeepAlive(ctx)
	if err != nil || actual != after {
		return switches.Result{}, fmt.Errorf("%w: NETGEAR Keep Alive global readback differs", switches.ErrApplyUncertain)
	}
	actualPorts, err := readKeepAlivePorts(check)
	if err != nil || actualPorts != ports || d.checkQualifiedConfigurationIdentity(ctx) != nil || d.checkKeepAliveGuard(ctx, actualPorts) != nil {
		return switches.Result{}, fmt.Errorf("%w: NETGEAR Keep Alive interface readback differs", switches.ErrApplyUncertain)
	}
	return result, nil
}

func keepAliveApply(form *goquery.Selection, globals keepAliveGlobals) (url.Values, error) {
	token, err := csrfToken(form)
	if err != nil {
		return nil, err
	}
	values, err := buildXUIValues(form, keepAlivePath, token)
	if err != nil {
		return nil, err
	}
	for key, want := range map[string]string{
		"v_3_1_1": "1", "v_3_3_1": "1", "v_3_1_2": "^Physical$", "v_3_3_2": "^Physical$", "v_5_1_4": "Apply",
	} {
		if got, ok := xuiInput(form, key); !ok || got != want {
			return nil, errors.New("NETGEAR Keep Alive Apply controls are incomplete")
		}
		values.Set(key, want)
	}
	values.Set("v_3_1_1_extn", "1")
	values.Set("v_3_3_1_extn", "1")
	values.Set("inputBox_interface_3_1_2", "")
	values.Set("inputBox_interface_3_3_2", "")
	values.Set("v_g_3_2_10", "Add")
	values["v_1_1_1"] = []string{globals.mode, globals.mode}
	values["v_1_2_1"] = []string{globals.interval, globals.interval}
	values["v_1_3_1"] = []string{globals.threshold, globals.threshold}
	values["v_1_4_1"] = []string{globals.recovery, globals.recovery}
	return values, nil
}

func (d *device) checkKeepAliveGuard(ctx context.Context, ports [physicalPorts]keepAlivePort) error {
	lags, err := d.liveLAGGroups(ctx)
	if err != nil {
		return err
	}
	if len(lags) != 0 {
		return fmt.Errorf("%w: NETGEAR Keep Alive requires standalone interfaces", switches.ErrConflict)
	}
	status, err := d.loadPortStatusRows(ctx)
	if err != nil {
		return err
	}
	live := 0
	for i, port := range ports {
		row := status[i]
		if port.detected != "No" || port.status() == "D-disabled" || row.LinkUp == nil || row.Enabled == nil ||
			row.kind != "Normal" || !strings.EqualFold(row.Port, port.label) {
			return fmt.Errorf("%w: NETGEAR Keep Alive interface state cannot be protected", switches.ErrConflict)
		}
		if *row.LinkUp {
			live++
			if live > 1 || !*row.Enabled || (port.admin == "Enable" && port.action != "Log") {
				return fmt.Errorf("%w: NETGEAR Keep Alive requires a quiescent switch or one live link protected from shutdown", switches.ErrConflict)
			}
		}
	}
	return nil
}
