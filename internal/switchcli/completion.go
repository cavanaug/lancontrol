package switchcli

import (
	"github.com/cavanaug/lancontrol/internal/inventory"
	"github.com/cavanaug/lancontrol/internal/shellio"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func (c *console) complete(line []rune, cursor int) ([][]rune, int) {
	return shellio.Complete(inventory.CompleteConnect(c.completionCommands(), line, cursor), line, cursor)
}

func (c *console) completionCommands() []string {
	commands := []string{"?", "help", "exit", "quit", "connect --help", "connect -h"}
	if c.device == nil {
		return commands
	}

	commands = append(commands, "disconnect", "show capabilities", "show capabilities all", "show session-config diffs")
	for _, group := range c.commandGroups() {
		for _, entry := range group.commands {
			if entry.run != nil {
				commands = append(commands, entry.name)
				if entry.alias != "" {
					commands = append(commands, entry.alias)
				}
			}
		}
	}
	if c.device.Backup != nil {
		commands = append(commands, "export config")
	}
	if (c.device.ChangeSet != nil || c.device.AccessVLANChangeSet != nil) && c.device.WriteCapabilityError == nil && !c.configuring {
		commands = append(commands, copyRunningConfigCommand+" --dry-run", copyRunningConfigCommand+" --apply")
	}
	if c.device.CableTest != nil && !c.configuring {
		commands = append(commands, cableTestCapability)
	}
	if c.device.FirmwareUpgrade != nil && !c.configuring {
		commands = append(commands, "install --help",
			"install source image-latest: destination image: reload",
			"install source image-latest: destination image: now reload")
	}
	return append(commands, c.configurationCommands()...)
}

func (c *console) configurationCommands() []string {
	if !c.canConfigure() {
		return nil
	}
	var commands []string
	if !c.liveConfig {
		commands = append(commands, "abort")
	}
	legacyCommitMode := !c.configuring && c.configSession == ""
	sessionCommitMode := c.configuring && c.configSession != ""
	if legacyCommitMode || sessionCommitMode {
		commands = append(commands, "commit --dry-run")
		if draft, management := c.plan.(*managementIPv4Draft); (!management && c.canWrite()) ||
			(management && draft.writer != nil) {
			commands = append(commands, "commit")
		}
		if draft, description := c.plan.(*portDescriptionDraft); description && !draft.logical {
			commands = append(commands, "commit --force", "commit --dry-run --force")
		}
	}
	if !c.configuring {
		commands = append(commands, "configure session [NAME]")
		if c.device.StartupSave != nil {
			commands = append(commands, "write memory --apply")
		}
		if c.device.Reboot != nil {
			commands = append(commands, "reload --apply")
		}
		if c.canWrite() && c.configSession == "" {
			commands = append(commands, "configure terminal")
		}
		return commands
	}

	commands = append(commands, "end")
	if c.logicalDescriptionSelected() {
		if c.device.AccessVLANChangeSet != nil && c.device.WriteCapabilityError == nil {
			commands = append(commands, accessVLANCommand+" VLAN")
		}
		return append(commands, "description TEXT", "no description")
	}
	if c.device.VLANEdit != nil {
		commands = append(commands, "vlan ID", "no vlan ID")
	}
	if c.device.PortEdit != nil || c.device.LogicalDescEdit != nil {
		commands = append(commands, "interface PORT")
	}
	if c.configMode == "config-if" && c.device.PortDescriptionForce {
		commands = append(commands, "description TEXT")
	}
	if c.configSession != "" && c.device.ManagementIPv4Plan != nil && c.configMode == "" {
		commands = append(commands, "interface MANAGEMENT_INTERFACE", "ip route 0.0.0.0/0 GATEWAY",
			"no ip route 0.0.0.0/0 GATEWAY", "ip name-server ADDRESS", "no ip name-server ADDRESS")
	}
	if c.device.LLDPWrite != nil && c.configMode == "" {
		commands = append(commands, "lldp run", "no lldp run", "lldp timer SECONDS", "lldp hold-multiplier COUNT")
	}
	if (c.configMode == "" || c.configMode == "config-if") &&
		c.device.BPDUPassthroughRead != nil && c.device.BPDUPassthroughWrite != nil {
		commands = append(commands, "spanning-tree bpdu-passthrough", "spanning-tree bpdu-passthrough expected-live-ports PORTS",
			"no spanning-tree bpdu-passthrough", "no spanning-tree bpdu-passthrough expected-live-ports PORTS")
	}
	if c.configMode == "" {
		if c.liveConfig && c.device.FirmwareBootWrite != nil {
			commands = append(commands, "boot system image1:", "boot system image2:")
		}
		if c.liveConfig && c.device.ConfigBootWrite != nil {
			commands = append(commands, "boot startup-config config1:", "boot startup-config config2:")
		}
		if c.configSession != "" && c.device.SNMPWrite != nil {
			commands = append(commands, snmpGroupUsage, snmpUserUsage)
		}
		if c.configSession != "" && c.device.NTPWrite != nil {
			commands = append(commands, "ntp server HOST", "ntp server HOST version VERSION", "no ntp server HOST")
		}
		if c.device.SyslogWrite != nil {
			commands = append(commands, "logging host HOST", "logging host HOST add PORT protocol udp", "no logging host HOST")
		}
		if writer := c.device.SystemSettingsWrite; writer != nil {
			fields := writer.WritableSystemSettings()
			if fields&switches.SystemName != 0 {
				commands = append(commands, "hostname NAME")
			}
			if fields&switches.SystemContact != 0 {
				commands = append(commands, "snmp-server contact TEXT", "no snmp-server contact")
			}
			if fields&switches.SystemLocation != 0 {
				commands = append(commands, "snmp-server location TEXT", "no snmp-server location")
			}
		}
		if c.device.ManagementWebWrite != nil {
			commands = append(commands, "management web idle-timeout MINUTES", "no management web idle-timeout")
		}
		if c.device.RSTPConfigWrite != nil {
			commands = append(commands, "spanning-tree mode rstp", "spanning-tree mode none")
		}
		if c.device.RSTPProtocolWrite {
			commands = append(commands, "spanning-tree mode mstp", "spanning-tree mode mstp expected-live-ports PORTS",
				"spanning-tree mode rstp expected-live-ports PORTS", "spanning-tree mode none expected-live-ports PORTS")
		}
		if c.device.RSTPBridgeWrite {
			commands = append(commands, "spanning-tree priority PRIORITY",
				"spanning-tree hello-time SECONDS", "spanning-tree max-age SECONDS", "spanning-tree forward-time SECONDS",
				"spanning-tree bpdu tx hold-count COUNT")
		}
		if c.device.LoopModeWrite {
			commands = append(commands, "loop-protection mode disabled", "loop-protection mode detection", "loop-protection mode prevention")
		} else if c.device.LoopConfigWrite != nil {
			commands = append(commands, "loop-protection enable", "no loop-protection enable")
		}
		if c.device.LAGConfigWrite != nil {
			commands = append(commands, "port-channel ID mode static members PORTS", "port-channel ID mode lacp members PORTS", "no port-channel ID")
		}
		if c.device.LACPWrite != nil {
			commands = append(commands, "lacp system-priority PRIORITY", "lacp load-balance POLICY")
		}
		if c.device.IGMPConfigWrite != nil {
			commands = append(commands, "ip igmp snooping", "no ip igmp snooping")
			if c.device.IGMPVLANWrite {
				commands = append(commands, "ip igmp snooping vlan VLAN", "no ip igmp snooping vlan VLAN")
			}
		}
		if c.device.MLDConfigWrite != nil {
			commands = append(commands, "mld snooping", "no mld snooping", "mld snooping vlan VLAN", "no mld snooping vlan VLAN")
		}
		if c.device.DHCPConfigWrite != nil {
			commands = append(commands, "ip dhcp snooping", "no ip dhcp snooping", "ip dhcp snooping vlan VLAN", "no ip dhcp snooping vlan VLAN")
		}
		if c.device.MirroringWrite != nil {
			commands = append(commands, "monitor session ID source PORTS", "monitor session ID destination PORT")
			if !c.device.MirroringRetainsConfig {
				commands = append(commands, "no monitor session ID")
			}
		}
		if c.device.QoSGlobalWrite != nil {
			commands = append(commands, "qos global enable", "no qos global enable", "qos global trust MODE", "qos global scheduler MODE")
		}
		if c.device.MSTPRegionWrite != nil {
			commands = append(commands, "spanning-tree mst configuration name NAME", "spanning-tree mst configuration revision REVISION")
		}
		if c.device.MSTPInstanceWrite != nil {
			commands = append(commands, "spanning-tree mst configuration instance ID vlan VLANS",
				"no spanning-tree mst configuration instance ID", "spanning-tree mst ID priority PRIORITY")
		}
		if c.device.DAIWrite != nil {
			commands = append(commands, "ip arp inspection vlan VLAN", "no ip arp inspection vlan VLAN",
				"ip arp inspection validate FIELDS", "no ip arp inspection validate")
		}
	}
	switch c.configMode {
	case "config-vlan":
		commands = append(commands, "name NAME", "tagged ports none", "tagged ports LIST")
	case "config-if":
		if _, management := c.plan.(*managementIPv4Draft); management {
			commands = append(commands, "ip address dhcp", "ip address ADDRESS/PREFIX")
		} else {
			if c.device.AccessVLANChangeSet != nil && c.device.WriteCapabilityError == nil {
				commands = append(commands, accessVLANCommand+" VLAN")
			}
			commands = append(commands, "switchport pvid ID", "switchport accept-frame all",
				"switchport accept-frame tagged-only", "switchport accept-frame untagged-only")
			if c.device.PortIsolationWrite {
				commands = append(commands, "switchport isolated", "no switchport isolated")
			}
			if c.device.StormControlWrite != nil {
				for _, class := range stormClasses {
					commands = append(commands, "storm-control "+class+" level kbps RATE", "no storm-control "+class)
				}
			}
			if c.device.PortQoSWrite != nil {
				commands = append(commands, "qos cos PRIORITY", "qos trust enable", "no qos trust")
			}
			if c.device.RSTPPortWrite != nil {
				commands = append(commands, "spanning-tree portfast edge", "no spanning-tree portfast",
					"spanning-tree disable", "no spanning-tree disable", "spanning-tree port-priority PRIORITY",
					"spanning-tree cost COST", "spanning-tree link-type point-to-point",
					"spanning-tree link-type shared", "no spanning-tree link-type")
			}
			if c.device.LACPPortWrite != nil {
				commands = append(commands, "lacp timeout long", "lacp timeout short")
			}
			if c.device.DHCPConfigWrite != nil {
				commands = append(commands, "ip dhcp snooping trust", "no ip dhcp snooping trust")
			}
			if c.device.IGMPFastLeaveWrite != nil {
				commands = append(commands, "ip igmp snooping fast-leave", "no ip igmp snooping fast-leave")
			}
			if c.device.MLDFastLeaveWrite != nil {
				commands = append(commands, "mld snooping fast-leave", "no mld snooping fast-leave")
			}
			if c.device.PoEWrite != nil {
				commands = append(commands, "poe disabled", "no poe disabled", "poe limit WATTS watts", "poe priority low", "poe priority medium",
					"poe priority high", "poe priority critical")
			}
			if c.device.DAIWrite != nil {
				commands = append(commands, "ip arp inspection trust", "no ip arp inspection trust")
			}
		}
	}
	return commands
}
