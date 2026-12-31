package netgear

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
)

const cableCommand = "diag_copper"

func (d *device) CableTest(ctx context.Context, port string) (switches.CableTestResult, error) {
	if d.verifiedOnly || d.Identity().Boot != "1.0.0.1" || d.serial == "" {
		return switches.CableTestResult{}, switches.ErrUnsupported
	}
	index := slices.Index(d.portLabels[:d.profile.ports], port)
	if index < 0 {
		return switches.CableTestResult{}, switches.ErrNotFound
	}
	token, unlock, err := d.beginConfigurationSession(ctx, true)
	if err != nil {
		return switches.CableTestResult{}, err
	}
	defer unlock()
	if !validFormToken(token) {
		return switches.CableTestResult{}, errors.New("NETGEAR cable test form token is missing or invalid")
	}
	identity, err := d.readIdentity(ctx)
	if err != nil {
		return switches.CableTestResult{}, err
	}
	if !d.profile.matches(identity) || identity.Boot != d.Identity().Boot {
		return switches.CableTestResult{}, fmt.Errorf("%w: NETGEAR cable test profile changed", switches.ErrConflict)
	}
	var initial struct {
		Ports []struct {
			Result string `json:"result"`
		} `json:"ports"`
	}
	if err := d.get(ctx, cableCommand, &initial); err != nil {
		return switches.CableTestResult{}, err
	}
	if len(initial.Ports) != d.profile.ports {
		return switches.CableTestResult{}, errors.New("NETGEAR cable test port table has an unexpected layout")
	}
	lags, err := d.LinkAggregation(ctx)
	if err != nil {
		return switches.CableTestResult{}, err
	}
	loops, err := d.LoopDetectionPorts(ctx)
	if err != nil {
		return switches.CableTestResult{}, err
	}
	ports, err := d.PortStatus(readsnapshot.Bypass(ctx))
	if err != nil {
		return switches.CableTestResult{}, err
	}
	blocked := loops[index].Status == "D-disabled" || cableStatusKey(initial.Ports[index].Result) != "txtUntested"
	if err := switches.CheckCableTestPort(ports[index], "", lags, blocked); err != nil {
		return switches.CableTestResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return switches.CableTestResult{}, err
	}
	return d.runCableTest(ctx, port, index, token)
}

func cableStatusKey(value string) string {
	if rest, ok := strings.CutPrefix(value, "lang('diag',"); ok {
		return strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(rest), "'"), "')")
	}
	return value
}

func (d *device) runCableTest(ctx context.Context, port string, index int, token string) (switches.CableTestResult, error) {
	var response struct {
		Status string `json:"status"`
		Ports  []struct {
			Port      *int            `json:"port"`
			Result    string          `json:"result"`
			Length    json.RawMessage `json:"length"`
			LengthMin *float64        `json:"length_min"`
			LengthMax *float64        `json:"length_max"`
			Fault     json.RawMessage `json:"failloc"`
			FaultMin  *float64        `json:"failloc_min"`
			FaultMax  *float64        `json:"failloc_max"`
		} `json:"ports"`
	}
	uncertain := fmt.Errorf("%w: NETGEAR did not return a complete cable result for port %s", switches.ErrApplyUncertain, port)
	form := url.Values{"selEntry": {strconv.Itoa(index)}}
	if err := d.postForm(ctx, cableCommand, form.Encode(), token, &response); err != nil || response.Status != "ok" || len(response.Ports) != 1 {
		return switches.CableTestResult{}, uncertain
	}
	row := response.Ports[0]
	status := map[string]string{
		"txtNormal": "normal", "txtOpenCable": "open", "txtShortCable": "short", "txtNoCable": "no_cable",
		"txtCableTestFailed": "test_failed", "txtInvalidCableType": "invalid_cable_type",
	}[cableStatusKey(row.Result)]
	length, lengthOK := cableRange(row.Length, row.LengthMin, row.LengthMax)
	fault, faultOK := cableRange(row.Fault, row.FaultMin, row.FaultMax)
	if row.Port == nil || *row.Port != index || status == "" || !lengthOK || !faultOK {
		return switches.CableTestResult{}, uncertain
	}
	return switches.CableTestResult{Port: port, Status: status, LengthRangeMeters: length, FaultRangeMeters: fault}, nil
}

func cableRange(marker json.RawMessage, min, max *float64) (*switches.CableRange, bool) {
	if min == nil && max == nil {
		return nil, len(marker) == 0 || string(marker) == "null"
	}
	if min == nil || max == nil || *min < 0 || *max < *min {
		return nil, false
	}
	return &switches.CableRange{Min: *min, Max: *max}, true
}
