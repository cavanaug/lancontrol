package trendnetrest

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const (
	stpConfigPath = "/api/stp"
	rstpPortsPath = "/api/stp/rstp"
)

func (d *device) BPDUPassthrough(ctx context.Context) ([]switches.BPDUPassthroughPort, error) {
	if !d.writeUI || !d.profile.is7124Stock() {
		return nil, switches.ErrUnsupported
	}
	view, err := d.readPortTable(ctx)
	if err != nil {
		return nil, err
	}
	return slices.Clone(view.bpdu), view.bpduErr
}

func (p portLayout) decodeBPDUPassthrough(native []nativePort) ([]switches.BPDUPassthroughPort, error) {
	rows := make([]switches.BPDUPassthroughPort, p.physicalPorts)
	for _, row := range native {
		number := p.portNumber(row.ID)
		if number > p.physicalPorts {
			continue
		}
		if number == 0 || rows[number-1].Port != "" || row.BPDU == nil {
			return nil, errors.New("TRENDnet returned an invalid, duplicate, or incomplete BPDU passthrough port")
		}
		rows[number-1] = switches.BPDUPassthroughPort{Port: row.ID, Enabled: *row.BPDU}
	}
	for i, row := range rows {
		if row.Port == "" {
			return nil, errors.New("TRENDnet BPDU passthrough table is missing physical port " + strconv.Itoa(i+1))
		}
	}
	return rows, nil
}

type nativeRSTPSettings struct {
	Priority *int    `json:"priority"`
	Delay    *int    `json:"forwardDelay"`
	Age      *int    `json:"maximumAge"`
	Hold     *int    `json:"txHoldCount"`
	Hello    *int    `json:"helloTime"`
	Name     *string `json:"configurationName,omitempty"`
	Revision *int    `json:"configurationRev,omitempty"`
}

type nativeRSTPConfig struct {
	Enabled  *bool              `json:"enable"`
	Protocol string             `json:"protocol"`
	Settings nativeRSTPSettings `json:"globalStpSettings"`
}

func (d *device) RSTPConfig(ctx context.Context) (switches.RSTPConfig, error) {
	if !d.hasStockLayer2Reads() {
		return switches.RSTPConfig{}, switches.ErrUnsupported
	}
	var reply struct {
		Config nativeRSTPConfig `json:"stpConfs"`
	}
	if err := d.get(ctx, stpConfigPath, &reply); err != nil {
		return switches.RSTPConfig{}, err
	}
	return decodeRSTPConfig(reply.Config)
}

func decodeRSTPConfig(config nativeRSTPConfig) (switches.RSTPConfig, error) {
	settings := config.Settings
	if config.Enabled == nil || settings.Priority == nil || settings.Delay == nil || settings.Age == nil ||
		settings.Hold == nil || settings.Hello == nil {
		return switches.RSTPConfig{}, errors.New("TRENDnet spanning-tree configuration is incomplete")
	}
	out := switches.RSTPConfig{
		Enabled: *config.Enabled, Protocol: config.Protocol, Priority: *settings.Priority,
		ForwardDelaySeconds: *settings.Delay, MaxAgeSeconds: *settings.Age, TransmitHoldCount: *settings.Hold, HelloTimeSeconds: *settings.Hello,
	}
	if !validRSTPConfig(out) {
		return switches.RSTPConfig{}, errors.New("TRENDnet spanning-tree configuration has invalid values")
	}
	return out, nil
}

func validRSTPConfig(c switches.RSTPConfig) bool {
	return (c.Protocol == "rstp" || c.Protocol == "mstp") && c.Priority >= 0 && c.Priority <= 61440 && c.Priority%4096 == 0 &&
		c.ForwardDelaySeconds >= 4 && c.ForwardDelaySeconds <= 30 && c.MaxAgeSeconds >= 6 && c.MaxAgeSeconds <= 40 &&
		c.TransmitHoldCount >= 1 && c.TransmitHoldCount <= 10 && c.HelloTimeSeconds >= 1 && c.HelloTimeSeconds <= 2
}

func (d *device) RSTPPorts(ctx context.Context) ([]switches.RSTPPortConfig, error) {
	// The matched TEG-3102WS exposes configured RSTP ports even in MSTP mode.
	if d.profile.model == "TEG-3102WS" && d.stockTopology() {
		return d.readConfiguredRSTPPorts(ctx, false)
	}
	state, err := d.readRSTPState(ctx, false)
	if err != nil {
		return nil, err
	}
	if state.config.Protocol != "rstp" {
		return nil, fmt.Errorf("%w: TRENDnet is configured for MSTP", switches.ErrUnsupported)
	}
	return state.ports, nil
}

type rstpState struct {
	config switches.RSTPConfig
	ports  []switches.RSTPPortConfig
}

func (d *device) readRSTPState(ctx context.Context, requireAdmin bool) (rstpState, error) {
	config, err := d.RSTPConfig(ctx)
	if err != nil || config.Protocol != "rstp" {
		return rstpState{config: config}, err
	}
	ports, err := d.readConfiguredRSTPPorts(ctx, requireAdmin)
	if err != nil {
		return rstpState{}, err
	}
	return rstpState{config: config, ports: ports}, nil
}

func (d *device) readConfiguredRSTPPorts(ctx context.Context, requireAdmin bool) ([]switches.RSTPPortConfig, error) {
	native, err := d.readRSTPPortConfig(ctx, requireAdmin)
	if err != nil {
		return nil, err
	}
	ports := make([]switches.RSTPPortConfig, len(native))
	for i, row := range native {
		ports[i] = switches.RSTPPortConfig{
			Port: row.ID, Enabled: row.Enabled, Priority: *row.Priority, PathCost: *row.PathCost,
			Edge: row.Edge == "Yes", PointToPoint: rstpPointModes[row.Point],
		}
	}
	return ports, nil
}

type nativeRSTPPortConfig struct {
	ID       string `json:"portID"`
	Priority *int   `json:"priority"`
	PathCost *int   `json:"pathCost"`
	Edge     string `json:"edgePortConf"`
	Point    string `json:"p2PMacConf"`
	Enabled  *bool  `json:"enable"`
}

func (d *device) readRSTPPortConfig(ctx context.Context, requireAdmin bool) ([]nativeRSTPPortConfig, error) {
	var reply struct {
		Ports []nativeRSTPPortConfig `json:"rstpPortConfs"`
	}
	if err := d.get(ctx, rstpPortsPath, &reply); err != nil {
		return nil, err
	}
	total := d.profile.physicalPorts + d.profile.trunkPorts
	if len(reply.Ports) != total {
		return nil, errors.New("TRENDnet RSTP port table is incomplete")
	}
	ports, seen := make([]nativeRSTPPortConfig, total), d.profile.portSet()
	for _, row := range reply.Ports {
		number := d.profile.portNumber(row.ID)
		if number == 0 || seen[number] || row.Priority == nil || row.PathCost == nil ||
			(row.Edge != "Yes" && row.Edge != "No") || !validRSTPPortValues(*row.Priority, *row.PathCost) {
			return nil, fmt.Errorf("TRENDnet RSTP port %q has invalid or duplicate configuration", row.ID)
		}
		if requireAdmin && row.Enabled == nil {
			return nil, fmt.Errorf("TRENDnet RSTP port %q did not report its admin setting", row.ID)
		}
		if _, ok := rstpPointModes[row.Point]; !ok {
			return nil, fmt.Errorf("TRENDnet RSTP port %s has an invalid point-to-point mode", row.ID)
		}
		seen[number] = true
		ports[number-1] = row
	}
	return ports, nil
}

type rstpGlobalWriteState struct {
	config    switches.RSTPConfig
	ports     []nativeRSTPPortConfig
	region    *switches.MSTPRegion
	instances []switches.MSTPInstance
	mstpPorts []nativeMSTPort
}

func (d *device) readRSTPGlobalWriteState(ctx context.Context, preserveMSTP, transition bool) (rstpGlobalWriteState, error) {
	tree, err := d.readMSTPState(ctx, preserveMSTP && transition)
	if err != nil {
		return rstpGlobalWriteState{}, err
	}
	settings := tree.native.Global
	config, err := decodeRSTPConfig(nativeRSTPConfig{
		Enabled: tree.native.Enabled, Protocol: tree.native.Protocol,
		Settings: nativeRSTPSettings{
			Priority: settings.Priority, Delay: settings.ForwardDelay, Age: settings.MaximumAge,
			Hold: settings.TXHoldCount, Hello: settings.HelloTime,
		},
	})
	if err != nil {
		return rstpGlobalWriteState{}, err
	}
	if transition && tree.config.Region != nil && (!tree.defaultRegion || len(tree.config.Instances) != 0) {
		return rstpGlobalWriteState{}, fmt.Errorf("%w: switching protocols requires the default MSTP region and no configured instances", switches.ErrConflict)
	}
	ports, err := d.readRSTPPortConfig(ctx, false)
	if err != nil {
		return rstpGlobalWriteState{}, err
	}
	out := rstpGlobalWriteState{config: config, ports: ports}
	if preserveMSTP {
		out.region, out.instances, out.mstpPorts = tree.config.Region, tree.config.Instances, tree.ports
	}
	return out, nil
}

func (d *device) supportsRSTPTransition() bool {
	return d.stockTopology() && d.profile.model == "TEG-3102WS"
}

func (d *device) applyRSTPGlobal(ctx context.Context, apply bool, payload nativeRSTPConfig, from, to switches.RSTPConfig, expectedLive *[]string) error {
	preserveMSTP, transition := to.Protocol == "mstp", from.Protocol != to.Protocol
	before, err := d.readRSTPGlobalWriteState(ctx, preserveMSTP, transition)
	if err != nil {
		return err
	}
	if before.config != from {
		return fmt.Errorf("%w: TRENDnet spanning-tree configuration changed while reading the port baseline", switches.ErrConflict)
	}
	after := before
	after.config = to
	if preserveMSTP {
		payload.Settings.Name, payload.Settings.Revision = &before.region.Name, &before.region.Revision
	}
	read := func(ctx context.Context) (rstpGlobalWriteState, error) {
		actual, err := d.readRSTPGlobalWriteState(ctx, preserveMSTP, transition)
		if err == nil {
			for i, row := range before.ports {
				// Stock hardware can omit the per-port admin bit in either mode.
				// A newly visible value is not a change we can compare.
				if row.Enabled == nil {
					actual.ports[i].Enabled = nil
				}
			}
		}
		return actual, err
	}
	return applyTopology(ctx, d, apply, stpConfigPath, payload, nil, expectedLive, read, before, after)
}

var rstpPointModes = map[string]switches.RSTPPointToPoint{
	"Auto": switches.RSTPPointToPointAuto, "Yes": switches.RSTPPointToPointYes, "No": switches.RSTPPointToPointNo,
}

func validRSTPPortValues(priority, pathCost int) bool {
	return priority >= 0 && priority <= 240 && priority%16 == 0 && pathCost >= 0 && pathCost <= 200_000_000
}

func (d *device) MutateRSTP(ctx context.Context, intent switches.RSTPIntent, apply bool) (switches.Result, error) {
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	closeLock, err := d.beginTopology(ctx, apply)
	if err != nil {
		return switches.Result{}, err
	}
	defer closeLock()

	before, err := d.RSTPConfig(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if intent.Expected != nil && *intent.Expected != before {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet RSTP configuration changed; abort and restage", switches.ErrConflict)
	}
	config := intent.Overlay(before)
	if intent.ExpectedLivePorts != nil && !d.supportsRSTPTransition() {
		return switches.Result{}, switches.ErrUnsupported
	}
	transition := before.Protocol != config.Protocol
	if transition && (before.Enabled || !config.Enabled || intent.Enabled == nil) {
		return switches.Result{}, fmt.Errorf("%w: disable spanning tree before selecting and enabling a different protocol", switches.ErrConflict)
	}
	if (transition || config.Protocol == "mstp") && !d.supportsRSTPTransition() {
		return switches.Result{}, switches.ErrUnsupported
	}
	if config.Protocol == "mstp" && intent.Enabled == nil {
		return switches.Result{}, fmt.Errorf("%w: explicitly enable or disable spanning tree when MSTP is selected", switches.ErrConflict)
	}
	result := switches.Result{Changed: before != config, Before: before, After: config}
	if !result.Changed {
		if intent.ExpectedLivePorts != nil {
			state, err := d.readWriteState(ctx)
			if err != nil {
				return switches.Result{}, err
			}
			if err := d.checkTopologyPorts(ctx, state, nil, intent.ExpectedLivePorts); err != nil {
				return switches.Result{}, err
			}
		}
		return result, nil
	}
	if !validRSTPConfig(config) || config.MaxAgeSeconds < 2*(config.HelloTimeSeconds+1) ||
		config.MaxAgeSeconds > 2*(config.ForwardDelaySeconds-1) {
		return switches.Result{}, fmt.Errorf("%w: invalid TRENDnet RSTP bridge priority or timer combination", switches.ErrInvalidRequest)
	}
	payload := nativeRSTPConfig{
		Enabled: &config.Enabled, Protocol: config.Protocol,
		Settings: nativeRSTPSettings{
			Priority: &config.Priority, Delay: &config.ForwardDelaySeconds, Age: &config.MaxAgeSeconds,
			Hold: &config.TransmitHoldCount, Hello: &config.HelloTimeSeconds,
		},
	}
	if err := d.applyRSTPGlobal(ctx, apply, payload, before, config, intent.ExpectedLivePorts); err != nil {
		return switches.Result{}, err
	}
	return result, nil
}

type nativeRSTPPortPatch struct {
	Port      string `json:"portID"`
	Priority  int    `json:"priority"`
	PathCost  int    `json:"pathCost"`
	Edge      string `json:"edgePortConf"`
	Point     string `json:"p2PMacConf"`
	Migration bool   `json:"migrationStart"`
	Enabled   bool   `json:"enable"`
}

func (d *device) MutateRSTPPort(ctx context.Context, intent switches.RSTPPortIntent, apply bool) (switches.Result, error) {
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	closeLock, err := d.beginTopology(ctx, apply)
	if err != nil {
		return switches.Result{}, err
	}
	defer closeLock()

	number := d.profile.portNumber(intent.Port)
	if number == 0 || number > d.profile.physicalPorts {
		return switches.Result{}, switches.ErrNotFound
	}
	readWriteBaseline := func(ctx context.Context) (rstpState, error) {
		return d.readRSTPState(ctx, true)
	}
	before, err := readWriteBaseline(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if before.config.Protocol != "rstp" {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet must already be configured for RSTP", switches.ErrConflict)
	}
	row := before.ports[number-1]
	if intent.Expected != nil && !reflect.DeepEqual(*intent.Expected, row) {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet RSTP port configuration changed; abort and restage", switches.ErrConflict)
	}
	target := intent.Overlay(row)
	result := switches.Result{Changed: !reflect.DeepEqual(row, target), Before: row, After: target}
	if !result.Changed {
		return result, nil
	}
	if !before.config.Enabled {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet global RSTP must be enabled", switches.ErrConflict)
	}
	if !validRSTPPortValues(target.Priority, target.PathCost) || target.PathCost == 0 {
		return switches.Result{}, fmt.Errorf("%w: use an RSTP priority from 0–240 (step 16) and an explicit positive path cost up to 200000000", switches.ErrInvalidRequest)
	}
	edge := "No"
	if target.Edge {
		edge = "Yes"
	}
	var point string
	for native, mode := range rstpPointModes {
		if mode == target.PointToPoint {
			point = native
		}
	}
	payload := []nativeRSTPPortPatch{{
		Port: intent.Port, Priority: target.Priority, PathCost: target.PathCost, Edge: edge, Point: point, Enabled: *target.Enabled,
	}}
	after := before
	after.ports = slices.Clone(before.ports)
	after.ports[number-1] = target
	if err := applyQuiescentTopology(ctx, d, apply, rstpPortsPath, payload, []string{intent.Port}, readWriteBaseline, before, after); err != nil {
		return switches.Result{}, err
	}
	return result, nil
}
