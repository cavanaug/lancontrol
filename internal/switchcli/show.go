package switchcli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/shellio"
	"github.com/cavanaug/lancontrol/internal/switches"
)

type liveCommand struct {
	name, alias string
	run         func(context.Context) error
}

func (entry liveCommand) capabilityLabel() string {
	if entry.alias == "show vlan brief" {
		return entry.name + " [brief]"
	}
	return entry.name
}

func bindRead[S, T any](c *console, name string, service S,
	read func(S, context.Context) (T, error), show func(io.Writer, T) error,
) liveCommand {
	entry := liveCommand{name: name}
	if any(service) != nil {
		entry.run = func(ctx context.Context) error {
			var data T
			attempt := readsnapshot.Ensure(ctx)
			err := c.retryExpiredRead(ctx, func() error {
				var err error
				data, err = read(service, attempt)
				attempt = readsnapshot.Refresh(ctx)
				return err
			})
			if err != nil {
				return err
			}
			return show(c.out, data)
		}
	}
	return entry
}

type capabilityItem struct {
	name      string
	available bool
}

const (
	showNTPCommand       = "show ntp"
	showNTPStatusCommand = "show ntp status"
	ntpSessionCapability = "[no] ntp server HOST (configure session)"
	saveCapability       = "write memory --apply"
	rebootCapability     = "reload --apply"
	installCapability    = "install source SOURCE [destination image:] [now] reload"
	ipv4WriteCapability  = "Apply management IPv4 changes"
	cableTestCapability  = cableTestCommand + " PORT --apply"
)

type commandGroup struct {
	title    string
	commands []liveCommand
	features []capabilityItem
}

func (c *console) commandGroups() []commandGroup {
	s := c.device.Services
	var systemFields switches.SystemSetting
	if s.SystemSettingsWrite != nil {
		systemFields = s.SystemSettingsWrite.WritableSystemSettings()
	}
	version := liveCommand{name: "show version", run: func(context.Context) error {
		id := c.device.Identity()
		_, err := fmt.Fprintf(c.out, "Model: %s\nHardware: %s\nFirmware: %s\nDriver: %s\n",
			id.Model, id.Hardware, id.Firmware, c.device.Family)
		if err == nil && id.Boot != "" {
			_, err = fmt.Fprintf(c.out, "Bootloader: %s\n", id.Boot)
		}
		if err == nil && c.device.Draft {
			_, err = fmt.Fprintln(c.out, "Qualification: draft")
		}
		return err
	}}
	vlan := bindRead(c, "show vlan", s.VLAN, switches.VLANReader.VLANs, showVLANs)
	if s.VLAN == nil && s.VLANSummaryRead != nil {
		vlan = bindRead(c, "show vlan", s.VLANSummaryRead, switches.VLANSummaryReader.VLANSummaries, showVLANSummary)
	}
	vlan.alias = "show vlan brief"
	switchport := bindRead(c, "show interfaces switchport", s.PortVLAN, switches.PortVLANReader.PortVLANs, showPortVLANs)
	if s.PortVLAN == nil && s.VLANPolicyRead != nil {
		switchport = bindRead(c, "show interfaces switchport", s.VLANPolicyRead, switches.VLANPolicyReader.VLANPolicy, showVLANPolicy)
	}
	lldp := bindRead(c, "show lldp neighbors", s.LLDP, switches.LLDPReader.LLDPNeighbors, showNeighbors)
	lldp.alias = "show lldp"
	lag := bindRead(c, "show port-channel dense", s.LAG, switches.LAGReader.LinkAggregation, showLAG)
	lag.alias = "show etherchannel summary"
	const descriptions = "show interfaces description"
	description := bindRead(c, descriptions, s.Status, switches.StatusReader.PortStatus, showPortDescriptions)
	if s.InterfaceDescRead != nil {
		description = bindRead(c, descriptions, s.InterfaceDescRead, switches.InterfaceDescriptionReader.InterfaceDescriptions, showPortDescriptions)
	}
	const status = "show interfaces status"
	interfaceStatus := liveCommand{name: status}
	if s.Status != nil || s.LAG != nil {
		interfaceStatus = bindRead(c, status, c, (*console).interfaceStatus, showPortStatus)
	}
	var discards switches.CounterReader
	if s.CounterDiscards {
		discards = s.TrafficCounters
	}
	return []commandGroup{
		{
			title: "Ports & VLANs",
			commands: []liveCommand{
				c.frontPanelCommand(), c.frontPanelPoECommand(), vlan, c.frontPanelVLANCommand(false), c.frontPanelVLANCommand(true),
				c.frontPanelLAGCommand(),
				interfaceStatus,
				description,
				switchport,
				bindRead(c, "show mac address-table", s.MAC, switches.MACReader.MACTable, showMAC),
				bindRead(c, "show jumbo-frames", s.JumboFrames, switches.JumboFrameReader.JumboFrames, showJumboFrames),
			},
			features: []capabilityItem{
				{"Configure VLANs", s.VLANEdit != nil},
				{"Enable/disable 802.1Q (one-shot command or API)", s.VLANModeWrite != nil},
				{"Configure port VLAN settings", s.PortEdit != nil},
				{accessVLANCommand, s.AccessVLANChangeSet != nil && c.device.WriteCapabilityError == nil},
				{"Stage and force management uplink descriptions", s.PortDescriptionForce},
				{"Configure logical interface descriptions", s.LogicalDescEdit != nil},
				{"Enable/disable port isolation", s.PortIsolationWrite},
			},
		},
		{
			title: "Topology",
			commands: []liveCommand{
				lag,
				bindRead(c, "show port-channel configuration", s.LAGConfigRead, switches.LinkAggregationConfigReader.LinkAggregationConfig, showLAGConfig),
				lldp,
				bindRead(c, "show lldp neighbors detail", s.LLDP, switches.LLDPReader.LLDPNeighbors, showNeighborDetails),
				bindRead(c, "show lldp local-info", s.LLDPLocal, switches.LLDPLocalReader.LLDPLocal, showLLDPLocal),
				bindRead(c, "show lldp configuration", s.LLDPRead, switches.LLDPConfigReader.LLDPConfig, showLLDPConfig),
				bindRead(c, "show spanning-tree", s.STP, switches.STPReader.SpanningTree, showSTP),
				bindRead(c, "show spanning-tree configuration", s.RSTPConfigRead, switches.RSTPReader.RSTPConfig, showRSTPConfig),
				bindRead(c, "show spanning-tree ports configuration", s.RSTPPortRead, switches.RSTPPortReader.RSTPPorts, showRSTPPorts),
				bindRead(c, "show spanning-tree bpdu-passthrough", s.BPDUPassthroughRead, switches.BPDUPassthroughReader.BPDUPassthrough, showBPDUPassthrough),
				bindRead(c, "show spanning-tree mst configuration", s.MSTPRead, switches.MSTPReader.MSTP, showMSTP),
				bindRead(c, "show loop-protection", s.Loop, switches.LoopReader.LoopProtection, showLoop),
				bindRead(c, "show loop-protection configuration", s.LoopConfigRead, switches.LoopDetectionReader.LoopDetectionConfig, showLoopDetection),
				bindRead(c, "show loop-protection interfaces", s.LoopPortsRead, switches.LoopDetectionPortsReader.LoopDetectionPorts, showLoopPorts),
			},
			features: []capabilityItem{
				{"Configure port channels", s.LAGConfigWrite != nil},
				{"Configure global LACP settings", s.LACPWrite != nil},
				{"Configure per-port LACP settings", s.LACPPortWrite != nil},
				{"Configure global LLDP settings", s.LLDPWrite != nil},
				{"Enable/disable RSTP", s.RSTPConfigWrite != nil},
				{"Configure RSTP bridge priority and timers", s.RSTPBridgeWrite},
				{"Switch between RSTP and MSTP", s.RSTPProtocolWrite},
				{"Enable/disable MSTP", s.RSTPProtocolWrite},
				{"Configure per-port RSTP settings", s.RSTPPortWrite != nil},
				{"Enable/disable BPDU passthrough", s.BPDUPassthroughRead != nil && s.BPDUPassthroughWrite != nil},
				{"Configure the MSTP region", s.MSTPRegionWrite != nil},
				{"Configure MSTP instances", s.MSTPInstanceWrite != nil},
				{"Enable/disable global loop detection", s.LoopConfigWrite != nil && !s.LoopModeWrite},
				{"Configure global loop-protection mode", s.LoopModeWrite},
			},
		},
		{
			title: "Multicast & Security",
			commands: []liveCommand{
				bindRead(c, "show ip igmp snooping", s.IGMP, switches.IGMPReader.IGMPSnooping, showIGMP),
				bindRead(c, "show ip igmp snooping configuration", s.IGMPConfigRead, switches.IGMPConfigReader.IGMPConfig,
					func(out io.Writer, cfg switches.MulticastSnoopingConfig) error {
						return showMulticastConfig(out, "IGMP", cfg)
					}),
				bindRead(c, "show ip igmp snooping groups", s.IGMPGroupsRead, switches.IGMPGroupsReader.IGMPGroups, showMulticastGroups),
				bindRead(c, "show ip igmp snooping fast-leave", s.IGMPFastLeaveRead, switches.IGMPFastLeaveReader.IGMPFastLeave, showFastLeave),
				bindRead(c, "show mld snooping", s.MLDConfigRead, switches.MLDConfigReader.MLDConfig,
					func(out io.Writer, cfg switches.MulticastSnoopingConfig) error {
						return showMulticastConfig(out, "MLD", cfg)
					}),
				bindRead(c, "show mld snooping groups", s.MLDGroupsRead, switches.MLDGroupsReader.MLDGroups, showMulticastGroups),
				bindRead(c, "show mld snooping fast-leave", s.MLDFastLeaveRead, switches.MLDFastLeaveReader.MLDFastLeave, showFastLeave),
				bindRead(c, "show ip dhcp snooping", s.DHCPConfigRead, switches.DHCPSnoopingConfigReader.DHCPSnoopingConfig, showDHCPConfig),
				bindRead(c, "show ip dhcp snooping binding", s.DHCPBindingsRead, switches.DHCPSnoopingBindingsReader.DHCPSnoopingBindings, showDHCPBindings),
				bindRead(c, "show ip arp inspection", s.DAIRead, switches.DAIReader.DAI, showDAI),
			},
			features: []capabilityItem{
				{"Enable/disable global IGMP snooping", s.IGMPConfigWrite != nil},
				{"Configure per-VLAN IGMP snooping", s.IGMPVLANWrite},
				{"Enable/disable per-port IGMP fast leave", s.IGMPFastLeaveWrite != nil},
				{"Configure MLD snooping", s.MLDConfigWrite != nil},
				{"Enable/disable per-port MLD fast leave", s.MLDFastLeaveWrite != nil},
				{"Configure DHCP snooping", s.DHCPConfigWrite != nil},
				{"Configure Dynamic ARP Inspection", s.DAIWrite != nil},
			},
		},
		{
			title: "Monitoring, QoS & Power",
			commands: []liveCommand{
				bindRead(c, "show interfaces counters", s.Counters, switches.CounterReader.PortCounters, showPortCounters),
				bindRead(c, "show interfaces counters errors", s.Counters, switches.CounterReader.PortCounters, showPortErrors),
				bindRead(c, "show interfaces counters discards", discards, switches.CounterReader.PortCounters,
					func(out io.Writer, ports []switches.PortCounters) error {
						return showCounterPair(out, ports, "discards", func(d switches.TrafficDirection) *uint32 { return d.Discards })
					}),
				bindRead(c, "show monitor session", s.MirroringRead, switches.PortMirroringReader.PortMirroring, showMirrorSessions),
				bindRead(c, "show storm-control", s.StormControlRead, switches.StormControlReader.StormControl, showStormControl),
				bindRead(c, "show qos configuration", s.QoSGlobalRead, switches.QoSGlobalReader.QoSGlobal, showQoSGlobal),
				bindRead(c, "show qos interfaces", s.PortQoSRead, switches.PortQoSReader.PortQoS, showPortQoS),
				bindRead(c, "show poe", s.PoERead, switches.PoEReader.PoE, showPoEPorts),
			},
			features: []capabilityItem{
				{cableTestCapability, s.CableTest != nil},
				{"Configure mirror sessions", s.MirroringWrite != nil},
				{"Configure storm control", s.StormControlWrite != nil},
				{"Configure global QoS settings", s.QoSGlobalWrite != nil},
				{"Configure per-port CoS", s.PortQoSWrite != nil},
				{"Configure per-port PoE settings", s.PoEWrite != nil},
			},
		},
		{
			title: "Management",
			commands: append([]liveCommand{
				version,
				c.runningConfigView(),
				bindRead(c, "show startup-config", s.StartupConfigRead, switches.StartupConfigReader.StartupConfig, showStartupConfig),
				bindRead(c, "show system", s.SystemInfoRead, switches.SystemInfoReader.SystemInfo,
					func(out io.Writer, info switches.SystemInfo) error {
						return showSystemInfo(out, c.device.Identity(), info, false)
					}),
				bindRead(c, "show inventory", s.SystemInfoRead, switches.SystemInfoReader.SystemInfo,
					func(out io.Writer, info switches.SystemInfo) error {
						return showSystemInfo(out, c.device.Identity(), info, true)
					}),
				bindRead(c, "show snmp", s.SNMPRead, switches.SNMPReader.SNMPConfig, showSNMPConfig),
				bindRead(c, showNTPCommand, s.NTPRead, switches.NTPReader.NTP, showNTP),
				bindRead(c, showNTPStatusCommand, s.NTPRead, switches.NTPReader.NTP, showNTPStatus),
				bindRead(c, "show logging", s.SyslogRead, switches.SyslogReader.Syslog, showSyslog),
				bindRead(c, "show boot-config", s.FirmwareBootRead, switches.FirmwareBootReader.FirmwareBoot, showFirmwareBoot),
				bindRead(c, "show configuration slots", s.ConfigBootRead, switches.ConfigurationBootReader.ConfigurationBoot, showConfigurationBoot),
				bindRead(c, "show ip interface", s.ManagementIPv4Read, switches.ManagementIPv4Reader.ManagementIPv4, showManagementIPv4),
				bindRead(c, "show ipv6 interface", s.ManagementIPv6Read, switches.ManagementIPv6Reader.ManagementIPv6, showManagementIPv6),
				bindRead(c, showManagementWebCommand, s.ManagementWebRead, switches.ManagementWebReader.ManagementWeb, showManagementWeb),
			}, c.imageCommands()...),
			features: []capabilityItem{
				{"Configure system name", systemFields&switches.SystemName != 0},
				{"Configure system location", systemFields&switches.SystemLocation != 0},
				{"Configure system contact", systemFields&switches.SystemContact != 0},
				{webIdleTimeoutCapability, s.ManagementWebWrite != nil},
				{"Provision a read-only SNMPv3 account", s.SNMPWrite != nil},
				{"[no] logging host HOST", s.SyslogWrite != nil},
				{ntpSessionCapability, s.NTPWrite != nil},
				{"boot system {image1:|image2:}", s.FirmwareBootWrite != nil},
				{"boot startup-config {config1:|config2:} (lanctl extension)", s.ConfigBootWrite != nil},
				{saveCapability, s.StartupSave != nil},
				{rebootCapability, s.Reboot != nil},
				{installCapability, s.FirmwareUpgrade != nil},
				{"Preview management IPv4 changes", s.ManagementIPv4Plan != nil},
				{ipv4WriteCapability, s.ManagementIPv4Write != nil},
				{"export config PATH", s.Backup != nil},
				{copyRunningConfigCommand, (s.ChangeSet != nil || s.AccessVLANChangeSet != nil) && c.device.WriteCapabilityError == nil},
				{"configure session [NAME]", c.canConfigure()},
				{"show session-config diffs", true},
			},
		},
	}
}

func showJumboFrames(out io.Writer, config switches.JumboFrameConfig) error {
	_, err := fmt.Fprintf(out, "Switch-wide Ethernet frame limit: %d bytes\n", config.FrameSizeBytes)
	return err
}

func showNeighbors(out io.Writer, neighbors []switches.Neighbor) error {
	table := shellio.NewTable(out, "Local port", "Remote system", "Remote port", "Chassis ID")
	table.Column(2, shellio.MACAddress)
	table.Column(3, shellio.MACAddress)
	for _, neighbor := range neighbors {
		table.Row(neighbor.LocalPort, neighbor.SystemName, neighbor.RemotePort, neighbor.ChassisID)
	}
	return table.Flush()
}

func (c *console) unsupported(command string) error {
	id := c.device.Identity()
	if c.device.FirmwareLimitations&nativeCapability[command] != 0 {
		return fmt.Errorf("FW_Unsupported: %s is not supported by %s %s / %s firmware", command, id.Model, id.Hardware, id.Firmware)
	}
	if _, implemented := capabilityIntroduction(id, command); implemented {
		return fmt.Errorf("%s is not enabled on this connection to %s %s / %s", command, id.Model, id.Hardware, id.Firmware)
	}
	return fmt.Errorf("Unavailable: Lancontrol has not implemented %s for %s %s / %s", command, id.Model, id.Hardware, id.Firmware)
}

func (c *console) showCapabilities(includeProfile, all bool) error {
	return c.showCapabilitiesNamed(includeProfile, all, func(name string) string { return name })
}

func (c *console) showCapabilitiesNamed(includeProfile, all bool, label func(string) string) error {
	if includeProfile {
		id := c.device.Identity()
		if _, err := fmt.Fprintf(c.out, "%s %s — hardware %s / firmware %s — %s\n\n",
			id.Brand, id.Model, id.Hardware, id.Firmware, c.device.Family); err != nil {
			return err
		}
	}
	groups := c.commandGroups()
	if c.configuring {
		session := commandGroup{title: "Current Session"}
		for _, command := range c.configurationCommands() {
			session.features = append(session.features, capabilityItem{command, true})
		}
		groups = append(groups, session)
	}
	const availability = "Availability"
	statusWidth := len("FW_Unsupported")
	nameWidth := 57
	for _, group := range groups {
		nameWidth = max(nameWidth, len(group.title))
		for _, entry := range group.commands {
			nameWidth = max(nameWidth, len(label(entry.capabilityLabel())))
			if all {
				statusWidth = max(statusWidth, len(c.capabilityStatus(entry.capabilityLabel(), entry.run != nil)))
			}
		}
		for _, feature := range group.features {
			nameWidth = max(nameWidth, len(label(feature.name)))
			if all {
				statusWidth = max(statusWidth, len(c.capabilityStatus(feature.name, feature.available)))
			}
		}
	}
	widths := []int{nameWidth, statusWidth}
	if !all {
		// Fold the status column, including its separator and padding,
		// into the single column so the short view has the same frame.
		widths = []int{nameWidth + statusWidth + 3}
	}
	wroteGroup := false
	for _, group := range groups {
		var rows [][]string
		add := func(name string, available bool) {
			switch {
			case !all && available && !(c.configuring && operationalOnlyCapability(name)):
				rows = append(rows, []string{label(name)})
			case all:
				rows = append(rows, []string{label(name), c.capabilityStatus(name, available)})
			}
		}
		for _, entry := range group.commands {
			add(entry.capabilityLabel(), entry.run != nil)
		}
		for _, feature := range group.features {
			add(feature.name, feature.available)
		}
		if len(rows) == 0 {
			continue
		}
		if wroteGroup {
			if _, err := fmt.Fprintln(c.out); err != nil {
				return err
			}
		}
		headers := []string{group.title}
		if all {
			headers = append(headers, availability)
		}
		table := shellio.NewTableWithWidths(c.out, widths, headers...)
		for _, row := range rows {
			table.Row(row...)
		}
		if err := table.Flush(); err != nil {
			return err
		}
		wroteGroup = true
	}
	if !all {
		_, err := fmt.Fprintln(c.out, "\nUse show capabilities all to see the status of all capabilities.")
		return err
	}
	return nil
}

func showVLANs(out io.Writer, vlans []switches.VLAN) error {
	rows := make([]switches.VLANSummary, 0, len(vlans))
	for _, vlan := range vlans {
		rows = append(rows, switches.VLANSummary{ID: vlan.ID, Name: vlan.Name, Ports: slices.Concat(vlan.Tagged, vlan.Untagged)})
	}
	return showVLANSummary(out, rows)
}

func showVLANSummary(out io.Writer, vlans []switches.VLANSummary) error {
	headers := []string{"VLAN", "Name", "Status", "Ports"}
	showTagging := slices.ContainsFunc(vlans, func(v switches.VLANSummary) bool { return v.Tagging != "" })
	if showTagging {
		headers = append(headers, "Tagging")
	}
	table := shellio.NewTable(out, headers...)
	table.Column(0, shellio.Number)
	vlans = slices.Clone(vlans)
	slices.SortStableFunc(vlans, func(a, b switches.VLANSummary) int { return a.ID - b.ID })
	for _, vlan := range vlans {
		ports := slices.Clone(vlan.Ports)
		slices.SortFunc(ports, comparePanelIDs)
		status := vlan.Status
		if status == "" {
			status = "-"
		}
		cells := []string{strconv.Itoa(vlan.ID), vlan.Name, status, strings.Join(slices.Compact(ports), ", ")}
		if showTagging {
			cells = append(cells, vlan.Tagging)
		}
		table.Row(cells...)
	}
	return table.Flush()
}

func showPortVLANs(out io.Writer, ports []switches.PortVLAN) error {
	headers := []string{"Port", "PVID", "Accepted frames"}
	showIsolation := slices.ContainsFunc(ports, func(port switches.PortVLAN) bool { return port.Isolated != nil })
	if showIsolation {
		headers = append(headers, "Isolated")
	}
	table := shellio.NewTable(out, headers...)
	table.Column(1, shellio.Number)
	for _, port := range ports {
		pvid := "-"
		if port.PVID != 0 {
			pvid = strconv.Itoa(port.PVID)
		}
		cells := []string{port.Port, pvid, port.Admission}
		if showIsolation {
			isolated := ""
			if port.Isolated != nil {
				isolated = strconv.FormatBool(*port.Isolated)
			}
			cells = append(cells, isolated)
		}
		table.Row(cells...)
	}
	return table.Flush()
}

func (c *console) interfaceStatus(ctx context.Context) ([]switches.PortStatus, error) {
	s := c.device.Services
	var ports []switches.PortStatus
	if s.Status != nil {
		var err error
		ports, err = s.Status.PortStatus(ctx)
		if err != nil {
			return nil, err
		}
	}
	if s.LAG == nil {
		return ports, nil
	}
	groups, err := s.LAG.LinkAggregation(ctx)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if errors.Is(err, switches.ErrSessionExpired) || (err != nil && s.Status == nil) {
		return nil, err
	}
	if err != nil || len(groups) == 0 {
		return ports, nil
	}
	byPort := make(map[string]switches.PortStatus)
	if s.InterfaceDescRead != nil {
		rows, err := s.InterfaceDescRead.InterfaceDescriptions(ctx)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(err, switches.ErrSessionExpired) {
			return nil, err
		}
		if err == nil {
			for _, row := range rows {
				byPort[row.Port] = row
			}
		}
	}
	shown := make(map[string]bool, len(ports)+len(groups))
	for _, port := range ports {
		shown[port.Port] = true
	}
	logical := make([]switches.PortStatus, 0, len(groups))
	for _, group := range groups {
		port := group.LogicalPort
		if port == "" {
			port = group.ID
			if _, err := strconv.ParseUint(port, 10, 64); err == nil {
				// Numeric group IDs share a namespace with physical port numbers.
				port = "Po" + port
			}
		}
		if port == "" || len(group.Members) == 0 || shown[port] {
			continue
		}
		row := byPort[port]
		row.Port = port
		logical = append(logical, row)
		shown[port] = true
	}
	return slices.Concat(ports, logical), nil
}

func showPortStatus(out io.Writer, ports []switches.PortStatus) error {
	table := shellio.NewTable(out, "Port", "Admin", "Link", "Speed/Duplex", "Negotiated", "Flow control", "Active flow control")
	table.Column(2, shellio.LinkState)
	for _, port := range ports {
		table.Row(port.Port, port.Admin, portLinkLabel(port.LinkUp), port.Speed, port.Negotiated, port.FlowControl, port.ActiveFlow)
		markPortAdmin(table, port.Admin)
	}
	return table.Flush()
}

func showPortDescriptions(out io.Writer, ports []switches.PortStatus) error {
	table := shellio.NewTable(out, "Port", "Admin", "Link", "Description")
	table.Column(2, shellio.LinkState)
	for _, port := range ports {
		description := ""
		if port.Description != nil {
			description = *port.Description
		}
		table.Row(port.Port, port.Admin, portLinkLabel(port.LinkUp), description)
		markPortAdmin(table, port.Admin)
	}
	return table.Flush()
}

func markPortAdmin(table *shellio.Table, admin string) {
	switch strings.ToLower(admin) {
	case "disabled":
		table.MarkCell(1, shellio.Muted)
	case "err-disabled":
		table.MarkCell(0, shellio.Fault)
		table.MarkCell(1, shellio.Fault)
	}
}

func portLinkLabel(up *bool) string {
	if up == nil {
		return ""
	}
	if *up {
		return "up"
	}
	return "down"
}

func showPortCounters(out io.Writer, ports []switches.PortCounters) error {
	table := shellio.NewTable(out, "Port", "Link", "TX good packets", "TX bad packets", "RX good packets", "RX bad packets")
	table.Column(1, shellio.LinkState)
	table.Column(2, shellio.Number)
	table.Column(3, shellio.Number)
	table.Column(4, shellio.Number)
	table.Column(5, shellio.Number)
	for _, port := range ports {
		table.Row(port.Port, port.Link,
			strconv.FormatUint(port.TXGood, 10), strconv.FormatUint(port.TXBad, 10),
			strconv.FormatUint(port.RXGood, 10), strconv.FormatUint(port.RXBad, 10))
	}
	if err := table.Flush(); err != nil {
		return err
	}
	hasPackets := func(d switches.TrafficDirection) bool {
		return d.Octets != nil || d.HCOctets != nil || d.Unicast != nil || d.NonUnicast != nil ||
			d.Multicast != nil || d.Broadcast != nil
	}
	if !slices.ContainsFunc(ports, func(port switches.PortCounters) bool {
		return port.Traffic != nil && (hasPackets(port.Traffic.In) || hasPackets(port.Traffic.Out))
	}) {
		return nil
	}
	if _, err := fmt.Fprintln(out); err != nil {
		return err
	}
	details := shellio.NewTable(out, "Port", "Direction", "Octets (32-bit)", "Octets (64-bit)",
		"Unicast packets", "Non-unicast packets", "Multicast packets", "Broadcast packets")
	for column := 2; column < 8; column++ {
		details.Column(column, shellio.Number)
	}
	for _, port := range ports {
		if port.Traffic == nil {
			continue
		}
		for _, direction := range []struct {
			name string
			data switches.TrafficDirection
		}{{"In", port.Traffic.In}, {"Out", port.Traffic.Out}} {
			data := direction.data
			details.Row(port.Port, direction.name, formatCounter(data.Octets), formatCounter(data.HCOctets),
				formatCounter(data.Unicast), formatCounter(data.NonUnicast), formatCounter(data.Multicast), formatCounter(data.Broadcast))
		}
	}
	return details.Flush()
}

func showPortErrors(out io.Writer, ports []switches.PortCounters) error {
	if slices.ContainsFunc(ports, func(port switches.PortCounters) bool {
		return port.Traffic != nil && (port.Traffic.In.Errors != nil || port.Traffic.Out.Errors != nil)
	}) {
		return showCounterPair(out, ports, "errors", func(d switches.TrafficDirection) *uint32 { return d.Errors })
	}
	table := shellio.NewTable(out, "Port", "RX bad packets", "TX bad packets")
	table.Column(1, shellio.Number)
	table.Column(2, shellio.Number)
	for _, port := range ports {
		table.Row(port.Port, strconv.FormatUint(port.RXBad, 10), strconv.FormatUint(port.TXBad, 10))
	}
	return table.Flush()
}

func showCounterPair(out io.Writer, ports []switches.PortCounters, name string, field func(switches.TrafficDirection) *uint32) error {
	table := shellio.NewTable(out, "Port", "In "+name, "Out "+name)
	table.Column(1, shellio.Number)
	table.Column(2, shellio.Number)
	for _, port := range ports {
		var incoming, outgoing *uint32
		if port.Traffic != nil {
			incoming, outgoing = field(port.Traffic.In), field(port.Traffic.Out)
		}
		table.Row(port.Port, formatCounter(incoming), formatCounter(outgoing))
	}
	return table.Flush()
}

func formatCounter[T uint32 | uint64](value *T) string {
	if value == nil {
		return "-"
	}
	return strconv.FormatUint(uint64(*value), 10)
}

func showMAC(out io.Writer, entries []switches.MACEntry) error {
	table := shellio.NewTable(out, "VLAN", "MAC address", "Type", "Port")
	table.Column(0, shellio.Number)
	table.Column(1, shellio.MACAddress)
	for _, entry := range entries {
		vlan := "-"
		if entry.VLAN != 0 {
			vlan = strconv.Itoa(entry.VLAN)
		}
		table.Row(vlan, entry.Address, entry.Type, entry.Port)
	}
	return table.Flush()
}

func showSTP(out io.Writer, status switches.STPStatus) error {
	fmt.Fprintf(out, "Spanning tree: %s; version %s, priority %s\n",
		stateLabel(status.Enabled), sessionDisplayValue(status.Version), sessionDisplayValue(status.Priority))
	if status.Hello != "" || status.MaxAge != "" || status.Forward != "" {
		fmt.Fprintf(out, "Timers (seconds): hello %s, max age %s, forward delay %s\n",
			sessionDisplayValue(status.Hello), sessionDisplayValue(status.MaxAge), sessionDisplayValue(status.Forward))
	}
	if status.BridgeID != "" {
		fmt.Fprintf(out, "Bridge ID: %s\n", sessionDisplayValue(status.BridgeID))
	}
	if status.RootBridgeID != "" {
		fmt.Fprintf(out, "Root bridge ID: %s", sessionDisplayValue(status.RootBridgeID))
		if status.RootPort != "" {
			fmt.Fprintf(out, "; root port %s", sessionDisplayValue(status.RootPort))
		}
		if status.RootPathCost != nil {
			fmt.Fprintf(out, "; root path cost %d", *status.RootPathCost)
		}
		fmt.Fprintln(out)
	}
	table := shellio.NewTable(out, "Port", "State", "Role", "Path cost", "Priority", "P2P", "Edge")
	table.Column(3, shellio.Number)
	table.Column(4, shellio.Number)
	for _, port := range status.Ports {
		role, state := port.RoleKind, port.StateKind
		roleLabel := string(role)
		if role == switches.STPPortRoleDisabled {
			roleLabel = "-"
		}
		table.Row(port.Port, string(state), roleLabel, port.PathCost, port.Priority, port.P2P, port.Edge)
		if state == switches.STPPortStateBlocking || state == switches.STPPortStateDiscarding {
			table.MarkCell(0, shellio.Warning)
			table.MarkCell(1, shellio.Warning)
		} else if status.Enabled && port.Port == status.RootPort {
			table.MarkCell(0, shellio.Interface)
		}
	}
	return table.Flush()
}

func showLAG(out io.Writer, groups []switches.LAG) error {
	if len(groups) == 0 {
		_, err := fmt.Fprintln(out, "No link aggregation groups configured.")
		return err
	}
	showName := slices.ContainsFunc(groups, func(group switches.LAG) bool { return group.Name != "" })
	columns := []string{"Group"}
	if showName {
		columns = append(columns, "Name")
	}
	columns = append(columns, "Mode", "Members", "Aggregated ports")
	table := shellio.NewTable(out, columns...)
	for _, group := range groups {
		cells := []string{group.ID}
		if showName {
			cells = append(cells, group.Name)
		}
		table.Row(append(cells, group.Mode, strings.Join(group.Members, ","), strings.Join(group.ActiveMembers, ","))...)
	}
	return table.Flush()
}

func showIGMP(out io.Writer, status switches.IGMPStatus) error {
	fmt.Fprintf(out, "IGMP snooping: %s\n", stateLabel(status.Enabled))
	if status.GroupsUnavailable {
		_, err := fmt.Fprintln(out, "Multicast group membership is unavailable.")
		return err
	}
	return showMulticastGroups(out, status.Groups)
}

func showLoop(out io.Writer, status switches.LoopStatus) error {
	if status.Mode != "" {
		if _, err := fmt.Fprintf(out, "Loop protection: %s\nDetection interval: %s\nRecovery time: %s\n",
			sessionDisplayValue(status.Mode), sessionDisplayValue(status.Interval), sessionDisplayValue(status.Recovery)); err != nil {
			return err
		}
	}
	if len(status.Ports) == 0 {
		return nil
	}
	table := shellio.NewTable(out, "Port", "Loop protection state")
	for _, port := range status.Ports {
		table.Row(port.Port, port.State)
		markLoopStatus(table, port.State)
	}
	return table.Flush()
}

func stateLabel(enabled bool) string {
	if enabled {
		return "enabled"
	}
	return "disabled"
}
