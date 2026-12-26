package switchcli

import (
	"slices"

	"github.com/cavanaug/switchctl/internal/firmware"
	"github.com/cavanaug/switchctl/internal/switches"
)

type capabilityRelease struct {
	version string
	rows    []string
}

// Profile dates are the first named source versions containing the public
// operation and the exact driver binding. A renamed command keeps the date of
// the operation it replaced. Later verified-only promotions do not reset it.
// The v0.4.x milestones follow the version file, even where there is no tag.
// An empty version records support added since the last named milestone.
var capabilityReleases = map[switches.Identity][]capabilityRelease{
	{Brand: "TP-Link", Model: "TL-SG108E", Hardware: "4.0", Firmware: "1.0.0 Build 20211021 Rel.58928"}: {
		{"v0.2.1", []string{
			"show version", "show vlan [brief]", "show interfaces status", "show interfaces switchport",
			"Configure VLANs", "Configure port VLAN settings", "show port-channel dense",
		}},
		{"v0.3.0", []string{"configure session [NAME]"}},
		{"v0.3.3", []string{"show visual", "show visual vlan"}},
		{"v0.4.0", []string{
			"show visual vlan all", "show visual lagg", "show interfaces description", "show interfaces counters",
			"Enable/disable 802.1Q (one-shot command or API)", "show loop-protection", "show loop-protection configuration",
			"show ip igmp snooping", "show ip igmp snooping configuration", "show ip igmp snooping groups",
			"show ip interface", "show system", "show inventory",
		}},
		{"v0.4.3", []string{"show interfaces counters errors"}},
		{"v0.4.7", []string{"Preview management IPv4 changes", ipv4WriteCapability}},
		{"", []string{"export config PATH", "show monitor session", "Configure mirror sessions", cableTestCapability, "Enable/disable global loop detection"}},
	},
	{Brand: "SODOLA", Model: "SL-SWTGW218AS", Hardware: "V1.1", Firmware: "V1.9"}: {
		{"v0.2.0", []string{
			"show version", "show vlan [brief]", "show interfaces status", "show interfaces switchport",
			"Configure VLANs", "Configure port VLAN settings", "show mac address-table", "show port-channel dense",
			"show spanning-tree", "show loop-protection", "show ip igmp snooping", "show interfaces counters", "export config PATH",
		}},
		{"v0.3.0", []string{"configure session [NAME]"}},
		{"v0.3.2", []string{"show ip interface"}},
		{"v0.3.3", []string{"show visual", "show visual vlan"}},
		{"v0.4.0", []string{
			"show visual vlan all", "show visual lagg", "show interfaces description",
			"show loop-protection configuration", "show loop-protection interfaces",
			"show ip igmp snooping configuration", "show ip igmp snooping groups",
		}},
		{"v0.4.3", []string{"show interfaces counters errors"}},
		{"v0.4.7", []string{"Preview management IPv4 changes", ipv4WriteCapability}},
		{"", []string{"show monitor session", "Configure mirror sessions", "Configure global loop-protection mode"}},
	},
	{Brand: "NETGEAR", Model: "GS308T", Hardware: "not reported", Firmware: "1.0.5.12", Boot: "1.0.0.1"}: {
		{"v0.2.0", []string{
			"show version", "show vlan [brief]", "show interfaces status", "show interfaces switchport", "show lldp neighbors",
		}},
		{"v0.2.1", []string{
			"Configure VLANs", "Configure port VLAN settings", "show interfaces counters", "show mac address-table",
			"show spanning-tree", "show ip igmp snooping", "show loop-protection",
		}},
		{"v0.3.0", []string{"show ip interface", "Preview management IPv4 changes", "configure session [NAME]"}},
		{"v0.3.1", []string{"show visual"}},
		{"v0.3.3", []string{"show visual vlan"}},
		{"v0.4.0", []string{
			"show visual vlan all", "show visual lagg", "show interfaces description", "show port-channel dense",
			"show lldp neighbors detail", "show lldp local-info", "show spanning-tree configuration",
			"show spanning-tree mst configuration", "show loop-protection configuration", "show loop-protection interfaces",
			"show ip igmp snooping configuration", "show ip igmp snooping groups", "show ip igmp snooping fast-leave",
			"Enable/disable global IGMP snooping", "show system", "show inventory",
			"Configure system name", "Configure system location", "Configure system contact",
		}},
		{"v0.4.3", []string{"show interfaces counters errors", "show logging", "[no] logging host HOST"}},
		{"v0.4.6", []string{"show boot-config", "boot system {image1:|image2:}"}},
		{"v0.4.7", []string{ipv4WriteCapability}},
		{"v0.4.9", []string{showNTPCommand, showNTPStatusCommand, ntpSessionCapability, saveCapability, rebootCapability}},
		{"", []string{"export config PATH", "show monitor session", "Configure mirror sessions", cableTestCapability, "Enable/disable global loop detection"}},
	},
	{Brand: "NETGEAR", Model: "GS324T", Hardware: "not reported", Firmware: "1.0.0.43", Boot: "B1.0.0.5"}: {
		{"v0.2.1", []string{
			"show version", "show vlan [brief]", "show interfaces status", "show interfaces switchport", "show lldp neighbors",
			"show interfaces counters", "show mac address-table", "show spanning-tree", "show ip igmp snooping",
			"Configure VLANs", "Configure port VLAN settings",
		}},
		{"v0.3.0", []string{"configure session [NAME]"}},
		{"v0.3.1", []string{"show visual"}},
		{"v0.3.2", []string{"show ip interface"}},
		{"v0.3.3", []string{"show visual vlan"}},
		{"v0.4.0", []string{
			"show visual vlan all", "show visual lagg", "show interfaces description", "show port-channel dense",
			"Configure logical interface descriptions", "show lldp neighbors detail", "show ip igmp snooping configuration",
			"show ip igmp snooping groups", "show system", "show inventory",
		}},
		{"v0.4.3", []string{"show interfaces counters errors"}},
		{"v0.4.9", []string{showNTPCommand, showNTPStatusCommand, ntpSessionCapability, rebootCapability, "Preview management IPv4 changes", ipv4WriteCapability}},
		{"", []string{
			"show monitor session", "Configure mirror sessions", "show logging", "[no] logging host HOST", cableTestCapability,
			"show loop-protection", "show loop-protection configuration", "show loop-protection interfaces", "Enable/disable global loop detection",
		}},
	},
	{Brand: "TRENDnet", Model: "TEG-3284WS", Firmware: "1.00.003", Boot: "2.00.001"}: {
		{"v0.2.0", []string{"show version", "show vlan [brief]", "show interfaces switchport", "show port-channel dense"}},
		{"v0.2.1", []string{
			"Configure VLANs", "Configure port VLAN settings", "show interfaces counters", "show lldp neighbors",
			"show spanning-tree", "show ip igmp snooping", "show loop-protection", "export config PATH",
		}},
		{"v0.3.0", []string{"show ip interface", "configure session [NAME]"}},
		{"v0.3.1", []string{"show interfaces status", "show visual"}},
		{"v0.3.3", []string{"show visual vlan"}},
		{"v0.4.0", []string{
			"show visual vlan all", "show visual lagg", "show interfaces description", "show mac address-table",
			"Configure logical interface descriptions", "show lldp neighbors detail", "show lldp local-info", "show lldp configuration",
			"show spanning-tree configuration", "show spanning-tree mst configuration", "Enable/disable RSTP",
			"show spanning-tree bpdu-passthrough", "Enable/disable BPDU passthrough", "show loop-protection configuration",
			"show loop-protection interfaces", "Enable/disable global loop detection", "show ip igmp snooping configuration",
			"show ip igmp snooping groups", "show mld snooping", "show mld snooping groups", "show ip dhcp snooping binding",
			"show system", "show inventory", "Configure system name", "Configure system location", "Configure system contact",
		}},
		{"v0.4.3", []string{"show interfaces counters errors", "show interfaces counters discards"}},
		{"v0.4.6", []string{
			"show boot-config", "boot system {image1:|image2:}", "show configuration slots",
			"boot startup-config {config1:|config2:} (switchctl extension)",
		}},
		{"v0.4.9", []string{
			"Configure global LLDP settings", showNTPCommand, showNTPStatusCommand, ntpSessionCapability,
			saveCapability, rebootCapability, "Preview management IPv4 changes", ipv4WriteCapability,
		}},
		{"", []string{"show monitor session", "Configure mirror sessions", cableTestCapability, "show logging"}},
	},
	{Brand: "TRENDnet", Model: "TEG-3102WS", Hardware: "v1.0R", Firmware: "v1.00.16"}: {
		{"v0.2.1", []string{
			"show version", "show vlan [brief]", "show interfaces status", "show interfaces switchport",
			"Configure VLANs", "Configure port VLAN settings", "show interfaces counters", "show lldp neighbors",
			"show spanning-tree", "show ip igmp snooping", "show loop-protection", "show mac address-table", "export config PATH",
		}},
		{"v0.3.0", []string{"show ip interface", "configure session [NAME]"}},
		{"v0.3.1", []string{"show visual"}},
		{"v0.3.3", []string{"show visual vlan"}},
		{"v0.4.0", []string{
			"show visual vlan all", "show visual lagg", "show interfaces description", "show jumbo-frames",
			"Configure logical interface descriptions", "Stage and force management uplink descriptions", "Enable/disable port isolation",
			"show port-channel dense", "show port-channel configuration", "Configure port channels",
			"Configure global LACP settings", "Configure per-port LACP settings", "show lldp neighbors detail", "show lldp local-info",
			"show lldp configuration", "Configure global LLDP settings", "show spanning-tree configuration",
			"show spanning-tree ports configuration", "show spanning-tree mst configuration", "Enable/disable RSTP",
			"Configure RSTP bridge priority and timers", "Switch between RSTP and MSTP", "Enable/disable MSTP",
			"Configure per-port RSTP settings", "Configure the MSTP region", "Configure MSTP instances",
			"show loop-protection configuration", "show loop-protection interfaces", "Enable/disable global loop detection",
			"show ip igmp snooping configuration", "show ip igmp snooping groups", "show ip igmp snooping fast-leave",
			"show mld snooping", "show mld snooping groups", "show mld snooping fast-leave", "show ip dhcp snooping",
			"show ip dhcp snooping binding", "Enable/disable global IGMP snooping", "Configure per-VLAN IGMP snooping",
			"Enable/disable per-port IGMP fast leave", "Configure MLD snooping", "Enable/disable per-port MLD fast leave",
			"Configure DHCP snooping", "show monitor session", "Configure mirror sessions", "show storm-control",
			"Configure storm control", "show qos configuration", "Configure global QoS settings", "show qos interfaces",
			"Configure per-port CoS", "show system", "show inventory", "Configure system name", "Configure system location",
			"Configure system contact", "show ipv6 interface", "Preview management IPv4 changes",
		}},
		{"v0.4.3", []string{
			"show interfaces counters errors", "show interfaces counters discards", "show snmp", "Provision a read-only SNMPv3 account",
		}},
		{"v0.4.7", []string{ipv4WriteCapability}},
		{"v0.4.9", []string{showNTPCommand, showNTPStatusCommand, ntpSessionCapability, rebootCapability}},
		{"", []string{cableTestCapability, "show logging", "[no] logging host HOST"}},
	},
	{Brand: "Grandstream", Model: "GWN7721P", Hardware: "V1.1A", Firmware: "1.0.7.129", Boot: "1.0.23"}: {
		{"", []string{
			"show version", "show running-config", "show system", "show inventory", "show snmp", showManagementWebCommand,
			"show visual", "show visual vlan", "show visual vlan all", "show visual lagg",
			"show vlan [brief]", "show interfaces status", "show interfaces description",
			"show interfaces switchport", "show interfaces counters", "show interfaces counters errors",
			"show jumbo-frames", "show ip interface", "show port-channel dense", "show port-channel configuration",
			"show lldp neighbors", "show lldp neighbors detail", "show lldp configuration",
			"show spanning-tree", "show spanning-tree configuration", "show spanning-tree ports configuration",
			"show spanning-tree bpdu-passthrough", "show loop-protection", "show loop-protection configuration",
			"show loop-protection interfaces", "show ip igmp snooping", "show ip igmp snooping configuration",
			"show ip igmp snooping groups", "show ip dhcp snooping", "show monitor session",
			"show storm-control", "show qos interfaces", "show poe", "export config PATH",
			"Configure VLANs", "Enable/disable 802.1Q (one-shot command or API)",
			"Configure port VLAN settings", "Configure system name", "Configure system location",
			"Configure system contact", "Configure per-port PoE settings", "Configure mirror sessions",
			"Enable/disable global loop detection", "Configure port channels",
			"Preview management IPv4 changes", ipv4WriteCapability, rebootCapability, cableTestCapability, installCapability,
			copyRunningConfigCommand,
		}},
	},
	{Brand: "Grandstream", Model: "GWN7721P", Hardware: "V1.1A", Firmware: "1.0.7.128", Boot: "1.0.23"}: {
		{"", []string{
			"show version", "show running-config", "show system", "show inventory", "show snmp", showManagementWebCommand,
			"show visual", "show visual vlan", "show visual vlan all", "show visual lagg",
			"show vlan [brief]", "show interfaces status", "show interfaces description",
			"show interfaces switchport", "show interfaces counters", "show interfaces counters errors",
			"show jumbo-frames", "show ip interface", "show port-channel dense", "show port-channel configuration",
			"show lldp neighbors", "show lldp neighbors detail", "show lldp configuration",
			"show spanning-tree", "show spanning-tree configuration", "show spanning-tree ports configuration",
			"show spanning-tree bpdu-passthrough", "show loop-protection", "show loop-protection configuration",
			"show loop-protection interfaces", "show ip igmp snooping", "show ip igmp snooping configuration",
			"show ip igmp snooping groups", "show ip dhcp snooping", "show monitor session",
			"show storm-control", "show qos interfaces", "show poe", "export config PATH",
			"Configure VLANs", "Enable/disable 802.1Q (one-shot command or API)",
			"Configure port VLAN settings", "Configure system name", "Configure system location",
			"Configure system contact", "Configure per-port PoE settings", "Configure mirror sessions",
			"Enable/disable global loop detection", "Configure port channels",
			"Preview management IPv4 changes", ipv4WriteCapability, rebootCapability, cableTestCapability, installCapability,
			copyRunningConfigCommand,
		}},
	},
}

func capabilityIntroduction(identity switches.Identity, name string) (version string, implemented bool) {
	switch name {
	case "show session-config diffs":
		return "v0.3.0", true
	case "show images":
		return "v0.4.9", true
	case "show images available", "show images available detail", installCapability:
		if identity.Brand == "OpenWrt" && identity.Model == firmware.GLMT6000Model && identity.Hardware == firmware.GLMT6000Board {
			return "v0.4.9", true
		}
	}
	for _, release := range capabilityReleases[identity] {
		if slices.Contains(release.rows, name) {
			return release.version, true
		}
	}
	return "", false
}
