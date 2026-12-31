package arubassh

import "strings"

// Return only fixed command syntax. Never copy a user/device token, regex,
// or an unknown verb to the trace, even if it looks safe.
func debugCommandName(command string) string {
	base, filter, filtered := strings.Cut(command, "|")
	base = strings.Join(strings.Fields(base), " ")
	name := "<unclassified>"
	switch base {
	case "show version", "show swarm mode", "show aps", "show network", "show ap bss-table",
		"show ap allowed-channels", "show ap arm rf-summary", "show ap monitor ap-list", "show clients",
		"show running-config", "show running-config no-encrypt", "show backup-config", "show uncommitted-config",
		"show amp-audit", "show vlan", "show wired-port-settings", "show datapath bridge", "show datapath vlan",
		"show uplink status", "show uplink-vlan", "show port status", "show port status details",
		"show interface counters", "show ntp status", "show lacp status",
		"configure terminal", "commit apply", "commit apply no-save", "commit revert", "end", "exit",
		"disable", "enable", "no ntp-server", "type employee", "opmode wpa2-psk-aes", "opmode mpsk-local",
		"rf-band 2.4", "rf-band 5.0", "rf-band all", "rule any any match any any any permit":
		name = base
	default:
		for _, prefix := range [...]string{
			"show network", "show access-rule", "show ap debug lldp neighbor interface",
			"wlan ssid-profile", "no wlan ssid-profile", "wlan access-rule", "no wlan access-rule",
			"wlan mpsk-local", "no wlan mpsk-local", "mpsk-local", "mpsk-local-passphrase",
			"wpa-passphrase", "essid", "rf-band", "opmode", "ntp-server", "name", "vlan", "rule",
		} {
			if strings.HasPrefix(base, prefix+" ") {
				name = prefix + " <args>"
				break
			}
		}
	}
	if filtered {
		fields := strings.Fields(filter)
		if len(fields) > 0 && fields[0] == "include" {
			return name + " | include <filter>"
		}
		return name + " | <filter>"
	}
	return name
}
