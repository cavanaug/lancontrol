package switchcli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/cavanaug/lancontrol/internal/lanconfig"
	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
)

const runningConfigCommand = "show running-config"

// RunningConfigDomain binds the qualified wired configuration operations of
// an already-connected switch without opening another session.
func (s *LanConsole) RunningConfigDomain() lanconfig.Domain {
	if s == nil {
		return lanconfig.Domain{Kind: lanconfig.Switch}
	}
	return s.state.runningConfigDomain()
}

func (c *console) runningConfigDomain() lanconfig.Domain {
	domain := lanconfig.Domain{Kind: lanconfig.Switch}
	if c.device == nil || len(c.runningConfigReads()) == 0 {
		return domain
	}
	// The typed switch projection contains no credential fields or native
	// config blobs. Only this projection is eligible for sanitized display.
	domain.Show = func(ctx context.Context) (string, error) {
		config, err := c.readRunningConfig(ctx, c.runningConfigReads())
		if err != nil {
			return "", safeConfigCopyError(err, "could not read switch configuration")
		}
		var body strings.Builder
		if err := config.show(&body, "", ""); err != nil {
			return "", err
		}
		return strings.TrimSuffix(body.String(), "end\n"), nil
	}
	if c.device.ConfigDisplayOnly {
		return domain
	}
	domain.Export = func(ctx context.Context) (string, bool, error) {
		body, err := domain.Show(readsnapshot.Bypass(ctx))
		return body, false, err
	}
	domain.Preview = func(ctx context.Context, contents string) (lanconfig.Plan, error) {
		var report strings.Builder
		plan, err := c.previewConfigCopy(ctx, &report, contents, true, true)
		plan.Report = report.String()
		return plan, err
	}
	return domain
}

type configurationView struct {
	globals           []string
	afterInterfaces   []string
	vlans             []switches.VLAN
	ports             map[string]switches.Interface
	interfaceCommands map[string][]string
	managementPort    string
	managementAlias   string
}

type runningConfigRead func(context.Context, *configurationView) error

func runningConfigSource[S, T any](name string, service S, read func(S, context.Context) (T, error),
	add func(*configurationView, T),
) runningConfigRead {
	if any(service) == nil {
		return nil
	}
	return func(ctx context.Context, config *configurationView) error {
		data, err := read(service, ctx)
		if errors.Is(err, switches.ErrUnsupported) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		add(config, data)
		return nil
	}
}

func (c *console) runningConfigView() liveCommand {
	command := liveCommand{name: runningConfigCommand}
	reads := c.runningConfigReads()
	if len(reads) != 0 {
		command.run = func(ctx context.Context) error {
			config, err := c.readRunningConfig(ctx, reads)
			if err != nil {
				return fmt.Errorf("%s: %w", runningConfigCommand, err)
			}
			return config.show(c.out, runningConfigHeader(c.device.Identity()),
				"; see show vlan and show interfaces switchport")
		}
	}
	return command
}

func runningConfigHeader(id switches.Identity) string {
	var header strings.Builder
	for _, field := range []struct{ label, value string }{
		{"Vendor", id.Brand}, {"Model", id.Model}, {"Hardware", id.Hardware},
		{"Firmware", id.Firmware}, {"Bootloader", id.Boot},
	} {
		if field.value != "" {
			fmt.Fprintf(&header, "! %s: %s\n", field.label, sessionDisplayValue(field.value))
		}
	}
	header.WriteString("! Configuration commands use qualified EOS mappings.\n")
	header.WriteString("! Partial running configuration; settings without a qualified EOS mapping are omitted.\n")
	return header.String()
}

func (c *console) runningConfigReads() []runningConfigRead {
	s := c.device.Services
	lagMembership := runningConfigSource("link aggregation membership", s.LAG, switches.LAGReader.LinkAggregation, (*configurationView).addLAGMembership)
	if s.ConfiguredLAG != nil {
		lagMembership = runningConfigSource("link aggregation membership", s.ConfiguredLAG, switches.LAGMembershipReader.ConfiguredLAGs, (*configurationView).addLAGMembership)
	}
	webFixed := c.device.FirmwareLimitations&switches.FirmwareWebIdleTimeout != 0
	system, ntp, syslog, definitions := s.SystemInfoRead, s.NTPRead, s.SyslogRead, s.VLANDefinitionRead
	if s.RunningConfigRead != nil {
		system, ntp, syslog, definitions = nil, nil, nil, nil
	}
	reads := []runningConfigRead{
		runningConfigSource("system settings", system, switches.SystemInfoReader.SystemInfo, (*configurationView).addSystem),
		runningConfigSource("web management", s.ManagementWebRead, switches.ManagementWebReader.ManagementWeb, func(v *configurationView, cfg switches.ManagementWeb) {
			v.addManagementWeb(cfg, webFixed)
		}),
		runningConfigSource("management IPv4", s.ManagementIPv4Read, switches.ManagementIPv4Reader.ManagementIPv4, (*configurationView).addManagementIPv4),
		runningConfigSource("access VLANs", s.AccessVLANRead, switches.AccessVLANReader.AccessVLANs, (*configurationView).addAccessVLANs),
		runningConfigSource("trunk VLANs", s.TrunkVLANRead, switches.TrunkVLANReader.TrunkVLANs, (*configurationView).addTrunkVLANs),
		lagMembership,
		runningConfigSource("LLDP configuration", s.LLDPRead, switches.LLDPConfigReader.LLDPConfig, (*configurationView).addLLDP),
		runningConfigSource("time servers", ntp, switches.NTPReader.NTP, (*configurationView).addNTP),
		runningConfigSource("remote logging", syslog, switches.SyslogReader.Syslog, func(view *configurationView, cfg switches.SyslogConfig) {
			view.addSyslog(cfg, s.SyslogWrite != nil)
		}),
		runningConfigSource("monitor sessions", s.MirroringRead, switches.PortMirroringReader.PortMirroring, (*configurationView).addMirroring),
		runningPoEConfigSource(s),
		runningQoSConfigSource(s),
	}
	reads = append(reads, runningSpanningTreeConfigSources(s)...)
	reads = append(reads, runningSnoopingConfigSources(s)...)
	if s.Inventory != nil {
		reads = append(reads, runningConfigSource("VLAN and port inventory", s.Inventory, switches.InventoryReader.Inventory,
			(*configurationView).addInventory))
	} else {
		reads = append(reads, runningConfigSource("VLANs", s.VLAN, switches.VLANReader.VLANs, func(c *configurationView, vlans []switches.VLAN) { c.vlans = vlans }))
		if !s.StatusOperationalOnly {
			reads = append(reads, runningConfigSource("physical interface settings", s.Status, switches.StatusReader.PortStatus, (*configurationView).addPorts))
		}
	}
	reads = append(reads, runningConfigSource("interface descriptions", s.InterfaceDescRead,
		switches.InterfaceDescriptionReader.InterfaceDescriptions, (*configurationView).addPorts))
	reads = append(reads, runningConfigSource("configured VLAN names", definitions,
		switches.VLANDefinitionReader.VLANDefinitions, (*configurationView).addVLANDefinitions),
		runningConfigSource("running settings", s.RunningConfigRead, switches.RunningConfigReader.RunningConfigSettings, func(c *configurationView, cfg switches.RunningConfigSettings) {
			c.addSystem(cfg.System)
			c.addNTP(cfg.NTP)
			c.addSyslog(cfg.Syslog, s.SyslogWrite != nil)
			c.addVLANDefinitions(cfg.VLANs)
		}))
	return slices.DeleteFunc(reads, func(read runningConfigRead) bool { return read == nil })
}

func (c *configurationView) addVLANDefinitions(rows []switches.VLANDefinition) {
	for _, row := range rows {
		i := slices.IndexFunc(c.vlans, func(v switches.VLAN) bool { return v.ID == row.ID })
		if i < 0 {
			c.vlans = append(c.vlans, switches.VLAN{ID: row.ID, Name: row.Name})
		} else {
			c.vlans[i].Name = row.Name
		}
	}
}

func (c *console) readRunningConfig(ctx context.Context, reads []runningConfigRead) (configurationView, error) {
	var config configurationView
	attempt := readsnapshot.Ensure(ctx)
	err := c.retryExpiredRead(ctx, func() error {
		readCtx := attempt
		attempt = readsnapshot.Refresh(ctx)
		config = configurationView{ports: map[string]switches.Interface{}}
		for _, read := range reads {
			if err := read(readCtx, &config); err != nil {
				return err
			}
		}
		return ctx.Err()
	})
	return config, err
}

func (c *configurationView) addInventory(inventory switches.Inventory) {
	c.vlans = inventory.VLANs
	for _, port := range inventory.Interfaces {
		c.ports[port.Port] = port
	}
}

func (c *configurationView) addPorts(rows []switches.PortStatus) {
	for _, row := range rows {
		port := c.ports[row.Port]
		port.Port = row.Port
		if port.Description == nil {
			port.Description = row.Description
		}
		if port.Enabled == nil {
			port.Enabled = row.Enabled
		}
		c.ports[row.Port] = port
	}
}

func (c *configurationView) addSystem(info switches.SystemInfo) {
	if info.Settings != nil {
		settings := *info.Settings
		if settings.Name != nil && !eosNameToken(*settings.Name) {
			settings.Name = nil
		}
		c.globals = append(c.globals, systemSettingsLines(settings)...)
	}
}

func (c *configurationView) addManagementWeb(cfg switches.ManagementWeb, fixed bool) {
	if fixed {
		unit := "minutes"
		if cfg.IdleTimeoutMinutes == 1 {
			unit = "minute"
		}
		c.globals = append(c.globals, fmt.Sprintf("! Web management idle timeout is fixed at %d %s on this firmware; see show management web.", cfg.IdleTimeoutMinutes, unit))
		return
	}
	c.globals = append(c.globals, managementWebLines(cfg)...)
}

func eosNameToken(name string) bool {
	return name != "" && name == sessionDisplayValue(name) &&
		!strings.ContainsAny(name, `"\`) && !strings.ContainsFunc(name, unicode.IsSpace)
}

func (c *configurationView) addManagementIPv4(cfg switches.ManagementIPv4) {
	lines := managementIPv4Lines(&cfg)[1:]
	c.managementPort, c.managementAlias = managementIPv4Interface(&cfg), cfg.Interface
	hasAddressCommand := eosNameToken(c.managementPort) && slices.ContainsFunc(lines, func(line string) bool {
		return strings.HasPrefix(line, " ip address ")
	})
	if cfg.Mode != "" && c.managementPort != "" && !hasAddressCommand {
		c.globals = append(c.globals, fmt.Sprintf("! Management IPv4 mode: %s on %s",
			sessionDisplayValue(cfg.Mode), sessionDisplayValue(c.managementPort)))
	}
	for _, line := range lines {
		command, inInterface := strings.CutPrefix(line, " ")
		if !inInterface {
			// A static default route depends on the configured interface
			// address when replaying onto a device using DHCP.
			c.afterInterfaces = append(c.afterInterfaces, line)
		} else {
			c.addInterfaceCommands(c.managementPort, command)
		}
	}
}

func (c *configurationView) addLLDP(cfg switches.LLDPConfig) {
	c.globals = append(c.globals, snoopingToggle("lldp run", cfg.Enabled))
	if cfg.AdvertisementIntervalSeconds > 0 {
		c.globals = append(c.globals, fmt.Sprintf("lldp timer %d", cfg.AdvertisementIntervalSeconds))
	}
}

func (c *configurationView) addNTP(cfg switches.NTPConfig) {
	if cfg.Mode != "" {
		c.globals = append(c.globals, "! NTP client mode: "+sessionDisplayValue(cfg.Mode))
	}
	if cfg.PollIntervalSeconds > 0 {
		c.globals = append(c.globals, fmt.Sprintf("! NTP configured poll interval: %d seconds", cfg.PollIntervalSeconds))
	}
	c.globals = append(c.globals, ntpPeerLines(cfg.Servers, cfg.Mode == "unicast")...)
}

func (c *configurationView) addSyslog(cfg switches.SyslogConfig, writable bool) {
	if len(cfg.Destinations) == 0 {
		return
	}
	if !writable {
		c.globals = append(c.globals, "! Remote syslog settings are read-only on this profile; see show logging.")
		return
	}
	if len(cfg.Destinations) != 1 || cfg.Enabled == nil || !*cfg.Enabled {
		c.globals = append(c.globals, "! Remote syslog destination commands require one destination and enabled forwarding; see show logging.")
		return
	}
	dest := cfg.Destinations[0]
	if line := syslogHostLine(dest); line != "" {
		c.globals = append(c.globals, line)
		if dest.Severity != nil {
			c.globals = append(c.globals, "! Remote syslog severity is omitted; see show logging.")
		}
	} else {
		c.globals = append(c.globals, "! Remote syslog destination commands require an active UDP destination with a known port; see show logging.")
	}
}

func (c *configurationView) addMirroring(sessions []switches.MirrorSession) {
	for _, session := range sessions {
		if session.Enabled && !session.DestinationIngress && session.DestinationPort != "" &&
			len(session.RXSourcePorts)+len(session.TXSourcePorts) > 0 {
			c.globals = append(c.globals, mirrorSessionLines(session)...)
		}
	}
}

func showStartupConfig(out io.Writer, saved switches.StartupConfiguration) error {
	header := "! Partial startup configuration: qualified saved VLAN definitions only.\n"
	if saved.Slot != "" {
		header += "! Next boot slot: " + sessionDisplayValue(saved.Slot) + "\n"
	}
	return (configurationView{vlans: saved.VLANs}).show(out, header, "")
}

func (c configurationView) show(out io.Writer, header, vlanWarningHint string) error {
	var text strings.Builder
	text.WriteString(header)
	vlans := slices.SortedFunc(slices.Values(c.vlans), func(a, b switches.VLAN) int { return a.ID - b.ID })
	untagged := make(map[string][]int)
	for _, vlan := range vlans {
		for _, port := range vlan.Untagged {
			untagged[port] = append(untagged[port], vlan.ID)
		}
	}
	for _, port := range slices.Sorted(maps.Keys(untagged)) {
		vids := slices.Compact(untagged[port])
		if len(vids) > 1 {
			ids := make([]string, len(vids))
			for i, id := range vids {
				ids[i] = strconv.Itoa(id)
			}
			fmt.Fprintf(&text, "! WARNING: Port %s has multiple untagged VLANs (%s). Its VLAN settings can't be represented in EOS syntax%s.\n",
				sessionDisplayValue(port), strings.Join(ids, ", "), vlanWarningHint)
		}
	}
	text.WriteString("!\n")
	if len(c.globals) != 0 {
		text.WriteString(strings.Join(c.globals, "\n"))
		text.WriteString("\n!\n")
	}
	for _, vlan := range vlans {
		fmt.Fprintf(&text, "vlan %d\n", vlan.ID)
		if eosNameToken(vlan.Name) {
			fmt.Fprintf(&text, "   name %s\n", sessionDisplayValue(vlan.Name))
		}
		text.WriteString("!\n")
	}
	for _, name := range slices.Sorted(maps.Keys(c.ports)) {
		port := c.ports[name]
		if !eosNameToken(name) {
			fmt.Fprintf(&text, "! Interface %s is omitted because its identifier cannot be represented.\n", sessionDisplayValue(name))
			continue
		}
		if port.Description != nil && *port.Description != "" && interfaceDescriptionLine(*port.Description) == "" {
			fmt.Fprintf(&text, "! Interface %s description is omitted because its text cannot be represented.\n", name)
		}
		lines := c.interfaceSettings(name)
		if len(lines) == 0 {
			continue
		}
		fmt.Fprintf(&text, "interface %s\n", sessionDisplayValue(name))
		for _, line := range lines {
			fmt.Fprintf(&text, "   %s\n", line)
		}
		text.WriteString("!\n")
	}
	if len(c.afterInterfaces) != 0 {
		text.WriteString(strings.Join(c.afterInterfaces, "\n"))
		text.WriteString("\n!\n")
	}
	text.WriteString("end\n")
	_, err := io.WriteString(out, text.String())
	return err
}

func (c configurationView) interfaceSettings(name string) []string {
	var lines []string
	port := c.ports[name]
	if port.Description != nil {
		if line := interfaceDescriptionLine(*port.Description); line != "" {
			lines = append(lines, line)
		}
	}
	if port.Enabled != nil {
		lines = append(lines, snoopingToggle("shutdown", !*port.Enabled))
	}
	return append(lines, c.interfaceCommands[name]...)
}

func interfaceDescriptionLine(description string) string {
	if description != "" && description == sessionDisplayValue(description) &&
		description == strings.TrimLeftFunc(description, unicode.IsSpace) {
		return "description " + description
	}
	return ""
}
