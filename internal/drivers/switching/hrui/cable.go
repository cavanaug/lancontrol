package hrui

import (
	"context"
	"fmt"
	"net/url"
	"reflect"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

// The exact draft firmware images contain this form but do not link it from
// the normal menu. Qualify the rendered form before submitting a selector.
const cablePage = "/info.cgi?page=cable_diag"

type cableObservation struct {
	control string
	result  switches.CableTestResult
}

func (d *Device) CableTest(ctx context.Context, port string) (switches.CableTestResult, error) {
	ctx = readsnapshot.Bypass(ctx)
	if d.profile == nil || d.profile.copperPorts == 0 || d.mac == "" || webmgmt.VerifiedOnly(ctx) {
		return switches.CableTestResult{}, switches.ErrUnsupported
	}
	number, err := strconv.Atoi(port)
	if err != nil || number < 1 || number > d.profile.ports || strconv.Itoa(number) != port {
		return switches.CableTestResult{}, switches.ErrNotFound
	}
	if number > d.profile.copperPorts {
		return switches.CableTestResult{}, fmt.Errorf("%w: HRUI cable diagnostics require a copper port", switches.ErrUnsupported)
	}
	lockDir, err := switches.ApplyLockDir()
	if err != nil {
		return switches.CableTestResult{}, err
	}
	lock, err := d.lockApply(lockDir)
	if err != nil {
		return switches.CableTestResult{}, err
	}
	defer lock.Close()
	if err := d.checkWriteIdentity(ctx); err != nil {
		return switches.CableTestResult{}, err
	}
	page, err := d.readPage(ctx, cablePage)
	if err != nil {
		return switches.CableTestResult{}, err
	}
	before, err := d.parseCablePage(page, port, false)
	if err != nil {
		return switches.CableTestResult{}, err
	}
	if before.result.Status == "unsupported" {
		return switches.CableTestResult{}, switches.ErrUnsupported
	}
	loop, err := d.LoopProtection(ctx)
	if err != nil {
		return switches.CableTestResult{}, err
	}
	if loop.Mode != "Off" && loop.Mode != "Loop Detection" && loop.Mode != "Spanning Tree" {
		return switches.CableTestResult{}, fmt.Errorf("%w: cannot qualify the cable action with blocking or unknown loop policy", switches.ErrConflict)
	}
	lags, err := d.LinkAggregation(ctx)
	if err != nil {
		return switches.CableTestResult{}, err
	}
	ports, err := d.PortStatus(ctx)
	if err != nil {
		return switches.CableTestResult{}, err
	}
	var status switches.PortStatus
	for _, candidate := range ports {
		if candidate.Port == port {
			status = candidate
			break
		}
	}
	if err := switches.CheckCableTestPort(status, "", lags, false); err != nil {
		return switches.CableTestResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return switches.CableTestResult{}, err
	}
	// This stock form performs the action through GET. Use the dedicated
	// one-attempt client so the HTTP transport cannot replay the request.
	query := url.Values{"page": {"cable_diag"}, before.control: {"on"}}
	action := Device{origin: d.origin, client: webmgmt.SingleAttempt(d.client)}
	defer action.client.CloseIdleConnections()
	page, err = action.readPage(ctx, "/info.cgi?"+query.Encode())
	d.snapshots.Invalidate("configuration")
	if err != nil {
		return switches.CableTestResult{}, fmt.Errorf("%w: cable action response: %v", switches.ErrApplyUncertain, err)
	}
	after, err := d.parseCablePage(page, port, true)
	if err != nil || after.control != before.control || after.result.Status == "untested" ||
		after.result.Status == "unsupported" || reflect.DeepEqual(before.result, after.result) {
		return switches.CableTestResult{}, fmt.Errorf("%w: no fresh HRUI cable result for port %s", switches.ErrApplyUncertain, port)
	}
	if err := d.checkWriteIdentity(ctx); err != nil {
		return switches.CableTestResult{}, fmt.Errorf("%w: cable readback identity: %v", switches.ErrApplyUncertain, err)
	}
	return after.result, nil
}

func (d *Device) parseCablePage(page *goquery.Document, target string, after bool) (cableObservation, error) {
	form := page.Find(`form[method=get][action="info.cgi"]`).FilterFunction(func(_ int, form *goquery.Selection) bool {
		return form.Find(`input[type=hidden][name=page][value=cable_diag]:not([disabled])`).Length() == 1
	})
	table := form.Find("table")
	if form.Length() != 1 || table.Length() != 1 {
		return cableObservation{}, fmt.Errorf("%w: stock HRUI cable diagnostic form is absent", switches.ErrUnsupported)
	}
	rows := table.Find("tr")
	header := rows.First().ChildrenFiltered("th")
	if header.Length() != 4 || cellText(header, 0) != "Check" || cellText(header, 1) != "Port" ||
		cellText(header, 2) != "Test Result" || cellText(header, 3) != "Cable Fault Distance" {
		return cableObservation{}, fmt.Errorf("%w: unrecognized HRUI cable diagnostic table", switches.ErrConflict)
	}
	var observation cableObservation
	ports, controls := map[string]bool{}, map[string]bool{}
	checked := ""
	for _, row := range rows.Slice(1, rows.Length()).EachIter() {
		cells := row.ChildrenFiltered("td")
		port, physical := d.portLabel(cellText(cells, 1))
		number, numberErr := strconv.Atoi(port)
		input := cells.Eq(0).Find(`input[type=checkbox]:not([disabled])`)
		if cells.Length() != 4 || !physical || numberErr != nil || ports[port] || input.Length() > 1 {
			return cableObservation{}, fmt.Errorf("%w: invalid HRUI cable diagnostic row", switches.ErrConflict)
		}
		ports[port] = true
		if input.Length() == 0 && number > d.profile.copperPorts {
			continue
		}
		control := input.AttrOr("name", "")
		index, err := strconv.Atoi(strings.TrimPrefix(control, "P"))
		if err != nil || index < 0 || index > d.profile.ports || control != "P"+strconv.Itoa(index) ||
			controls[control] || input.AttrOr("value", "on") != "on" {
			return cableObservation{}, fmt.Errorf("%w: invalid native cable test selector", switches.ErrConflict)
		}
		controls[control] = true
		if _, selected := input.Attr("checked"); selected {
			if checked != "" {
				return cableObservation{}, fmt.Errorf("%w: multiple HRUI cable diagnostic ports selected", switches.ErrConflict)
			}
			checked = port
		}
		if port == target {
			result, err := parseCableResult(port, cellText(cells, 2), cellText(cells, 3))
			if err != nil {
				return cableObservation{}, err
			}
			observation = cableObservation{control: control, result: result}
		}
	}
	for port := 1; port <= d.profile.copperPorts; port++ {
		if !ports[strconv.Itoa(port)] {
			return cableObservation{}, fmt.Errorf("%w: incomplete copper cable diagnostic inventory", switches.ErrConflict)
		}
	}
	if observation.control == "" || form.Find(`[name]`).Length() != len(controls)+1 ||
		after && checked != target || !after && checked != "" {
		return cableObservation{}, fmt.Errorf("%w: invalid HRUI cable diagnostic selection", switches.ErrConflict)
	}
	return observation, nil
}

func parseCableResult(port, nativeStatus, distances string) (switches.CableTestResult, error) {
	status := map[string]string{"-": "untested", "ERROR": "failed", "Failed": "failed", "Not support.": "unsupported",
		"Short": "short", "Open": "open", "Mismatch": "mismatch", "Normal": "normal"}[nativeStatus]
	if status == "" {
		return switches.CableTestResult{}, fmt.Errorf("%w: unrecognized HRUI cable diagnostic result", switches.ErrConflict)
	}
	result := switches.CableTestResult{Port: port, Status: status}
	if distances == "-" {
		return result, nil
	}
	parts := strings.Split(distances, ",")
	if len(parts) != 4 {
		return switches.CableTestResult{}, fmt.Errorf("%w: incomplete HRUI cable pair distances", switches.ErrConflict)
	}
	for i, part := range parts {
		pair := string(rune('A' + i))
		number, hasPrefix := strings.CutPrefix(strings.TrimSpace(part), "Pair"+pair+":")
		number, hasSuffix := strings.CutSuffix(number, "(M)")
		value, err := strconv.ParseUint(number, 10, 32)
		if !hasPrefix || !hasSuffix || err != nil {
			return switches.CableTestResult{}, fmt.Errorf("%w: malformed HRUI cable pair distance", switches.ErrConflict)
		}
		if status == "short" || status == "open" || status == "mismatch" {
			result.Pairs = append(result.Pairs, switches.CableTestPair{Pair: pair, Status: "unknown", FaultMeters: new(float64(value))})
		}
	}
	return result, nil
}
