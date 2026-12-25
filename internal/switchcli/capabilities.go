package switchcli

import "github.com/cavanaug/switchctl/internal/switches"

// This crosswalk describes existing commands and edits that at least one
// driver implements. Native menu leaves do not create their own CLI rows.
var nativeCapability = map[string]switches.FirmwareFeature{
	showNTPCommand:                         switches.FirmwareNTP,
	showNTPStatusCommand:                   switches.FirmwareNTP,
	ntpSessionCapability:                   switches.FirmwareNTP,
	"show lldp":                            switches.FirmwareLLDP,
	"show lldp neighbors":                  switches.FirmwareLLDP,
	"show lldp neighbors detail":           switches.FirmwareLLDP,
	"show lldp local-info":                 switches.FirmwareLLDPLocal,
	"show lldp configuration":              switches.FirmwareLLDPConfig,
	"Configure global LLDP settings":       switches.FirmwareLLDPConfig,
	"show monitor session":                 switches.FirmwareMirroring,
	"Configure mirror sessions":            switches.FirmwareMirroring,
	"show qos configuration":               switches.FirmwareQoS,
	"Configure global QoS settings":        switches.FirmwareQoS,
	"show qos interfaces":                  switches.FirmwarePortQoS,
	"Configure per-port CoS":               switches.FirmwarePortQoS,
	"show storm-control":                   switches.FirmwareStormControl,
	"Configure storm control":              switches.FirmwareStormControl,
	"show jumbo-frames":                    switches.FirmwareJumboFrames,
	"show logging":                         switches.FirmwareSyslog,
	"[no] logging host HOST":               switches.FirmwareSyslog,
	"show ip dhcp snooping":                switches.FirmwareDHCPSnooping,
	"show ip dhcp snooping binding":        switches.FirmwareDHCPSnooping,
	"Configure DHCP snooping":              switches.FirmwareDHCPSnooping,
	"show ip arp inspection":               switches.FirmwareDAI,
	"Configure Dynamic ARP Inspection":     switches.FirmwareDAI,
	"show port-channel configuration":      switches.FirmwareLAGConfig,
	"Configure port channels":              switches.FirmwareLAGConfig,
	"Enable/disable global IGMP snooping":  switches.FirmwareIGMPConfig,
	"Enable/disable global loop detection": switches.FirmwareLoopConfig,
	"show boot-config":                     switches.FirmwareImageBoot,
	"boot system {image1:|image2:}":        switches.FirmwareImageBoot,
	"show poe":                             switches.FirmwarePoE,
	"Configure per-port PoE settings":      switches.FirmwarePoE,
	saveCapability:                         switches.FirmwareStartupSave,
	rebootCapability:                       switches.FirmwareReboot,
	cableTestCapability:                    switches.FirmwareCableTest,
	cableTestCommand:                       switches.FirmwareCableTest,
	showManagementWebCommand:               switches.FirmwareWebIdleTimeout,
	webIdleTimeoutCapability:               switches.FirmwareWebIdleTimeout,
}

func (c *console) capabilityStatus(name string, available bool) string {
	since, implemented := capabilityIntroduction(c.device.Identity(), name)
	feature := nativeCapability[name]
	switch {
	case available && since != "":
		return "Available (" + since + ")"
	case available:
		return "Available (?)"
	case c.device.FirmwareLimitations&feature != 0:
		return "Unavailable"
	case !implemented && c.device.FirmwareFeatures&feature != 0:
		return "Not-Implemented"
	default:
		// Missing evidence, or known driver support not bound on this connection.
		return "Unknown"
	}
}

func operationalOnlyCapability(name string) bool {
	switch name {
	case saveCapability, rebootCapability, installCapability, cableTestCapability, copyRunningConfigCommand:
		return true
	default:
		return false
	}
}
