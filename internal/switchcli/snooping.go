package switchcli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/switchctl/internal/shellio"
	"github.com/cavanaug/switchctl/internal/switches"
)

const (
	igmpSnoopingCommand = "ip igmp snooping"
	mldSnoopingCommand  = "ipv6 mld snooping"
	dhcpSnoopingCommand = "ip dhcp snooping"
)

func parseSnoopingCommand(port string, words []string) (switches.Mutation, bool, error) {
	enabled := len(words) == 0 || !strings.EqualFold(words[0], "no")
	if !enabled {
		words = words[1:]
	}
	shortMLD := len(words) >= 2 && strings.EqualFold(words[0], "mld") && strings.EqualFold(words[1], "snooping")
	if shortMLD {
		words = append([]string{"ipv6"}, words...)
	}
	if len(words) < 3 {
		return switches.Mutation{}, false, nil
	}
	command := strings.ToLower(strings.Join(words[:3], " "))
	args := words[3:]
	request := switches.Mutation{Action: "update"}
	switch command {
	case igmpSnoopingCommand, mldSnoopingCommand:
		if len(args) == 1 && strings.EqualFold(args[0], "fast-leave") {
			if port == "" {
				return request, true, errors.New("select an interface before editing multicast fast leave")
			}
			intent := &switches.MulticastFastLeaveIntent{Port: port, Enabled: &enabled}
			if command == igmpSnoopingCommand {
				request.Resource, request.IGMPFastLeave = "igmp_fast_leave", intent
			} else {
				request.Resource, request.MLDFastLeave = "mld_fast_leave", intent
			}
			return request, true, nil
		}
		if port != "" {
			return switches.Mutation{}, true, fmt.Errorf("select global configuration mode for %s", command)
		}
		intent := &switches.MulticastSnoopingIntent{}
		if len(args) == 0 {
			intent.Global = &switches.MulticastSnoopingGlobalIntent{Enabled: &enabled}
		} else if id, ok := snoopingVLANID(args); ok {
			intent.VLAN = &switches.MulticastSnoopingVLANIntent{ID: id, Enabled: &enabled}
		} else if enabled && len(args) == 2 && strings.EqualFold(args[0], "report-suppression") {
			value, err := strconv.Atoi(args[1])
			if err != nil || value < 0 {
				return request, true, errors.New("report suppression must be a nonnegative number")
			}
			intent.Global = &switches.MulticastSnoopingGlobalIntent{ReportSuppression: &value}
		} else if enabled && len(args) == 4 && strings.EqualFold(args[2], "version") {
			id, ok := snoopingVLANID(args[:2])
			version, err := strconv.Atoi(args[3])
			if !ok || err != nil || version < 1 {
				return request, true, errors.New("expected a VLAN ID and positive protocol version")
			}
			intent.VLAN = &switches.MulticastSnoopingVLANIntent{ID: id, Version: &version}
		} else {
			return switches.Mutation{}, true, fmt.Errorf("usage: [no] %s [vlan ID]", command)
		}
		if command == igmpSnoopingCommand {
			request.Resource, request.IGMPConfig = "igmp_config", intent
		} else {
			request.Resource, request.MLDConfig = "mld_config", intent
		}
	case dhcpSnoopingCommand:
		intent := &switches.DHCPSnoopingIntent{}
		trust := len(args) == 1 && strings.EqualFold(args[0], "trust")
		if port != "" || trust {
			if port == "" || !trust {
				return switches.Mutation{}, true, errors.New("DHCP snooping uses [no] ip dhcp snooping trust in interface configuration; other DHCP snooping settings require global configuration")
			}
			intent.Port = &switches.DHCPSnoopingPortIntent{Port: port, Trusted: &enabled}
		} else if len(args) == 0 {
			intent.Global = &switches.DHCPSnoopingGlobalIntent{Enabled: &enabled}
		} else if len(args) == 2 && strings.EqualFold(args[0], "mac") && strings.EqualFold(args[1], "verification") {
			intent.Global = &switches.DHCPSnoopingGlobalIntent{MACVerify: &enabled}
		} else if id, ok := snoopingVLANID(args); ok {
			intent.VLAN = &switches.DHCPSnoopingVLANIntent{ID: id, Enabled: &enabled}
		} else {
			return switches.Mutation{}, true, errors.New("usage: [no] ip dhcp snooping [vlan ID | mac verification]")
		}
		request.Resource, request.DHCPSnooping = "dhcp_snooping", intent
	default:
		return switches.Mutation{}, false, nil
	}
	return request, true, nil
}

func snoopingVLANID(args []string) (int, bool) {
	if len(args) != 2 || !strings.EqualFold(args[0], "vlan") {
		return 0, false
	}
	id, err := strconv.Atoi(args[1])
	return id, err == nil && id >= 1 && id <= 4094
}

func (c *console) configureSnooping(ctx context.Context, words []string) (bool, error) {
	port := ""
	if c.configMode == "config-if" {
		if target, ok := strings.CutPrefix(c.stagedTarget, "interface "); ok {
			port = target
		}
	}
	request, handled, err := parseSnoopingCommand(port, words)
	if !handled || err != nil {
		return handled, err
	}
	interfaceSetting := request.DHCPSnooping != nil && request.DHCPSnooping.Port != nil ||
		request.IGMPFastLeave != nil || request.MLDFastLeave != nil
	if !interfaceSetting && c.configMode != "" && c.configMode != "config" {
		return true, errors.New("select global configuration mode for this snooping setting")
	}
	if current, ok := c.plan.(*settingsDraft); ok {
		if updated, err := updateSnoopingDraft(current, request); updated || err != nil {
			return true, err
		}
	}
	if c.pending() {
		return true, errors.New("finish the pending change before editing a different snooping scope or resource")
	}
	err = c.retryExpiredRead(ctx, func() error { return c.stageSnooping(ctx, request) })
	if err == nil && !interfaceSetting {
		c.stagedTarget = ""
	}
	return true, err
}

func updateSnoopingDraft(d *settingsDraft, patch switches.Mutation) (bool, error) {
	if d.request.Resource != patch.Resource {
		return false, nil
	}
	if i := patch.IGMPFastLeave; i != nil {
		d.request.IGMPFastLeave.Enabled = i.Enabled
		return true, nil
	}
	if i := patch.MLDFastLeave; i != nil {
		d.request.MLDFastLeave.Enabled = i.Enabled
		return true, nil
	}
	if current, next := d.request.DHCPSnooping, patch.DHCPSnooping; next != nil {
		switch {
		case current.Global != nil && next.Global != nil:
			replaceSetting(&current.Global.Enabled, next.Global.Enabled)
			replaceSetting(&current.Global.MACVerify, next.Global.MACVerify)
		case current.VLAN != nil && next.VLAN != nil && current.VLAN.ID == next.VLAN.ID:
			current.VLAN.Enabled = next.VLAN.Enabled
		case current.Port != nil && next.Port != nil && current.Port.Port == next.Port.Port:
			current.Port.Trusted = next.Port.Trusted
		default:
			return false, nil
		}
		return true, nil
	}
	current, next := d.request.IGMPConfig, patch.IGMPConfig
	if patch.Resource == "mld_config" {
		current, next = d.request.MLDConfig, patch.MLDConfig
	}
	switch {
	case current.Global != nil && next.Global != nil:
		if next.Global.ReportSuppression != nil && current.Global.Expected.ReportSuppression == nil {
			return true, fmt.Errorf("%w: multicast report suppression is not reported by this profile", switches.ErrUnsupported)
		}
		replaceSetting(&current.Global.Enabled, next.Global.Enabled)
		replaceSetting(&current.Global.ReportSuppression, next.Global.ReportSuppression)
	case current.VLAN != nil && next.VLAN != nil && current.VLAN.ID == next.VLAN.ID:
		replaceSetting(&current.VLAN.Enabled, next.VLAN.Enabled)
		replaceSetting(&current.VLAN.Version, next.VLAN.Version)
	default:
		return false, nil
	}
	return true, nil
}

func (c *console) stageSnooping(ctx context.Context, request switches.Mutation) error {
	switch request.Resource {
	case "igmp_config":
		if c.device.IGMPConfigRead == nil || c.device.IGMPConfigWrite == nil {
			return c.unsupported("IGMP snooping configuration")
		}
		return c.stageMulticastSnooping(ctx, request, request.IGMPConfig, igmpSnoopingCommand, c.device.IGMPConfigRead.IGMPConfig)
	case "mld_config":
		if c.device.MLDConfigRead == nil || c.device.MLDConfigWrite == nil {
			return c.unsupported("MLD snooping configuration")
		}
		return c.stageMulticastSnooping(ctx, request, request.MLDConfig, mldSnoopingCommand, c.device.MLDConfigRead.MLDConfig)
	case "igmp_fast_leave":
		if c.device.IGMPFastLeaveRead == nil || c.device.IGMPFastLeaveWrite == nil {
			return c.unsupported("IGMP fast leave")
		}
		return c.stageFastLeave(ctx, request, request.IGMPFastLeave, igmpSnoopingCommand, c.device.IGMPFastLeaveRead.IGMPFastLeave)
	case "mld_fast_leave":
		if c.device.MLDFastLeaveRead == nil || c.device.MLDFastLeaveWrite == nil {
			return c.unsupported("MLD fast leave")
		}
		return c.stageFastLeave(ctx, request, request.MLDFastLeave, mldSnoopingCommand, c.device.MLDFastLeaveRead.MLDFastLeave)
	case "dhcp_snooping":
		if c.device.DHCPConfigRead == nil || c.device.DHCPConfigWrite == nil {
			return c.unsupported("DHCP snooping configuration")
		}
		return c.stageDHCPSnooping(ctx, request)
	default:
		return switches.ErrInvalidRequest
	}
}

func (c *console) stageMulticastSnooping(ctx context.Context, request switches.Mutation, intent *switches.MulticastSnoopingIntent,
	command string, read func(context.Context) (switches.MulticastSnoopingConfig, error),
) error {
	cfg, err := read(ctx)
	if err != nil {
		return err
	}
	if i := intent.Global; i != nil {
		if i.ReportSuppression != nil && cfg.Global.ReportSuppression == nil {
			return c.unsupported("multicast report suppression")
		}
		i.Expected = &cfg.Global
		c.plan = candidateSettings(c.device, request, cfg.Global, func(before switches.MulticastSnoopingGlobal) switches.MulticastSnoopingGlobal {
			if i.Enabled != nil {
				before.Enabled = *i.Enabled
			}
			replaceSetting(&before.ReportSuppression, i.ReportSuppression)
			return before
		}, func(row switches.MulticastSnoopingGlobal) []string {
			lines := []string{snoopingToggle(command, row.Enabled)}
			if row.ReportSuppression != nil {
				lines = append(lines, fmt.Sprintf("%s report-suppression %d", command, *row.ReportSuppression))
			}
			return lines
		})
		return nil
	}
	if cfg.VLANsUnavailable {
		return c.unsupported("per-VLAN snooping configuration")
	}
	i := intent.VLAN
	index := slices.IndexFunc(cfg.VLANs, func(row switches.MulticastSnoopingVLAN) bool { return row.ID == i.ID })
	if index < 0 {
		return switches.ErrNotFound
	}
	before := cfg.VLANs[index]
	i.Expected = &before
	c.plan = candidateSettings(c.device, request, before, func(row switches.MulticastSnoopingVLAN) switches.MulticastSnoopingVLAN {
		if i.Enabled != nil {
			row.Enabled = *i.Enabled
		}
		if i.Version != nil {
			row.Version = *i.Version
		}
		return row
	}, func(row switches.MulticastSnoopingVLAN) []string {
		scope := fmt.Sprintf("%s vlan %d", command, row.ID)
		return []string{snoopingToggle(scope, row.Enabled), fmt.Sprintf("%s version %d", scope, row.Version)}
	})
	return nil
}

func (c *console) stageFastLeave(ctx context.Context, request switches.Mutation, intent *switches.MulticastFastLeaveIntent,
	command string, read func(context.Context) ([]switches.MulticastFastLeave, error),
) error {
	rows, err := read(ctx)
	if err != nil {
		return err
	}
	index := slices.IndexFunc(rows, func(row switches.MulticastFastLeave) bool { return row.Port == intent.Port })
	if index < 0 {
		return switches.ErrNotFound
	}
	before := rows[index]
	intent.Expected = &before
	c.plan = candidateSettings(c.device, request, before, func(row switches.MulticastFastLeave) switches.MulticastFastLeave {
		row.Enabled = *intent.Enabled
		return row
	}, func(row switches.MulticastFastLeave) []string {
		return []string{"interface " + sessionDisplayValue(row.Port), " " + snoopingToggle(command+" fast-leave", row.Enabled)}
	})
	return nil
}

func showFastLeave(out io.Writer, rows []switches.MulticastFastLeave) error {
	table := shellio.NewTable(out, "Port", "Fast leave")
	table.Column(0, shellio.Interface)
	for _, row := range rows {
		table.Row(row.Port, stateLabel(row.Enabled))
	}
	return table.Flush()
}

func (c *console) stageDHCPSnooping(ctx context.Context, request switches.Mutation) error {
	cfg, err := c.device.DHCPConfigRead.DHCPSnoopingConfig(ctx)
	if err != nil {
		return err
	}
	intent := request.DHCPSnooping
	switch {
	case intent.Global != nil:
		i := intent.Global
		i.Expected = &cfg.Global
		c.plan = candidateSettings(c.device, request, cfg.Global, func(row switches.DHCPSnoopingGlobal) switches.DHCPSnoopingGlobal {
			if i.Enabled != nil {
				row.Enabled = *i.Enabled
			}
			if i.MACVerify != nil {
				row.MACVerify = *i.MACVerify
			}
			return row
		}, func(row switches.DHCPSnoopingGlobal) []string {
			return []string{snoopingToggle(dhcpSnoopingCommand, row.Enabled),
				snoopingToggle(dhcpSnoopingCommand+" mac verification", row.MACVerify)}
		})
	case intent.VLAN != nil:
		i := intent.VLAN
		index := slices.IndexFunc(cfg.VLANs, func(row switches.DHCPSnoopingVLAN) bool { return row.ID == i.ID })
		if index < 0 {
			return switches.ErrNotFound
		}
		before := cfg.VLANs[index]
		i.Expected = &before
		c.plan = candidateSettings(c.device, request, before, func(row switches.DHCPSnoopingVLAN) switches.DHCPSnoopingVLAN {
			row.Enabled = *i.Enabled
			return row
		}, func(row switches.DHCPSnoopingVLAN) []string {
			return []string{snoopingToggle(fmt.Sprintf("%s vlan %d", dhcpSnoopingCommand, row.ID), row.Enabled)}
		})
	case intent.Port != nil:
		i := intent.Port
		index := slices.IndexFunc(cfg.Ports, func(row switches.DHCPSnoopingPort) bool { return row.Port == i.Port })
		if index < 0 {
			return switches.ErrNotFound
		}
		before := cfg.Ports[index]
		i.Expected = &before
		c.plan = candidateSettings(c.device, request, before, func(row switches.DHCPSnoopingPort) switches.DHCPSnoopingPort {
			row.Trusted = *i.Trusted
			return row
		}, func(row switches.DHCPSnoopingPort) []string {
			return []string{"interface " + sessionDisplayValue(row.Port), " " + snoopingToggle(dhcpSnoopingCommand+" trust", row.Trusted)}
		})
	}
	return nil
}

func snoopingToggle(command string, enabled bool) string {
	if enabled {
		return command
	}
	return "no " + command
}

func showMulticastConfig(out io.Writer, protocol string, config switches.MulticastSnoopingConfig) error {
	global := config.Global
	lines := []string{fmt.Sprintf("%s snooping: %s", protocol, stateLabel(global.Enabled))}
	if global.ReportSuppression != nil {
		lines = append(lines, fmt.Sprintf("Report suppression: %d", *global.ReportSuppression))
	}
	if global.Mode != "" {
		lines = append(lines, "Mode: "+sessionDisplayValue(global.Mode))
	}
	if global.ValidateIPv4Headers != nil {
		lines = append(lines, "Validate IPv4 headers: "+stateLabel(*global.ValidateIPv4Headers))
	}
	if err := showSettings(out, lines); err != nil {
		return err
	}
	if config.VLANsUnavailable {
		_, err := fmt.Fprintln(out, "VLAN snooping configuration is unavailable.")
		return err
	}
	table := shellio.NewTable(out, "VLAN", "Snooping", "Version")
	table.Column(0, shellio.Number)
	table.Column(2, shellio.Number)
	for _, vlan := range config.VLANs {
		table.Row(strconv.Itoa(vlan.ID), stateLabel(vlan.Enabled), strconv.Itoa(vlan.Version))
	}
	return table.Flush()
}

func showMulticastGroups(out io.Writer, groups []switches.MulticastGroup) error {
	table := shellio.NewTable(out, "VLAN", "Multicast group", "Port")
	table.Column(0, shellio.Number)
	table.Column(2, shellio.Interface)
	for _, group := range groups {
		table.Row(strconv.Itoa(group.VLAN), group.Address, group.Port)
	}
	return table.Flush()
}

func showDHCPConfig(out io.Writer, config switches.DHCPSnoopingConfig) error {
	if _, err := fmt.Fprintf(out, "DHCP snooping: %s\nMAC verification: %s\n",
		stateLabel(config.Global.Enabled), stateLabel(config.Global.MACVerify)); err != nil {
		return err
	}
	vlans := shellio.NewTable(out, "VLAN", "Snooping")
	vlans.Column(0, shellio.Number)
	for _, vlan := range config.VLANs {
		vlans.Row(strconv.Itoa(vlan.ID), stateLabel(vlan.Enabled))
	}
	if err := vlans.Flush(); err != nil {
		return err
	}
	ports := shellio.NewTable(out, "Port", "DHCP trust")
	ports.Column(0, shellio.Interface)
	for _, port := range config.Ports {
		trust := "untrusted"
		if port.Trusted {
			trust = "trusted"
		}
		ports.Row(port.Port, trust)
	}
	return ports.Flush()
}

func showDHCPBindings(out io.Writer, bindings []switches.DHCPSnoopingBinding) error {
	table := shellio.NewTable(out, "VLAN", "Port", "MAC address", "IPv4 address")
	table.Column(0, shellio.Number)
	table.Column(1, shellio.Interface)
	table.Column(2, shellio.MACAddress)
	table.Column(3, shellio.IPAddress)
	for _, binding := range bindings {
		table.Row(strconv.Itoa(binding.VLAN), binding.Port, binding.MAC, binding.IP)
	}
	return table.Flush()
}
