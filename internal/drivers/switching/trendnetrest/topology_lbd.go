package trendnetrest

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/cavanaug/switchctl/internal/switches"
)

const loopDetectionPath = "/api/lbd"

func (d *device) LoopDetectionConfig(ctx context.Context) (switches.LoopDetectionConfig, error) {
	cfg, _, err := d.readLoopDetection(ctx)
	return cfg, err
}

func (d *device) LoopDetectionPorts(ctx context.Context) ([]switches.LoopDetectionPortStatus, error) {
	_, ports, err := d.readLoopDetection(ctx)
	if err == nil && ports == nil {
		return nil, fmt.Errorf("%w: TRENDnet did not return loop-detection port status", switches.ErrUnsupported)
	}
	return ports, err
}

func (d *device) readLoopDetection(ctx context.Context) (switches.LoopDetectionConfig, []switches.LoopDetectionPortStatus, error) {
	if !d.hasStockLayer2Reads() {
		return switches.LoopDetectionConfig{}, nil, switches.ErrUnsupported
	}
	var reply struct {
		Config struct {
			Enabled *bool `json:"enable"`
			Ports   []struct {
				ID     int    `json:"portNo"`
				Status string `json:"portStatus"`
			} `json:"status"`
		} `json:"lbdConfs"`
	}
	if err := d.get(ctx, loopDetectionPath, &reply); err != nil {
		return switches.LoopDetectionConfig{}, nil, err
	}
	if reply.Config.Enabled == nil {
		return switches.LoopDetectionConfig{}, nil, errors.New("TRENDnet loop detection is missing its enabled state")
	}
	cfg := switches.LoopDetectionConfig{Enabled: *reply.Config.Enabled}
	// If the response omits status while disabled, the enabled bit still
	// describes the configuration. The operational state remains unknown.
	if reply.Config.Ports == nil && !cfg.Enabled {
		return cfg, nil, nil
	}
	ports := make([]switches.LoopDetectionPortStatus, len(reply.Config.Ports))
	for i, row := range reply.Config.Ports {
		if strings.TrimSpace(row.Status) == "" {
			return switches.LoopDetectionConfig{}, nil, errors.New("TRENDnet loop detection has a missing port status")
		}
		ports[i] = switches.LoopDetectionPortStatus{Port: strconv.Itoa(row.ID), Status: row.Status}
	}
	rows, err := orderedPolicyRows(d.profile, ports, func(row switches.LoopDetectionPortStatus) string { return row.Port })
	if err != nil {
		return switches.LoopDetectionConfig{}, nil, err
	}
	return cfg, rows, nil
}

func (d *device) MutateLoopDetection(ctx context.Context, intent switches.LoopDetectionIntent, apply bool) (switches.Result, error) {
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	closeLock, err := d.beginTopology(ctx, apply)
	if err != nil {
		return switches.Result{}, err
	}
	defer closeLock()

	before, err := d.LoopDetectionConfig(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if intent.Expected != nil && *intent.Expected != before {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet loop-detection configuration changed; abort and restage", switches.ErrConflict)
	}
	after := switches.LoopDetectionConfig{Enabled: *intent.Enabled}
	result := switches.Result{Changed: before != after, Before: before, After: after}
	if !result.Changed {
		return result, nil
	}
	payload := struct {
		Enabled bool `json:"enable"`
	}{Enabled: after.Enabled}
	if err := applyQuiescentTopology(ctx, d, apply, loopDetectionPath, payload, nil, d.LoopDetectionConfig, before, after); err != nil {
		return switches.Result{}, err
	}
	return result, nil
}
