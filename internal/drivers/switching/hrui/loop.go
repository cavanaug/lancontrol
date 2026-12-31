package hrui

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strconv"

	"github.com/PuerkitoBio/goquery"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const loopPath = "/loop.cgi"

func (d *Device) MutateLoopDetection(ctx context.Context, intent switches.LoopDetectionIntent, apply bool) (switches.Result, error) {
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	mode := "Off"
	if intent.Mode != nil {
		switch *intent.Mode {
		case switches.LoopDetectionDisabled:
		case switches.LoopDetectionDetect:
			mode = "Loop Detection"
		case switches.LoopDetectionPrevent:
			mode = "Loop Prevention"
		default:
			return switches.Result{}, switches.ErrInvalidRequest
		}
	} else if *intent.Enabled {
		return switches.Result{}, fmt.Errorf("%w: choose an explicit loop mode: detection or prevention", switches.ErrInvalidRequest)
	}
	return d.mutateLoopMode(ctx, mode, intent.Expected, apply)
}

func (d *Device) mutateLoopMode(ctx context.Context, mode string, expected *switches.LoopDetectionConfig, apply bool) (switches.Result, error) {
	ctx = readsnapshot.Bypass(ctx)
	if d.profile == nil || d.profile.firmwareFeatures&switches.FirmwareLoopConfig == 0 || d.mac == "" || webmgmt.VerifiedOnly(ctx) {
		return switches.Result{}, switches.ErrUnsupported
	}
	if apply {
		lockDir, err := switches.ApplyLockDir()
		if err != nil {
			return switches.Result{}, err
		}
		lock, err := d.lockApply(lockDir)
		if err != nil {
			return switches.Result{}, err
		}
		defer lock.Close()
	}
	if err := d.checkWriteIdentity(ctx); err != nil {
		return switches.Result{}, err
	}
	page, err := d.readPage(ctx, loopPath)
	if err != nil {
		return switches.Result{}, err
	}
	before, err := d.parseLoopProtection(page)
	if err != nil {
		return switches.Result{}, err
	}
	beforeConfig, err := loopDetectionConfig(before)
	if err != nil {
		return switches.Result{}, err
	}
	if expected != nil && beforeConfig != *expected {
		return switches.Result{}, fmt.Errorf("%w: loop settings changed; restage the edit", switches.ErrConflict)
	}
	if before.Mode == "Spanning Tree" {
		if mode == "Off" {
			return switches.Result{Before: beforeConfig, After: beforeConfig}, nil
		}
		return switches.Result{}, fmt.Errorf("%w: enabling HRUI loop probes would disable spanning tree", switches.ErrConflict)
	}
	after := before
	after.Mode = mode
	afterConfig, err := loopDetectionConfig(after)
	if err != nil {
		return switches.Result{}, err
	}
	result := switches.Result{Before: beforeConfig, After: afterConfig, Changed: before.Mode != mode}
	if !result.Changed {
		return result, nil
	}
	form, err := d.loopForm(page, before, mode)
	if err != nil {
		return switches.Result{}, err
	}
	ports := make([]string, d.profile.ports)
	for i := range ports {
		ports[i] = strconv.Itoa(i + 1)
	}
	canBlock := mode == "Loop Prevention" || before.Mode == "Loop Prevention"
	config, err := d.topologyWritePorts(ctx, ports, canBlock)
	if err != nil || !apply {
		return result, err
	}
	page, err = d.readPage(ctx, loopPath)
	if err != nil {
		return switches.Result{}, err
	}
	current, err := d.parseLoopProtection(page)
	if err != nil {
		return switches.Result{}, err
	}
	if !sameLoopSettings(before, current) {
		return switches.Result{}, fmt.Errorf("%w: loop settings changed during validation", switches.ErrConflict)
	}
	currentForm, err := d.loopForm(page, current, mode)
	if err != nil {
		return switches.Result{}, err
	}
	if currentForm.Encode() != form.Encode() {
		return switches.Result{}, fmt.Errorf("%w: loop form changed during validation", switches.ErrConflict)
	}
	if err := ctx.Err(); err != nil {
		return switches.Result{}, err
	}
	_, _ = d.request(ctx, loopPath, form.Encode())
	if err := d.checkWriteIdentity(ctx); err != nil {
		return switches.Result{}, fmt.Errorf("%w: loop readback identity: %v", switches.ErrApplyUncertain, err)
	}
	actual, err := d.LoopProtection(ctx)
	if err != nil || !sameLoopSettings(after, actual) {
		return switches.Result{}, fmt.Errorf("%w: loop mode or timer readback differs from the request: %v", switches.ErrApplyUncertain, err)
	}
	verifiedPorts, err := d.topologyWritePorts(ctx, ports, canBlock)
	if err != nil || !slices.Equal(config, verifiedPorts) {
		return switches.Result{}, fmt.Errorf("%w: affected port configuration changed or could not be verified: %v", switches.ErrApplyUncertain, err)
	}
	return result, nil
}

func sameLoopSettings(a, b switches.LoopStatus) bool {
	return a.Mode == b.Mode && a.Interval == b.Interval && a.Recovery == b.Recovery
}

func (d *Device) loopForm(page *goquery.Document, before switches.LoopStatus, mode string) (url.Values, error) {
	// Mode 2 is absent from the stock Horaco 218AS V1.9.1 global form.
	if mode == "Loop Prevention" && d.profile.loopDetectionOnly {
		return nil, fmt.Errorf("%w: this HRUI profile exposes loop detection but not prevention", switches.ErrUnsupported)
	}
	form := page.Find(`form[name=loop][method=post][action="/loop.cgi"]`)
	selects := form.Find(`select[name=func_type]:not([disabled]):not([multiple])`)
	selected := selects.Find(`option[selected]`)
	codes := map[string]string{"Off": "0", "Loop Detection": "1", "Loop Prevention": "2", "Spanning Tree": "3"}
	if form.Length() != 1 || selects.Length() != 1 || selected.Length() != 1 || selected.AttrOr("value", "") != codes[before.Mode] ||
		form.Find(`input[type=hidden][name=cmd][value=loop]:not([disabled])`).Length() != 1 ||
		!hasOption(form, "func_type", codes[mode], mode) {
		return nil, fmt.Errorf("%w: unqualified HRUI loop configuration form", switches.ErrConflict)
	}
	for _, timer := range []string{"interval_time", "recover_time"} {
		if form.Find(`input[type=text][name="`+timer+`"]:not([disabled])`).Length() != 1 {
			return nil, fmt.Errorf("%w: loop form does not expose the running timer values", switches.ErrUnsupported)
		}
	}
	interval, intervalErr := strconv.Atoi(before.Interval)
	recovery, recoveryErr := strconv.Atoi(before.Recovery)
	if form.Find(`[name]`).Length() != 4 || intervalErr != nil || interval < 1 || interval > 32767 ||
		recoveryErr != nil || recovery != 0 && (recovery < 4 || recovery > 255) {
		return nil, fmt.Errorf("%w: unqualified HRUI loop timer settings", switches.ErrConflict)
	}
	return url.Values{"cmd": {"loop"}, "func_type": {codes[mode]}, "interval_time": {before.Interval}, "recover_time": {before.Recovery}}, nil
}
