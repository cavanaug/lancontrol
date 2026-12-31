package switchcli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/shellio"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func parseTopologyCommand(port string, words []string) (switches.Mutation, bool, error) {
	request := switches.Mutation{Action: "update"}
	if len(words) == 0 {
		return request, false, nil
	}
	no := strings.EqualFold(words[0], "no")
	if no {
		words = words[1:]
	}
	if len(words) == 0 {
		return request, false, nil
	}
	switch strings.ToLower(words[0]) {
	case "spanning-tree":
		if len(words) >= 2 && strings.EqualFold(words[1], "bpdu-passthrough") {
			live, err := parseExpectedLivePorts(words[2:])
			if err != nil {
				return request, true, err
			}
			intent := &switches.BPDUPassthroughIntent{Enabled: new(!no), ExpectedLivePorts: live}
			if port != "" {
				intent.Port = &port
			}
			request.Resource, request.BPDUPassthrough = "bpdu_passthrough", intent
			return request, true, intent.Validate()
		}
		if port == "" {
			intent, err := parseBridgeSTP(words[1:], no)
			request.Resource, request.RSTP = "rstp", intent
			return request, true, err
		}
		intent, err := parsePortSTP(port, words[1:], no)
		request.Resource, request.RSTPPort = "rstp_ports", intent
		return request, true, err
	case "loop-protection":
		intent := &switches.LoopDetectionIntent{}
		switch {
		case port == "" && len(words) == 2 && strings.EqualFold(words[1], "enable"):
			intent.Enabled = new(!no)
		case port == "" && !no && len(words) == 3 && strings.EqualFold(words[1], "mode"):
			intent.Mode = new(switches.LoopDetectionMode(strings.ToLower(words[2])))
		}
		if err := intent.Validate(); err != nil {
			return request, true, errors.New("use [no] loop-protection enable or loop-protection mode {disabled|detection|prevention} in global configuration")
		}
		request.Resource, request.LoopDetection = "loop_detection", intent
		return request, true, nil
	case "lacp":
		if no || len(words) != 3 {
			return request, true, errors.New("use lacp system-priority PRIORITY, lacp load-balance POLICY, or lacp timeout {long|short}")
		}
		if port != "" && strings.EqualFold(words[1], "timeout") {
			timeout := switches.LACPPortTimeout(strings.ToLower(words[2]))
			intent := &switches.LACPPortIntent{Port: port, Timeout: &timeout}
			request.Resource, request.LACPPort = "lacp_ports", intent
			return request, true, intent.Validate()
		}
		if port != "" {
			return request, true, errors.New("LACP system settings require global configuration mode")
		}
		intent := &switches.LACPIntent{}
		switch strings.ToLower(words[1]) {
		case "system-priority":
			priority, err := strconv.Atoi(words[2])
			if err != nil {
				return request, true, errors.New("LACP system priority must be a number")
			}
			intent.SystemPriority = &priority
		case "load-balance":
			intent.LoadBalanceAlgorithm = &words[2]
		default:
			return request, true, errors.New("use lacp system-priority PRIORITY or lacp load-balance POLICY")
		}
		request.Resource, request.LACP = "lacp", intent
		return request, true, intent.Validate()
	case "port-channel":
		if port != "" || len(words) < 2 {
			return request, true, errors.New("use port-channel ID mode {static|lacp} members LIST in global configuration")
		}
		intent := &switches.LAGIntent{ID: words[1]}
		mode := switches.LAGModeDisabled
		if !no {
			if len(words) < 6 || !strings.EqualFold(words[2], "mode") || !strings.EqualFold(words[4], "members") {
				return request, true, errors.New("use port-channel ID mode {static|lacp} members LIST")
			}
			mode = switches.LAGMode(strings.ToLower(words[3]))
			if mode != switches.LAGModeStatic && mode != switches.LAGModeLACP {
				return request, true, errors.New("expected static or lacp mode")
			}
			ports, err := parseMembers(strings.Join(words[5:], " "))
			if err != nil || len(ports) == 0 {
				return request, true, errors.New("expected a nonempty list of channel members")
			}
			intent.Members = &ports
		} else if len(words) != 2 {
			return request, true, errors.New("use no port-channel ID")
		} else {
			empty := []string{}
			intent.Members = &empty
		}
		intent.Mode = &mode
		request.Resource, request.LAG = "lag_config", intent
		return request, true, nil
	default:
		return request, false, nil
	}
}

func parseExpectedLivePorts(words []string) (*[]string, error) {
	if len(words) == 0 {
		return nil, nil
	}
	if len(words) < 2 || !strings.EqualFold(words[0], "expected-live-ports") {
		return nil, errors.New("use expected-live-ports PORTS")
	}
	ports, err := parseMembers(strings.Join(words[1:], " "))
	if err != nil {
		return nil, err
	}
	return &ports, nil
}

func parseBridgeSTP(words []string, no bool) (*switches.RSTPIntent, error) {
	usage := errors.New("use spanning-tree {mode {rstp|mstp|none} [expected-live-ports PORTS]|priority N|hello-time SECONDS|max-age N|forward-time N|bpdu tx hold-count N|transmit-hold-count N}")
	if no || len(words) < 2 {
		return nil, usage
	}
	intent := &switches.RSTPIntent{}
	if strings.EqualFold(words[0], "mode") {
		protocol := strings.ToLower(words[1])
		enabled := protocol == "rstp" || protocol == "mstp"
		if !enabled && protocol != "none" {
			return nil, usage
		}
		intent.Enabled = &enabled
		if enabled {
			intent.Protocol = &protocol
		}
		live, err := parseExpectedLivePorts(words[2:])
		if err != nil {
			return nil, err
		}
		intent.ExpectedLivePorts = live
		return intent, intent.Validate()
	}
	setting, value := strings.ToLower(words[0]), words[1]
	if len(words) == 4 && setting == "bpdu" && strings.EqualFold(words[1], "tx") && strings.EqualFold(words[2], "hold-count") {
		setting, value = "transmit-hold-count", words[3]
	} else if len(words) != 2 {
		return nil, usage
	}
	n, err := strconv.Atoi(value)
	if err != nil || n < 0 {
		return nil, usage
	}
	switch setting {
	case "priority":
		intent.Priority = &n
	case "hello-time":
		intent.HelloTimeSeconds = &n
	case "max-age":
		intent.MaxAgeSeconds = &n
	case "forward-time":
		intent.ForwardDelaySeconds = &n
	case "transmit-hold-count":
		intent.TransmitHoldCount = &n
	default:
		return nil, usage
	}
	return intent, nil
}

func parsePortSTP(port string, words []string, no bool) (*switches.RSTPPortIntent, error) {
	usage := errors.New("expected spanning-tree portfast edge, disable, cost, port-priority, or link-type")
	intent := &switches.RSTPPortIntent{Port: port}
	if len(words) == 1 && strings.EqualFold(words[0], "disable") {
		intent.Enabled = &no
		return intent, nil
	}
	if no && len(words) == 1 && strings.EqualFold(words[0], "portfast") ||
		!no && len(words) == 2 && strings.EqualFold(words[0], "portfast") && strings.EqualFold(words[1], "edge") {
		edge := !no
		intent.Edge = &edge
		return intent, nil
	}
	if no && len(words) == 1 && strings.EqualFold(words[0], "link-type") {
		intent.PointToPoint = new(switches.RSTPPointToPointAuto)
		return intent, nil
	}
	if no || len(words) != 2 {
		return nil, usage
	}
	if strings.EqualFold(words[0], "link-type") {
		var mode switches.RSTPPointToPoint
		switch strings.ToLower(words[1]) {
		case "point-to-point":
			mode = switches.RSTPPointToPointYes
		case "shared":
			mode = switches.RSTPPointToPointNo
		case "auto":
			mode = switches.RSTPPointToPointAuto
		default:
			return nil, errors.New("expected spanning-tree link-type {point-to-point|shared|auto}")
		}
		intent.PointToPoint = &mode
		return intent, nil
	}
	n, err := strconv.Atoi(words[1])
	if err != nil || n < 0 {
		return nil, usage
	}
	switch strings.ToLower(words[0]) {
	case "cost":
		intent.PathCost = &n
	case "port-priority":
		intent.Priority = &n
	default:
		return nil, usage
	}
	return intent, nil
}

func (c *console) configureTopology(ctx context.Context, words []string) (bool, error) {
	port := ""
	if c.configMode == "config-if" {
		port, _ = strings.CutPrefix(c.stagedTarget, "interface ")
	}
	request, handled, err := parseTopologyCommand(port, words)
	if !handled || err != nil {
		return handled, err
	}
	portScoped := request.RSTPPort != nil || request.LACPPort != nil ||
		request.BPDUPassthrough != nil && request.BPDUPassthrough.Port != nil
	if !portScoped && c.configMode != "" && c.configMode != "config" {
		return true, errors.New("select global configuration mode for this setting")
	}
	if request.RSTP != nil && request.RSTP.EditsBridgeSettings() && !c.device.RSTPBridgeWrite {
		return true, c.unsupported("RSTP bridge priority and timer edits")
	}
	if intent := request.LoopDetection; intent != nil {
		if intent.Mode != nil && !c.device.LoopModeWrite {
			return true, c.unsupported("loop-protection mode")
		}
		if c.device.LoopModeWrite && intent.Enabled != nil && *intent.Enabled {
			return true, errors.New("select loop-protection mode detection or prevention explicitly")
		}
	}
	if current, ok := c.plan.(*settingsDraft); ok && current.request.Resource == request.Resource {
		if request.LAG != nil && request.LAG.ID != current.request.LAG.ID && c.pending() {
			return true, errors.New("finish the pending port-channel change before selecting another group")
		}
		if updateTopologyDraft(current, request) {
			return true, nil
		}
	}
	if c.pending() {
		return true, errors.New("finish the pending change before editing a different resource")
	}
	err = c.retryExpiredRead(ctx, func() error { return c.stageTopology(ctx, request) })
	if err == nil && !portScoped {
		c.stagedTarget = ""
	}
	return true, err
}

func (c *console) stageTopology(ctx context.Context, request switches.Mutation) error {
	switch request.Resource {
	case "rstp":
		if c.device.RSTPConfigRead == nil || c.device.RSTPConfigWrite == nil {
			return c.unsupported("RSTP configuration")
		}
		before, err := c.device.RSTPConfigRead.RSTPConfig(ctx)
		if err != nil {
			return err
		}
		intent := request.RSTP
		intent.Expected = &before
		c.plan = candidateSettings(c.device, request, before, func(before switches.RSTPConfig) switches.RSTPConfig {
			return intent.Overlay(before)
		}, bridgeSTPLines)
	case "bpdu_passthrough":
		if c.device.BPDUPassthroughRead == nil || c.device.BPDUPassthroughWrite == nil {
			return c.unsupported("BPDU passthrough edits")
		}
		before, err := c.device.BPDUPassthroughRead.BPDUPassthrough(ctx)
		if err != nil {
			return err
		}
		intent := request.BPDUPassthrough
		if intent.Port != nil && !slices.ContainsFunc(before, func(port switches.BPDUPassthroughPort) bool {
			return *intent.Port == port.Port
		}) {
			return switches.ErrNotFound
		}
		intent.Expected = before
		c.plan = candidateSettings(c.device, request, before, intent.Overlay, bpduPassthroughLines)
	case "rstp_ports":
		if c.device.RSTPPortRead == nil || c.device.RSTPPortWrite == nil {
			return c.unsupported("RSTP interface configuration")
		}
		rows, err := c.device.RSTPPortRead.RSTPPorts(ctx)
		if err != nil {
			return err
		}
		intent := request.RSTPPort
		index := slices.IndexFunc(rows, func(row switches.RSTPPortConfig) bool { return row.Port == intent.Port })
		if index < 0 {
			return switches.ErrNotFound
		}
		before := rows[index]
		if before.Enabled == nil {
			return fmt.Errorf("%w: RSTP administrative state for port %s is unreported", switches.ErrConflict, intent.Port)
		}
		intent.Expected = &before
		c.plan = candidateSettings(c.device, request, before, func(before switches.RSTPPortConfig) switches.RSTPPortConfig {
			return intent.Overlay(before)
		}, portSTPLines)
	case "loop_detection":
		if c.device.LoopConfigRead == nil || c.device.LoopConfigWrite == nil {
			return c.unsupported("loop detection configuration")
		}
		before, err := c.device.LoopConfigRead.LoopDetectionConfig(ctx)
		if err != nil {
			return err
		}
		intent := request.LoopDetection
		intent.Expected = &before
		c.plan = candidateSettings(c.device, request, before, func(cfg switches.LoopDetectionConfig) switches.LoopDetectionConfig {
			if intent.Mode != nil {
				return switches.LoopDetectionConfig{Enabled: *intent.Mode != switches.LoopDetectionDisabled, Mode: *intent.Mode}
			}
			cfg.Enabled = *intent.Enabled
			if !cfg.Enabled && cfg.Mode != "" {
				cfg.Mode = switches.LoopDetectionDisabled
			}
			return cfg
		}, loopDetectionLines)
	case "lag_config":
		if c.device.LAGConfigRead == nil || c.device.LAGConfigWrite == nil {
			return c.unsupported("port-channel configuration")
		}
		config, err := c.device.LAGConfigRead.LinkAggregationConfig(ctx)
		if err != nil {
			return err
		}
		intent := request.LAG
		index := slices.IndexFunc(config.Slots, func(slot switches.LAGSlot) bool { return slot.ID == intent.ID })
		if index < 0 {
			return switches.ErrNotFound
		}
		before := config.Slots[index]
		intent.Expected = &before
		c.plan = candidateSettings(c.device, request, before, func(before switches.LAGSlot) switches.LAGSlot {
			before.Mode = *intent.Mode
			if intent.Members != nil {
				before.Members = *intent.Members
			}
			return before
		}, lagSlotLines)
	case "lacp", "lacp_ports":
		return c.stageLACP(ctx, request)
	}
	return nil
}

func (c *console) stageLACP(ctx context.Context, request switches.Mutation) error {
	if c.device.LAGConfigRead == nil ||
		(request.LACP != nil && c.device.LACPWrite == nil) || (request.LACPPort != nil && c.device.LACPPortWrite == nil) {
		return c.unsupported("LACP configuration")
	}
	config, err := c.device.LAGConfigRead.LinkAggregationConfig(ctx)
	if err != nil {
		return err
	}
	if intent := request.LACP; intent != nil {
		before := config.LACP
		intent.Expected = &before
		c.plan = candidateSettings(c.device, request, before, func(before switches.LACPSettings) switches.LACPSettings {
			return intent.Overlay(before)
		}, lacpSettingsLines)
		return nil
	}
	intent := request.LACPPort
	index := slices.IndexFunc(config.PortLACP, func(row switches.LACPPortConfig) bool { return row.Port == intent.Port })
	if index < 0 {
		return switches.ErrNotFound
	}
	before := config.PortLACP[index]
	intent.Expected = &before
	c.plan = candidateSettings(c.device, request, before, func(row switches.LACPPortConfig) switches.LACPPortConfig {
		row.Timeout = *intent.Timeout
		return row
	}, lacpPortLines)
	return nil
}

func updateTopologyDraft(d *settingsDraft, request switches.Mutation) bool {
	switch request.Resource {
	case "rstp":
		current, patch := d.request.RSTP, request.RSTP
		if patch.Enabled != nil {
			current.Enabled, current.Protocol = patch.Enabled, patch.Protocol
			current.ExpectedLivePorts = patch.ExpectedLivePorts
		}
		replaceSetting(&current.Priority, patch.Priority)
		replaceSetting(&current.ForwardDelaySeconds, patch.ForwardDelaySeconds)
		replaceSetting(&current.MaxAgeSeconds, patch.MaxAgeSeconds)
		replaceSetting(&current.TransmitHoldCount, patch.TransmitHoldCount)
		replaceSetting(&current.HelloTimeSeconds, patch.HelloTimeSeconds)
	case "bpdu_passthrough":
		current, patch := d.request.BPDUPassthrough, request.BPDUPassthrough
		if portScoped := current.Port != nil; portScoped != (patch.Port != nil) ||
			(portScoped && *current.Port != *patch.Port) {
			return false
		}
		current.Enabled, current.ExpectedLivePorts = patch.Enabled, patch.ExpectedLivePorts
	case "rstp_ports":
		current, patch := d.request.RSTPPort, request.RSTPPort
		replaceSetting(&current.Enabled, patch.Enabled)
		replaceSetting(&current.Priority, patch.Priority)
		replaceSetting(&current.PathCost, patch.PathCost)
		replaceSetting(&current.Edge, patch.Edge)
		replaceSetting(&current.PointToPoint, patch.PointToPoint)
	case "loop_detection":
		d.request.LoopDetection.Enabled, d.request.LoopDetection.Mode = request.LoopDetection.Enabled, request.LoopDetection.Mode
	case "lag_config":
		if d.request.LAG.ID != request.LAG.ID {
			return false
		}
		d.request.LAG.Mode, d.request.LAG.Members = request.LAG.Mode, request.LAG.Members
	case "lacp":
		replaceSetting(&d.request.LACP.SystemPriority, request.LACP.SystemPriority)
		replaceSetting(&d.request.LACP.LoadBalanceAlgorithm, request.LACP.LoadBalanceAlgorithm)
	case "lacp_ports":
		d.request.LACPPort.Timeout = request.LACPPort.Timeout
	}
	return true
}

func replaceSetting[T any](target **T, patch *T) {
	if patch != nil {
		*target = patch
	}
}

func bridgeSTPLines(cfg switches.RSTPConfig) []string {
	mode := "none"
	if cfg.Enabled {
		mode = sessionDisplayValue(cfg.Protocol)
	}
	return []string{
		"spanning-tree mode " + mode, fmt.Sprintf("spanning-tree priority %d", cfg.Priority),
		fmt.Sprintf("spanning-tree hello-time %d", cfg.HelloTimeSeconds),
		fmt.Sprintf("spanning-tree max-age %d", cfg.MaxAgeSeconds),
		fmt.Sprintf("spanning-tree forward-time %d", cfg.ForwardDelaySeconds),
		fmt.Sprintf("spanning-tree transmit-hold-count %d", cfg.TransmitHoldCount),
	}
}

func portSTPLines(cfg switches.RSTPPortConfig) []string {
	lines := []string{"interface " + sessionDisplayValue(cfg.Port)}
	if cfg.Enabled != nil {
		admin := " spanning-tree disable"
		if *cfg.Enabled {
			admin = " no spanning-tree disable"
		}
		lines = append(lines, admin)
	}
	edge, link := " no spanning-tree portfast", "auto"
	if cfg.Edge {
		edge = " spanning-tree portfast edge"
	}
	switch cfg.PointToPoint {
	case switches.RSTPPointToPointYes:
		link = "point-to-point"
	case switches.RSTPPointToPointNo:
		link = "shared"
	}
	return append(lines, edge,
		fmt.Sprintf(" spanning-tree port-priority %d", cfg.Priority), fmt.Sprintf(" spanning-tree cost %d", cfg.PathCost),
		" spanning-tree link-type "+link)
}

func loopDetectionLines(cfg switches.LoopDetectionConfig) []string {
	if cfg.Mode != "" {
		return []string{"loop-protection mode " + sessionDisplayValue(string(cfg.Mode))}
	}
	if cfg.Enabled {
		return []string{"loop-protection enable"}
	}
	return []string{"no loop-protection enable"}
}

func lagSlotLines(slot switches.LAGSlot) []string {
	if slot.Mode == switches.LAGModeDisabled {
		return []string{"no port-channel " + sessionDisplayValue(slot.ID)}
	}
	return []string{fmt.Sprintf("port-channel %s mode %s members %s",
		sessionDisplayValue(slot.ID), slot.Mode, sessionDisplayValue(strings.Join(slot.Members, ",")))}
}

func lacpSettingsLines(cfg switches.LACPSettings) []string {
	return []string{fmt.Sprintf("lacp system-priority %d", cfg.SystemPriority),
		"lacp load-balance " + sessionDisplayValue(cfg.LoadBalanceAlgorithm)}
}

func lacpPortLines(cfg switches.LACPPortConfig) []string {
	return []string{"interface " + sessionDisplayValue(cfg.Port), " lacp timeout " + string(cfg.Timeout)}
}

func showSettings(out io.Writer, lines []string) error {
	_, err := fmt.Fprintln(out, strings.Join(lines, "\n"))
	return err
}

func showRSTPConfig(out io.Writer, config switches.RSTPConfig) error {
	return showSettings(out, bridgeSTPLines(config))
}

func showRSTPPorts(out io.Writer, rows []switches.RSTPPortConfig) error {
	for _, row := range rows {
		if err := showSettings(out, portSTPLines(row)); err != nil {
			return err
		}
	}
	return nil
}

func showBPDUPassthrough(out io.Writer, ports []switches.BPDUPassthroughPort) error {
	table := shellio.NewTable(out, "Port", "BPDU passthrough")
	for _, port := range ports {
		table.Row(port.Port, stateLabel(port.Enabled))
	}
	return table.Flush()
}

func bpduPassthroughLines(ports []switches.BPDUPassthroughPort) []string {
	lines := make([]string, len(ports))
	for i, port := range ports {
		lines[i] = fmt.Sprintf("! Port %s BPDU passthrough %s", sessionDisplayValue(port.Port), stateLabel(port.Enabled))
	}
	return lines
}

func showLoopDetection(out io.Writer, config switches.LoopDetectionConfig) error {
	return showSettings(out, loopDetectionLines(config))
}

func showLoopPorts(out io.Writer, ports []switches.LoopDetectionPortStatus) error {
	table := shellio.NewTable(out, "Port", "Loop detection status")
	for _, row := range ports {
		table.Row(row.Port, row.Status)
		markLoopStatus(table, row.Status)
	}
	return table.Flush()
}

func markLoopStatus(table *shellio.Table, status string) {
	switch strings.ToLower(status) {
	case "blocked", "blocking", "loop blocked":
		table.MarkCell(0, shellio.Warning)
		table.MarkCell(1, shellio.Warning)
	case "loop", "looping", "loop detected":
		table.MarkCell(0, shellio.Fault)
		table.MarkCell(1, shellio.Fault)
	}
}

func showLAGConfig(out io.Writer, config switches.LinkAggregationConfig) error {
	for _, slot := range config.Slots {
		if err := showSettings(out, lagSlotLines(slot)); err != nil {
			return err
		}
	}
	if err := showSettings(out, lacpSettingsLines(config.LACP)); err != nil {
		return err
	}
	for _, row := range config.PortLACP {
		if err := showSettings(out, lacpPortLines(row)); err != nil {
			return err
		}
	}
	return nil
}
