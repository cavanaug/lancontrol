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

func parsePhysicalCommand(port string, words []string) (switches.Mutation, bool, error) {
	if len(words) == 0 {
		return switches.Mutation{}, false, nil
	}
	no := strings.EqualFold(words[0], "no")
	if no {
		words = words[1:]
	}
	if len(words) == 0 {
		return switches.Mutation{}, false, nil
	}
	switch strings.ToLower(words[0]) {
	case "monitor":
		if port != "" {
			return switches.Mutation{}, true, errors.New("use monitor session in global configuration")
		}
		intent, err := parseMirrorCommand(words[1:], no)
		return switches.Mutation{Resource: "mirror_sessions", Action: "update", Mirror: intent}, true, err
	case "poe":
		intent, err := parsePoECommand(port, words[1:], no)
		return switches.Mutation{Resource: "poe_ports", Action: "update", PoE: intent}, true, err
	default:
		return switches.Mutation{}, false, nil
	}
}

var poePriorityNames = []string{"low", "medium", "high", "critical"}

func parsePoECommand(port string, words []string, no bool) (*switches.PoEIntent, error) {
	const usage = "use [no] poe disabled, poe priority {low|medium|high|critical}, or poe limit W watts in interface configuration"
	if port == "" {
		return nil, errors.New(usage)
	}
	intent := &switches.PoEIntent{Port: port}
	switch {
	case len(words) == 1 && strings.EqualFold(words[0], "disabled"):
		intent.Enabled = &no
	case !no && len(words) == 2 && strings.EqualFold(words[0], "priority"):
		priority := slices.Index(poePriorityNames, strings.ToLower(words[1]))
		if priority < 0 {
			return nil, errors.New(usage)
		}
		intent.Priority = &priority
	case !no && len(words) == 3 && strings.EqualFold(words[0], "limit") && strings.EqualFold(words[2], "watts"):
		watts, err := strconv.Atoi(words[1])
		if err != nil || watts < 1 {
			return nil, errors.New("expected a positive whole-watt PoE limit")
		}
		intent.PowerLimitWatts = &watts
	default:
		return nil, errors.New(usage)
	}
	return intent, nil
}

func parseMirrorCommand(words []string, no bool) (*switches.MirrorIntent, error) {
	const usage = "use monitor session ID source [interface] LIST [rx|tx|both], monitor session ID destination [interface] PORT, or no monitor session ID"
	if len(words) < 2 || !strings.EqualFold(words[0], "session") {
		return nil, errors.New(usage)
	}
	id, err := strconv.Atoi(words[1])
	if err != nil || id < 1 {
		return nil, errors.New("expected a positive monitor session ID")
	}
	intent := &switches.MirrorIntent{ID: id}
	if no {
		if len(words) != 2 {
			return nil, errors.New("use no monitor session ID")
		}
		disabled := false
		intent.Enabled = &disabled
		return intent, nil
	}
	if len(words) < 4 {
		return nil, errors.New(usage)
	}
	values := words[3:]
	if strings.EqualFold(values[0], "interface") {
		values = values[1:]
	}
	switch strings.ToLower(words[2]) {
	case "destination":
		if len(values) != 1 || !validMirrorCommandPort(values[0]) {
			return nil, errors.New("expected one monitor session destination port")
		}
		destination := values[0]
		intent.DestinationPort = &destination
	case "source":
		if err := parseMirrorSources(intent, values); err != nil {
			return nil, err
		}
	default:
		return nil, errors.New(usage)
	}
	return intent, nil
}

func parseMirrorSources(intent *switches.MirrorIntent, values []string) error {
	direction := "both"
	if len(values) > 0 {
		switch last := strings.ToLower(values[len(values)-1]); last {
		case "rx", "tx", "both":
			direction = last
			values = values[:len(values)-1]
		}
	}
	ports, err := parseMembers(strings.Join(values, " "))
	if err != nil {
		return fmt.Errorf("invalid monitor session source list: %w", err)
	}
	if ports == nil {
		ports = []string{}
	}
	seen := make(map[string]bool, len(ports))
	for _, port := range ports {
		if !validMirrorCommandPort(port) || seen[port] {
			return fmt.Errorf("invalid or duplicate monitor session source port: %s", sessionDisplayValue(port))
		}
		seen[port] = true
	}
	if direction != "tx" {
		intent.RXSourcePorts = &ports
	}
	if direction != "rx" {
		intent.TXSourcePorts = &ports
	}
	return nil
}

func validMirrorCommandPort(port string) bool {
	return port != "" && port != "-" && !strings.EqualFold(port, "none") && !strings.ContainsAny(port, ", \t\r\n")
}

func (c *console) configurePhysical(ctx context.Context, words []string) (bool, error) {
	port := ""
	if c.configMode == "config-if" {
		port, _ = strings.CutPrefix(c.stagedTarget, "interface ")
	}
	request, handled, err := parsePhysicalCommand(port, words)
	if !handled || err != nil {
		return handled, err
	}
	if request.Mirror != nil && c.configMode != "" && c.configMode != "config" {
		return true, errors.New("select global configuration mode for monitor session")
	}
	if err := c.checkMirrorClear(request.Mirror); err != nil {
		return true, err
	}
	if current, ok := c.plan.(*settingsDraft); ok {
		if patch, staged := request.Mirror, current.request.Mirror; patch != nil && staged != nil && patch.ID == staged.ID {
			updateMirrorDraft(staged, patch)
			return true, nil
		}
		if patch, staged := request.PoE, current.request.PoE; patch != nil && staged != nil && patch.Port == staged.Port {
			replaceSetting(&staged.Enabled, patch.Enabled)
			replaceSetting(&staged.Priority, patch.Priority)
			replaceSetting(&staged.PowerLimitWatts, patch.PowerLimitWatts)
			return true, nil
		}
	}
	if c.pending() {
		return true, errors.New("finish the pending change before editing a different resource or target")
	}
	err = c.retryExpiredRead(ctx, func() error { return c.stagePhysical(ctx, request) })
	if err == nil && request.Mirror != nil {
		c.stagedTarget = ""
	}
	return true, err
}

func (c *console) checkMirrorClear(intent *switches.MirrorIntent) error {
	if intent != nil && intent.Enabled != nil && !*intent.Enabled && c.device.MirroringRetainsConfig {
		return fmt.Errorf("%w: this profile retains mirror settings when disabled; use PATCH /mirror-sessions/{id} with enabled=false", switches.ErrUnsupported)
	}
	return nil
}

func (c *console) stagePhysical(ctx context.Context, request switches.Mutation) error {
	if patch := request.Mirror; patch != nil {
		if c.device.MirroringRead == nil || c.device.MirroringWrite == nil {
			return c.unsupported("monitor session configuration")
		}
		rows, err := c.device.MirroringRead.PortMirroring(ctx)
		if err != nil {
			return err
		}
		index := slices.IndexFunc(rows, func(row switches.MirrorSession) bool { return row.ID == patch.ID })
		if index < 0 {
			return switches.ErrNotFound
		}
		before := rows[index]
		intent := &switches.MirrorIntent{ID: patch.ID, Expected: &before}
		updateMirrorDraft(intent, patch)
		request.Mirror = intent
		c.plan = candidateSettings(c.device, request, before, func(before switches.MirrorSession) switches.MirrorSession {
			return overlayMirrorDraft(before, intent)
		}, mirrorSessionLines)
		return nil
	}

	if c.device.PoERead == nil || c.device.PoEWrite == nil {
		return c.unsupported("PoE interface configuration")
	}
	rows, err := c.device.PoERead.PoE(ctx)
	if err != nil {
		return err
	}
	intent := request.PoE
	index := slices.IndexFunc(rows, func(row switches.PoEPort) bool { return row.Port == intent.Port })
	if index < 0 {
		return switches.ErrNotFound
	}
	before := rows[index].PoEConfig
	intent.Expected = &before
	c.plan = candidateSettings(c.device, request, before, func(before switches.PoEConfig) switches.PoEConfig {
		return intent.Overlay(before)
	}, poePortLines)
	return nil
}

func updateMirrorDraft(current, patch *switches.MirrorIntent) {
	if patch.Enabled != nil && !*patch.Enabled {
		*current = switches.MirrorIntent{ID: current.ID, Expected: current.Expected, Enabled: patch.Enabled}
		return
	}
	if current.Enabled != nil && !*current.Enabled {
		// Continue from the staged reset. Explicit empty fields prevent a
		// new partial session from borrowing settings from the running slot.
		destination, sources, ingress := "", []string{}, false
		current.DestinationPort, current.DestinationIngress = &destination, &ingress
		current.RXSourcePorts, current.TXSourcePorts = &sources, &sources
	}
	current.Enabled = nil
	replaceSetting(&current.DestinationPort, patch.DestinationPort)
	replaceSetting(&current.RXSourcePorts, patch.RXSourcePorts)
	replaceSetting(&current.TXSourcePorts, patch.TXSourcePorts)
	if overlayMirrorDraft(*current.Expected, current).Enabled {
		enabled := true
		current.Enabled = &enabled
	}
}

func overlayMirrorDraft(before switches.MirrorSession, intent *switches.MirrorIntent) switches.MirrorSession {
	if intent.Enabled != nil && !*intent.Enabled {
		return switches.MirrorSession{ID: before.ID}
	}
	if intent.DestinationPort != nil {
		before.DestinationPort = *intent.DestinationPort
	}
	if intent.DestinationIngress != nil {
		before.DestinationIngress = *intent.DestinationIngress
	}
	if intent.RXSourcePorts != nil {
		before.RXSourcePorts = *intent.RXSourcePorts
	}
	if intent.TXSourcePorts != nil {
		before.TXSourcePorts = *intent.TXSourcePorts
	}
	before.Enabled = before.DestinationPort != "" && len(before.RXSourcePorts)+len(before.TXSourcePorts) != 0
	return before
}

func mirrorSessionLines(session switches.MirrorSession) []string {
	prefix := fmt.Sprintf("monitor session %d", session.ID)
	commandPrefix := prefix
	var lines []string
	if !session.Enabled && session.DestinationPort != "" && len(session.RXSourcePorts)+len(session.TXSourcePorts) != 0 {
		// A complete disabled session retains its settings. They are not
		// active commands until the session is enabled.
		commandPrefix = "! " + prefix
		lines = append(lines, commandPrefix+" disabled; settings retained")
	}
	if session.DestinationPort != "" {
		lines = append(lines, commandPrefix+" destination "+sessionDisplayValue(session.DestinationPort))
		if session.DestinationIngress {
			lines = append(lines, "! "+prefix+" destination ingress enabled")
		}
	}
	for _, source := range []struct {
		direction string
		ports     []string
	}{{"rx", session.RXSourcePorts}, {"tx", session.TXSourcePorts}} {
		if len(source.ports) != 0 {
			ports := slices.Sorted(slices.Values(source.ports))
			lines = append(lines, commandPrefix+" source "+sessionDisplayValue(strings.Join(ports, ","))+" "+source.direction)
		}
	}
	if len(lines) == 0 {
		return []string{"no " + prefix}
	}
	return lines
}

func poePortLines(config switches.PoEConfig) []string {
	setting := " poe disabled"
	if config.Enabled {
		setting = " no poe disabled"
	}
	lines := []string{"interface " + sessionDisplayValue(config.Port), setting}
	if config.Priority >= 0 && config.Priority < len(poePriorityNames) {
		lines = append(lines, " poe priority "+poePriorityNames[config.Priority])
	}
	if config.PowerLimitMode == "manual" {
		lines = append(lines, fmt.Sprintf(" poe limit %d watts", config.PowerLimitWatts))
	}
	return lines
}

func showMirrorSessions(out io.Writer, rows []switches.MirrorSession) error {
	table := shellio.NewTable(out, "Session", "Enabled", "Destination", "Destination ingress", "RX sources", "TX sources")
	table.Column(0, shellio.Number)
	for _, row := range rows {
		table.Row(strconv.Itoa(row.ID), strconv.FormatBool(row.Enabled), physicalDisplayValue(row.DestinationPort),
			strconv.FormatBool(row.DestinationIngress), physicalDisplayValue(strings.Join(row.RXSourcePorts, ",")),
			physicalDisplayValue(strings.Join(row.TXSourcePorts, ",")))
	}
	return table.Flush()
}

func showPoEPorts(out io.Writer, rows []switches.PoEPort) error {
	table := shellio.NewTable(out, "Port", "Admin enabled", "Effective enabled", "Status", "Limit mode", "Limit (W)", "Priority", "Schedule", "Draw (W)")
	table.Column(5, shellio.Number)
	table.Column(6, shellio.Number)
	table.Column(8, shellio.Number)
	for _, row := range rows {
		table.Row(physicalDisplayValue(row.Port), strconv.FormatBool(row.Enabled), strconv.FormatBool(row.OperationalEnabled),
			physicalDisplayValue(row.Status), physicalDisplayValue(row.PowerLimitMode), strconv.Itoa(row.PowerLimitWatts),
			strconv.Itoa(row.Priority), physicalDisplayValue(row.ScheduleProfile), fmt.Sprintf("%g", row.PowerDrawWatts))
	}
	return table.Flush()
}

func physicalDisplayValue(value string) string {
	if value == "" {
		return "-"
	}
	return value
}
