package tplinkeasymanaged

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const (
	cableView     = "security_Cablediag.html"
	cableStartCGI = "/cablediag.cgi"
)

func (d *device) CableTest(ctx context.Context, port string) (switches.CableTestResult, error) {
	if d.mac == "" {
		return switches.CableTestResult{}, switches.ErrUnsupported
	}
	index, err := portIndex(port, d.profile.ports)
	if err != nil {
		return switches.CableTestResult{}, err
	}
	lock, err := d.lockApply()
	if err != nil {
		return switches.CableTestResult{}, err
	}
	defer lock.Close()
	profile, mac, err := readIdentity(ctx, d.read)
	if err != nil {
		return switches.CableTestResult{}, err
	}
	if profile != d.profile || mac != d.mac {
		return switches.CableTestResult{}, fmt.Errorf("%w: TP-Link Easy Managed identity changed", switches.ErrConflict)
	}
	page, err := d.read(ctx, cableView)
	var layout []int
	if err != nil {
		return switches.CableTestResult{}, err
	}
	if parseData(page, "portNumber", &layout) != nil || len(layout) != 1 || layout[0] != d.profile.ports {
		return switches.CableTestResult{}, fmt.Errorf("%w: unexpected TP-Link Easy Managed cable test layout", switches.ErrUnsupported)
	}
	ports, err := d.profile.readPorts(ctx, d.read)
	if err != nil {
		return switches.CableTestResult{}, err
	}
	selected := ports[index]
	if err := switches.CheckCableTestPort(selected.status(index, d.profile.omadaV2), "", nil, selected.lag != 0 || selected.loopState != 0); err != nil {
		return switches.CableTestResult{}, err
	}
	return d.runCableTest(ctx, port, index)
}

func (d *device) runCableTest(ctx context.Context, port string, index int) (switches.CableTestResult, error) {
	initial, err := d.exchange(ctx, "/cableCur.xml", "/"+cableView, nil, nil)
	if err != nil {
		return switches.CableTestResult{}, err
	}
	_, alreadyRunning, err := parseCablePoll(initial, port)
	if err != nil || alreadyRunning {
		return switches.CableTestResult{}, fmt.Errorf("%w: TP-Link Easy Managed cable tester is not confirmed idle", switches.ErrConflict)
	}
	if err := ctx.Err(); err != nil {
		return switches.CableTestResult{}, err
	}
	uncertain := fmt.Errorf("%w: TP-Link Easy Managed did not verify the cable result for port %s", switches.ErrApplyUncertain, port)
	query := url.Values{"port_sel": {strconv.Itoa(index)}}
	if _, err := d.exchange(ctx, cableStartCGI, "/"+cableView, query, nil); err != nil {
		return switches.CableTestResult{}, uncertain
	}
	resultCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	// This firmware has one result buffer and the poll does not identify a
	// port. Require a running-to-complete transition under the device lock
	// before using it; the first read may still hold an earlier result.
	sawRunning := false
	for {
		raw, err := d.exchange(resultCtx, "/cableCur.xml", "/"+cableView, nil, nil)
		if err != nil {
			return switches.CableTestResult{}, uncertain
		}
		result, pending, err := parseCablePoll(raw, port)
		if err != nil {
			return switches.CableTestResult{}, uncertain
		}
		if !pending {
			if !sawRunning {
				return switches.CableTestResult{}, uncertain
			}
			return result, nil
		}
		sawRunning = true
		if switches.WaitCableResult(resultCtx, time.Second) != nil {
			return switches.CableTestResult{}, uncertain
		}
	}
}

func parseCablePoll(data []byte, port string) (switches.CableTestResult, bool, error) {
	fields := strings.Split(strings.TrimSpace(string(data)), "&")
	invalid := fmt.Errorf("invalid TP-Link Easy Managed cable result")
	if len(fields) != 5 {
		return switches.CableTestResult{}, false, invalid
	}
	codeField, _, _ := strings.Cut(fields[0], ",")
	code, err := strconv.Atoi(codeField)
	if err != nil || code < 0 || code > 99 || code == 98 || code == 99 {
		return switches.CableTestResult{}, false, invalid
	}
	if code != 0 {
		return switches.CableTestResult{}, true, nil
	}
	distances := strings.Split(strings.TrimSuffix(fields[1], ","), ",")
	states := strings.Split(strings.TrimSuffix(fields[2], ","), ",")
	if len(states) < 4 || len(states) > 5 || len(distances) != len(states) {
		return switches.CableTestResult{}, false, invalid
	}
	result := switches.CableTestResult{Port: port, Pairs: make([]switches.CableTestPair, 4)}
	for i := range result.Pairs {
		state, stateErr := strconv.Atoi(states[i])
		distance, distanceErr := strconv.Atoi(distances[i])
		status := map[int]string{0: "open", 1: "short", 2: "normal", 65535: "unavailable"}[state]
		if stateErr != nil || distanceErr != nil || status == "" || distance < 0 || distance > 65535 {
			return switches.CableTestResult{}, false, invalid
		}
		pair := switches.CableTestPair{Pair: string(rune('A' + i)), Status: status}
		meters := float64(distance) / 10
		if distance != 65535 {
			switch status {
			case "normal":
				pair.LengthMeters = &meters
			case "open", "short":
				pair.FaultMeters = &meters
			}
		}
		result.Pairs[i] = pair
	}
	return result, false, nil
}
