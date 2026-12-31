package grandstream

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
)

var (
	cablePollInterval = time.Second
	cablePollTimeout  = 25 * time.Second
)

var cableStateNames = map[int]string{
	0: "open",
	1: "short",
	2: "normal",
	3: "unknown",
}

func (d *device) CableTest(ctx context.Context, port string) (switches.CableTestResult, error) {
	ctx = readsnapshot.Bypass(ctx)
	if d.mac == "" {
		return switches.CableTestResult{}, switches.ErrUnsupported
	}
	pid, ok := d.profile.parsePortID(port)
	if !ok {
		return switches.CableTestResult{}, switches.ErrNotFound
	}
	if pid > d.profile.copperPorts {
		return switches.CableTestResult{}, fmt.Errorf("%w: Grandstream cable test is supported only on copper ports 1-%d", switches.ErrUnsupported, d.profile.copperPorts)
	}
	lock, err := lockDevice("apply", d.mac)
	if err != nil {
		return switches.CableTestResult{}, err
	}
	defer lock.Close()
	if err := d.checkWriteIdentity(ctx); err != nil {
		return switches.CableTestResult{}, err
	}
	statuses, err := d.PortStatus(ctx)
	if err != nil {
		return switches.CableTestResult{}, err
	}
	lags, err := d.LinkAggregation(ctx)
	if err != nil {
		return switches.CableTestResult{}, err
	}
	if err := switches.CheckCableTestPort(statuses[pid-1], "", lags, false); err != nil {
		return switches.CableTestResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return switches.CableTestResult{}, err
	}

	uncertain := fmt.Errorf("%w: Grandstream did not verify the cable diagnostic result for port %s", switches.ErrApplyUncertain, port)
	if err := d.postJSON(ctx, "cable_diag_test", map[string]int{"id": pid}, nil, true); err != nil {
		return switches.CableTestResult{}, uncertain
	}

	pollCtx, cancel := context.WithTimeout(ctx, cablePollTimeout)
	defer cancel()
	for {
		if err := switches.WaitCableResult(pollCtx, cablePollInterval); err != nil {
			return switches.CableTestResult{}, uncertain
		}
		var res struct {
			ErrorCode int  `json:"errorCode"`
			Port      int  `json:"port"`
			State     *int `json:"state"`
			Length    *int `json:"length"`
		}
		err := d.getJSON(pollCtx, "get_cable_diag_result", nil, &res)
		if err != nil {
			var ae apiError
			if errors.As(err, &ae) && ae.errorCode == 1 {
				// Firmware returns code=400/errorCode=1 while measurement is still running.
				continue
			}
			return switches.CableTestResult{}, uncertain
		}
		if res.ErrorCode == 1 {
			continue
		}
		if res.ErrorCode != 0 || res.State == nil {
			return switches.CableTestResult{}, uncertain
		}
		if res.Port != 0 && res.Port != pid {
			return switches.CableTestResult{}, uncertain
		}
		stateName, ok := cableStateNames[*res.State]
		if !ok {
			return switches.CableTestResult{}, uncertain
		}
		out := switches.CableTestResult{
			Port:   strconv.Itoa(pid),
			Status: stateName,
		}
		if res.Length != nil && *res.Length >= 0 {
			meters := float64(*res.Length)
			if stateName == "open" || stateName == "short" {
				out.FaultMeters = &meters
			} else if stateName == "normal" {
				out.LengthMeters = &meters
			}
		}
		return out, nil
	}
}
