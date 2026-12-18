package switchcli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/cavanaug/switchctl/internal/shellio"
	"github.com/cavanaug/switchctl/internal/switches"
)

func parseSystemCommand(words []string) (switches.Mutation, bool, error) {
	var request switches.Mutation
	if len(words) == 0 {
		return request, false, nil
	}
	no := strings.EqualFold(words[0], "no")
	if no {
		words = words[1:]
	}
	intent := &switches.SystemSettingsIntent{}
	switch {
	case len(words) > 0 && strings.EqualFold(words[0], "hostname"):
		if no && len(words) == 1 {
			intent.Name = new("")
		} else if !no && len(words) == 2 && words[1] != "" {
			intent.Name = &words[1]
		} else {
			return request, true, errors.New("use hostname NAME or no hostname")
		}
	case len(words) >= 2 && strings.EqualFold(words[0], "snmp-server"):
		if !strings.EqualFold(words[1], "location") && !strings.EqualFold(words[1], "contact") {
			return request, false, nil
		}
		if no != (len(words) == 2) {
			return request, true, errors.New("use snmp-server {contact|location} TEXT or no snmp-server {contact|location}")
		}
		value := strings.Join(words[2:], " ")
		if strings.EqualFold(words[1], "location") {
			intent.Location = &value
		} else {
			intent.Contact = &value
		}
	default:
		return request, false, nil
	}
	request = switches.Mutation{Resource: "system_settings", Action: "update", SystemSettings: intent}
	return request, true, intent.Validate()
}

func (c *console) configureSystem(ctx context.Context, words []string) (bool, error) {
	request, handled, err := parseSystemCommand(words)
	if !handled || err != nil {
		return handled, err
	}
	if c.configMode != "" && c.configMode != "config" {
		return true, errors.New("select global configuration mode for system settings")
	}
	patch := request.SystemSettings
	writer, reader := c.device.SystemSettingsWrite, c.device.SystemInfoRead
	if writer == nil || reader == nil || patch.Fields()&^writer.WritableSystemSettings() != 0 {
		return true, c.unsupported("requested system settings")
	}
	if draft, ok := c.plan.(*settingsDraft); ok && draft.request.SystemSettings != nil {
		intent := draft.request.SystemSettings
		if patch.Fields()&^intent.Expected.Fields() != 0 {
			return true, fmt.Errorf("%w: requested system settings were not reported", switches.ErrConflict)
		}
		intent.SystemSettings = patch.Overlay(intent.SystemSettings)
		return true, nil
	}
	if c.pending() {
		return true, errors.New("finish the pending change before editing system settings")
	}
	err = c.retryExpiredRead(ctx, func() error {
		info, err := reader.SystemInfo(ctx)
		if err != nil {
			return err
		}
		if info.Settings == nil || patch.Fields()&^info.Settings.Fields() != 0 {
			return fmt.Errorf("%w: requested system settings were not reported", switches.ErrConflict)
		}
		patch.Expected = info.Settings
		c.plan = candidateSettings(c.device, request, *info.Settings, func(before switches.SystemSettings) switches.SystemSettings {
			return patch.Overlay(before)
		}, systemSettingsLines)
		c.stagedTarget = ""
		return nil
	})
	return true, err
}

func systemSettingsLines(config switches.SystemSettings) []string {
	var lines []string
	for _, field := range []struct {
		command string
		value   *string
	}{
		{"hostname", config.Name},
		{"snmp-server location", config.Location},
		{"snmp-server contact", config.Contact},
	} {
		if field.value == nil {
			continue
		}
		if *field.value == "" {
			lines = append(lines, "no "+field.command)
		} else {
			lines = append(lines, field.command+" "+sessionDisplayValue(*field.value))
		}
	}
	return lines
}

func showSystemInfo(out io.Writer, id switches.Identity, info switches.SystemInfo, inventoryOnly bool) error {
	table := shellio.NewTable(out, "System", "Value")
	if info.ProductName == id.Model {
		info.ProductName = ""
	}
	for _, field := range []struct{ name, value string }{
		{"Manufacturer", id.Brand}, {"Model", id.Model}, {"Product name", info.ProductName},
		{"Hardware", id.Hardware}, {"Serial number", info.SerialNumber}, {"Base MAC", info.BaseMAC},
	} {
		if field.value != "" && field.value != "not reported" {
			table.Row(field.name, field.value)
		}
	}
	if inventoryOnly {
		return table.Flush()
	}
	for _, field := range []struct{ name, value string }{
		{"Firmware", id.Firmware}, {"Bootloader", id.Boot}, {"System object ID", info.ObjectID},
		{"System description", info.Description}, {"Management protocol version", info.ProtocolVersion},
	} {
		if field.value != "" {
			table.Row(field.name, field.value)
		}
	}
	if info.UptimeSeconds != nil {
		table.Row("Uptime", formatUptime(*info.UptimeSeconds))
	}
	for _, field := range []struct {
		name  string
		value *uint64
	}{
		{"Total memory (bytes)", info.TotalMemoryBytes}, {"Free memory (bytes)", info.FreeMemoryBytes},
		{"Available memory (bytes)", info.AvailableMemoryBytes},
	} {
		if field.value != nil {
			table.Row(field.name, fmt.Sprint(*field.value))
		}
	}
	if info.CPUUtilizationPercent != nil {
		table.Row("CPU utilization", fmt.Sprintf("%g%%", *info.CPUUtilizationPercent))
	}
	if settings := info.Settings; settings != nil {
		for _, field := range []struct {
			name  string
			value *string
		}{{"System name", settings.Name}, {"System location", settings.Location}, {"System contact", settings.Contact}} {
			if field.value != nil {
				table.Row(field.name, *field.value)
			}
		}
	}
	return table.Flush()
}

func formatUptime(total uint64) string {
	days, hours := total/86400, total/3600%24
	minutes, seconds := total/60%60, total%60
	switch {
	case days > 0:
		return fmt.Sprintf("%dd %dh %dm %ds", days, hours, minutes, seconds)
	case hours > 0:
		return fmt.Sprintf("%dh %dm %ds", hours, minutes, seconds)
	case minutes > 0:
		return fmt.Sprintf("%dm %ds", minutes, seconds)
	default:
		return fmt.Sprintf("%ds", seconds)
	}
}

func showManagementIPv6(out io.Writer, config switches.ManagementIPv6) error {
	table := shellio.NewTable(out, "Interface", "IPv6 address", "Origin")
	table.Column(0, shellio.Interface)
	table.Column(1, shellio.IPAddress)
	for _, address := range config.Addresses {
		table.Row(address.Interface, address.Address, address.Origin)
	}
	if len(config.Addresses) == 0 {
		if _, err := fmt.Fprintln(out, "No management IPv6 addresses reported."); err != nil {
			return err
		}
	} else if err := table.Flush(); err != nil {
		return err
	}
	for _, gateway := range []struct{ label, address string }{
		{"Configured IPv6 gateway", config.ConfiguredGateway}, {"Effective IPv6 gateway", config.EffectiveGateway},
	} {
		if gateway.address != "" {
			if _, err := fmt.Fprintf(out, "%s: %s\n", gateway.label, gateway.address); err != nil {
				return err
			}
		}
	}
	return nil
}
