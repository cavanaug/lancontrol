package netgearhtml

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const (
	cablePath   = "/cableTest.html"
	cableForm   = `form[action="` + cablePath + `/a1"]`
	copperPorts = 24
)

type nativeCableResult struct {
	port, status, length, fault string
}

func (d *device) CableTest(ctx context.Context, port string) (switches.CableTestResult, error) {
	index := interfaceNumber(port)
	if index == 0 || index > physicalPorts {
		return switches.CableTestResult{}, switches.ErrNotFound
	}
	if index > copperPorts {
		return switches.CableTestResult{}, switches.ErrUnsupported
	}
	unlock, err := d.beginQualifiedConfiguration(ctx, true)
	if err != nil {
		return switches.CableTestResult{}, err
	}
	defer unlock()

	lags, err := d.liveLAGGroups(ctx)
	if err != nil {
		return switches.CableTestResult{}, err
	}
	form, _, err := d.readKeepAlive(ctx)
	if err != nil {
		return switches.CableTestResult{}, err
	}
	loops, err := readKeepAlivePorts(form)
	if err != nil {
		return switches.CableTestResult{}, err
	}
	ports, err := d.loadPortStatusRows(ctx)
	if err != nil {
		return switches.CableTestResult{}, err
	}
	protection := loops[index-1]
	if err := switches.CheckCableTestPort(ports[index-1].PortStatus, "", lags,
		ports[index-1].kind != "Normal" || protection.detected != "No" || protection.state != "Enable"); err != nil {
		return switches.CableTestResult{}, err
	}
	page, err := d.page(ctx, "Prepare cable test", cablePath, loginPath, nil)
	if err != nil {
		return switches.CableTestResult{}, err
	}
	before, err := decodeCablePage(page)
	if err != nil {
		return switches.CableTestResult{}, err
	}
	// Apply carries a global clear control. Do not overwrite or clear an
	// earlier result while the scope of that control remains unverified.
	for _, row := range before[:copperPorts] {
		if row.status != "Untested" || row.length != "" || row.fault != "" {
			return switches.CableTestResult{}, fmt.Errorf("%w: NETGEAR cable test history is already populated", switches.ErrConflict)
		}
	}
	values, err := cableApply(page.Find(cableForm), before[index-1])
	if err != nil {
		return switches.CableTestResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return switches.CableTestResult{}, err
	}
	reply, err := d.postChange(ctx, "Start cable test", cablePath+"/a1", cablePath, values)
	if err != nil || !xuiAck(reply, cablePath) {
		return switches.CableTestResult{}, fmt.Errorf("%w: NETGEAR cable test Apply was not acknowledged", switches.ErrApplyUncertain)
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	for {
		page, err := d.page(ctx, "Read cable results", cablePath, loginPath, nil)
		if err != nil {
			break
		}
		actual, err := decodeCablePage(page)
		if err != nil {
			break
		}
		selected := actual[index-1]
		actual[index-1] = before[index-1]
		if actual != before {
			break
		}
		if selected.status != "Untested" {
			if result, err := selected.result(); err == nil && d.checkQualifiedConfigurationIdentity(ctx) == nil {
				return result, nil
			}
			break
		}
		if err := switches.WaitCableResult(ctx, 200*time.Millisecond); err != nil {
			break
		}
	}
	return switches.CableTestResult{}, fmt.Errorf("%w: NETGEAR cable result for %s could not be correlated", switches.ErrApplyUncertain, port)
}

func decodeCablePage(page *goquery.Document) ([physicalPorts]nativeCableResult, error) {
	var result [physicalPorts]nativeCableResult
	if !xuiAck(page, cablePath) {
		return result, errors.New("invalid NETGEAR cable diagnostics form")
	}
	rows, err := labeledTableRows(page, "1_1_1", "Port")
	if err != nil || len(rows) != physicalPorts {
		return result, errors.New("incomplete NETGEAR cable diagnostics table")
	}
	for _, row := range rows {
		fields, err := tableFields(row, "1_1_", "1", "2", "3", "4")
		if err != nil {
			return result, err
		}
		index := interfaceNumber(fields[0])
		if index < 1 || index > physicalPorts || result[index-1].port != "" {
			return result, errors.New("invalid NETGEAR cable diagnostics row")
		}
		result[index-1] = nativeCableResult{port: fields[0], status: fields[1], length: fields[2], fault: fields[3]}
	}
	return result, nil
}

func cableApply(form *goquery.Selection, before nativeCableResult) (url.Values, error) {
	token, err := csrfToken(form)
	if err != nil {
		return nil, err
	}
	values, err := buildXUIValues(form, cablePath, token)
	if err != nil {
		return nil, err
	}
	var prefix string
	for _, row := range form.Find(`tr[id="1_1"]`).EachIter() {
		label, ok := tableField(row, "1_1_1")
		if !ok || label != before.port {
			continue
		}
		input := row.ChildrenFiltered(`[id="1_1_1"]`).Find("input[type=hidden]")
		name, _ := input.Attr("name")
		key, ok := strings.CutSuffix(name, "v_1_1_1")
		checkbox := row.Find(`input[type=checkbox][name="` + key + `necb_1_1"][xnc]`)
		if prefix != "" || !ok || !xuiRowPrefix.MatchString(key) || checkbox.Length() != 1 || checkbox.Is("[disabled]") {
			return nil, errors.New("invalid NETGEAR cable test selection")
		}
		if err := xuiRowValues(values, row, key, "1_1", "1", "2", "3", "4", "5"); err != nil {
			return nil, err
		}
		values.Del(key + "gecb_1_1")
		prefix = key
	}
	if _, ok := xuiInput(form, "v_1_5_1"); !ok || prefix == "" {
		return nil, errors.New("missing NETGEAR cable test controls")
	}
	for key, want := range map[string]string{
		"v_1_3_2": "1", "v_1_4_2": "1", "v_1_3_3": "^Physical$", "v_2_1_2": "Apply",
	} {
		if got, ok := xuiInput(form, key); !ok || got != want {
			return nil, errors.New("invalid NETGEAR cable test view")
		}
		values.Set(key, want)
	}
	values.Set("v_1_5_1", "TRUE")
	values.Set("v_1_3_2_extn", "1")
	values.Set("v_1_4_2_extn", "1")
	values.Set("inputBox_interface_1_3_1", "")
	values.Set("inputBox_interface_1_4_1", "")
	values.Set(prefix+"necb_1_1", "on")
	values.Set(prefix+"v_1_1_5", "FALSE")
	return values, nil
}

func (r nativeCableResult) result() (switches.CableTestResult, error) {
	status := map[string]string{
		"Normal": "normal", "Open": "open", "Short": "short", "No cable": "no_cable",
		"Cable Test Failed": "test_failed", "Invalid cable type": "invalid_cable_type",
	}[r.status]
	if status == "" {
		return switches.CableTestResult{}, errors.New("unrecognized NETGEAR cable test status")
	}
	result := switches.CableTestResult{Port: r.port, Status: status}
	length, lengthRange, lengthOK := cableMeasurement(r.length)
	fault, faultRange, faultOK := cableMeasurement(r.fault)
	if !lengthOK || !faultOK ||
		((length != nil || lengthRange != nil) && status != "normal") ||
		((fault != nil || faultRange != nil) && status != "open" && status != "short") {
		return switches.CableTestResult{}, errors.New("invalid NETGEAR cable measurement")
	}
	result.LengthMeters, result.LengthRangeMeters = length, lengthRange
	result.FaultMeters, result.FaultRangeMeters = fault, faultRange
	return result, nil
}

func cableMeasurement(value string) (*float64, *switches.CableRange, bool) {
	if value == "" || value == "Unknown" {
		return nil, nil, true
	}
	value = strings.TrimSpace(strings.TrimSuffix(value, "m"))
	left, right, ranged := strings.Cut(value, "-")
	minimum, err := strconv.ParseFloat(strings.TrimSpace(left), 64)
	if err != nil || math.IsInf(minimum, 0) || math.IsNaN(minimum) || minimum < 0 {
		return nil, nil, false
	}
	if !ranged {
		return &minimum, nil, true
	}
	maximum, err := strconv.ParseFloat(strings.TrimSpace(right), 64)
	if err != nil || math.IsInf(maximum, 0) || math.IsNaN(maximum) || maximum < minimum {
		return nil, nil, false
	}
	return nil, &switches.CableRange{Min: minimum, Max: maximum}, true
}
