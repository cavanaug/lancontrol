package tplink

import (
	"bytes"
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const (
	cablePage     = "/CableDiagRpm.htm"
	cableStartCGI = "/cable_diag_get.cgi"
)

func (d *device) CableTest(ctx context.Context, port string) (switches.CableTestResult, error) {
	if d.mac == "" || webmgmt.VerifiedOnly(ctx) {
		return switches.CableTestResult{}, switches.ErrUnsupported
	}
	index, valid := portIndex(port)
	if !valid {
		return switches.CableTestResult{}, switches.ErrNotFound
	}
	lock, err := lockDevice("apply", d.mac)
	if err != nil {
		return switches.CableTestResult{}, err
	}
	defer lock.Close()
	mac, err := d.readIdentity(ctx)
	if err != nil {
		return switches.CableTestResult{}, err
	}
	if mac != d.mac {
		return switches.CableTestResult{}, fmt.Errorf("%w: TP-Link device identity changed", switches.ErrConflict)
	}
	return d.runCableTest(ctx, port, index)
}

func (d *device) runCableTest(ctx context.Context, port string, index int) (switches.CableTestResult, error) {
	ctx = readsnapshot.Bypass(ctx)
	page, err := d.request(ctx, cablePage, nil)
	if err != nil {
		return switches.CableTestResult{}, err
	}
	before, err := parseCablePage(page, index)
	if err != nil {
		return switches.CableTestResult{}, err
	}
	loop, err := d.LoopDetectionConfig(ctx)
	if err != nil {
		return switches.CableTestResult{}, err
	}
	ports, err := d.ports(ctx)
	if err != nil {
		return switches.CableTestResult{}, err
	}
	// The stock loop-prevention page has no per-port state.
	if err := switches.CheckCableTestPort(ports.status(index), "", ports.linkAggregation(), loop.Enabled); err != nil {
		return switches.CableTestResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return switches.CableTestResult{}, err
	}
	uncertain := fmt.Errorf("%w: TP-Link did not verify the cable result for port %s", switches.ErrApplyUncertain, port)
	query := url.Values{"chk_" + port: {port}, "Apply": {"Apply"}}
	ack, err := d.applyForm(ctx, cableStartCGI, cablePage, query, portGroup)
	if err != nil {
		return switches.CableTestResult{}, uncertain
	}
	if len(ack) != 0 {
		document, err := goquery.NewDocumentFromReader(bytes.NewReader(ack))
		var delay int
		if err != nil || parsePageData(document, cablePage, "delayTime", &delay) != nil || delay < 0 || delay > 120 ||
			!strings.Contains(string(ack), cablePage) || switches.WaitCableResult(ctx, time.Duration(delay)*time.Second) != nil {
			return switches.CableTestResult{}, uncertain
		}
	}
	resultCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	sawUntested := before.Status == "untested"
	for {
		page, err := d.request(resultCtx, cablePage, nil)
		if err != nil {
			return switches.CableTestResult{}, uncertain
		}
		result, err := parseCablePage(page, index)
		if err != nil {
			return switches.CableTestResult{}, uncertain
		}
		if result.Status == "untested" {
			sawUntested = true
		} else if sawUntested || !sameCableObservation(result, before) {
			return result, nil
		}
		if switches.WaitCableResult(resultCtx, time.Second) != nil {
			return switches.CableTestResult{}, uncertain
		}
	}
}

func parseCablePage(page []byte, index int) (switches.CableTestResult, error) {
	document, err := goquery.NewDocumentFromReader(bytes.NewReader(page))
	var layout int
	var states, distances []*int
	if err != nil || parsePageData(document, cablePage, "maxPort", &layout) != nil || layout != portCount ||
		parsePageData(document, cablePage, "cablestate", &states) != nil || len(states) != layout ||
		parsePageData(document, cablePage, "cablelength", &distances) != nil || len(distances) != layout {
		return switches.CableTestResult{}, fmt.Errorf("invalid TL-SG108E cable diagnostic table")
	}
	if states[index] == nil || distances[index] == nil || *states[index] < -1 || *distances[index] < -1 {
		return switches.CableTestResult{}, fmt.Errorf("invalid TL-SG108E cable diagnostic row")
	}
	status := map[int]string{-1: "untested", 0: "no_cable", 1: "normal", 2: "open", 3: "short", 4: "open_short", 5: "cross_cable"}[*states[index]]
	if status == "" {
		status = "unknown"
	}
	result := switches.CableTestResult{Port: strconv.Itoa(index + 1), Status: status}
	distance := float64(*distances[index])
	if distance >= 0 {
		switch status {
		case "normal":
			result.LengthMeters = &distance
		case "open", "short", "open_short", "cross_cable":
			result.FaultMeters = &distance
		}
	}
	return result, nil
}

func sameCableObservation(a, b switches.CableTestResult) bool {
	equal := func(a, b *float64) bool { return a == nil && b == nil || a != nil && b != nil && *a == *b }
	return a.Status == b.Status && equal(a.LengthMeters, b.LengthMeters) && equal(a.FaultMeters, b.FaultMeters)
}
