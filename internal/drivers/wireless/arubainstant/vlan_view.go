package arubainstant

import (
	"context"
	"strconv"
	"strings"
	"unicode"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const vlanPolicyConfigRead = "show running-config | include ^(version|enet-vlan|enet0-bridging|enet[01]-port-profile|uplink-enforce-wired-port-vlan-setting)([[:space:]]|$)"
const instantWiredProfiles = `show running-config | include ^(version|wired-port-profile|[[:blank:]]+(switchport-mode|allowed-vlan|native-vlan))([[:blank:]]|$)`

func (ap *AP) VLANPolicy(ctx context.Context) (switches.VLANPolicy, error) {
	ap.mu.Lock()
	defer ap.mu.Unlock()
	if _, err := ap.localInventory(ctx); err != nil {
		return switches.VLANPolicy{}, err
	}
	var replies [5]string
	for i, command := range [...]string{"show wired-port-settings", "show uplink status", vlanPolicyConfigRead, "show uplink-vlan", instantWiredProfiles} {
		out, err := ap.command(ctx, "Read VLAN inventory", command)
		if err != nil {
			return switches.VLANPolicy{}, err
		}
		replies[i] = out
	}
	if policy, ok := parseInstantVLANPolicy(replies); ok {
		return policy, nil
	}
	return switches.VLANPolicy{}, instantReadUnavailable("did not return consistent wired VLAN policy")
}

func parseInstantVLANPolicy(replies [5]string) (switches.VLANPolicy, bool) {
	var result switches.VLANPolicy
	profiles, ok := parseInstantWiredProfiles(replies[4])
	if !ok {
		return result, false
	}
	seen := make(map[string]bool)
	rows, ok := instantProfileRows(replies[0])
	if !ok {
		return result, false
	}
	for _, row := range rows {
		fields := spacing.Split(row, -1)
		if len(fields) != 13 || fields[0] == "" || (fields[1] != "Access" && fields[1] != "Trunk") ||
			!instantAllowedVLANs(fields[2]) || !instantNativeVLAN(fields[3]) || strings.ContainsFunc(row, unicode.IsControl) {
			return result, false
		}
		profile, exists := profiles[fields[0]]
		if !exists || seen[fields[0]] || profile.Mode != strings.ToLower(fields[1]) || profile.Native != fields[3] || profile.Allowed != fields[2] {
			return result, false
		}
		seen[fields[0]] = true
	}
	if len(seen) != len(profiles) {
		return result, false
	}
	assigned := make(map[string]string)
	for _, row := range instantUplinkTable(instantLines(replies[0]), "Port Profile Assignments", "Port Profile Name") {
		if len(row) < 2 || assigned[row[0]] != "" {
			return result, false
		}
		name := strings.Join(row[1:], " ")
		if _, found := profiles[name]; !found {
			return result, false
		}
		assigned[row[0]] = name
	}
	cfg, ok := instantVLANConfig(replies[2], assigned)
	if !ok {
		return result, false
	}
	current, provisioned, ok := instantManagementVLAN(replies[3])
	if !ok {
		return result, false
	}
	result.CurrentManagementVLAN, result.ProvisionedManagementVLAN = current, provisioned
	result.DefaultUplinkVLAN, result.DefaultUplinkVLANIsSet = 1, false
	if value := cfg["enet-vlan"]; value != "" {
		result.DefaultUplinkVLAN, ok = instantVLANNumber(value, 1, 4093)
		if !ok {
			return result, false
		}
		result.DefaultUplinkVLANIsSet = true
	}
	roles := make(map[string]string)
	portRows := instantUplinkTable(instantLines(replies[1]), "Wired Port Table", "Port State Type Bonding(Admin/Oper/Active)")
	for _, row := range portRows {
		if len(row) != 4 || (row[0] != "eth0" && row[0] != "eth1") || roles[row[0]] != "" ||
			(row[2] != "WAN" && row[2] != "LAN") || (row[1] != "UP" && row[1] != "DOWN") {
			return result, false
		}
		roles[row[0]] = row[2]
	}
	for _, n := range []string{"0", "1"} {
		port := "eth" + n
		row, exists := profiles[assigned[n]]
		if !exists || roles[port] == "" {
			return result, false
		}
		row.Port = port
		if roles[port] == "LAN" {
			row.Role, row.Source = "downlink", "downlink profile"
		} else {
			row.Role, row.Source = "uplink", "default uplink trunk"
			if _, enforce := cfg["uplink-enforce-wired-port-vlan-setting"]; enforce {
				if _, bridging := cfg["enet0-bridging"]; bridging || result.DefaultUplinkVLANIsSet {
					row.Source = "uplink profile blocked by override"
				} else {
					row.Source = "uplink profile configured; activation unverified"
				}
			}
		}
		result.Ports = append(result.Ports, row)
	}
	return result, true
}

func parseInstantWiredProfiles(raw string) (map[string]switches.PortVLANPolicy, bool) {
	doc, ok := parseInstantConfig(raw)
	if !ok || len(doc) == 0 || doc[0].command != "version" || doc[0].args != instantConfigVersion || len(doc[0].children) != 0 {
		return nil, false
	}
	profiles := make(map[string]switches.PortVLANPolicy)
	for _, row := range doc[1:] {
		if row.command != "wired-port-profile" || row.args == "" || strings.ContainsFunc(row.args, unicode.IsControl) || len(row.children) != 3 || profiles[row.args].Profile != "" {
			return nil, false
		}
		values := make(map[string]string, 3)
		for _, child := range row.children {
			if child.args == "" || values[child.command] != "" {
				return nil, false
			}
			values[child.command] = child.args
		}
		mode, allowed, native := values["switchport-mode"], values["allowed-vlan"], values["native-vlan"]
		if (mode != "access" && mode != "trunk") || !instantAllowedVLANs(allowed) || !instantNativeVLAN(native) {
			return nil, false
		}
		profiles[row.args] = switches.PortVLANPolicy{Profile: row.args, Mode: mode, Native: native, Allowed: allowed}
	}
	return profiles, true
}

func instantProfileRows(raw string) ([]string, bool) {
	lines := instantLines(raw)
	const header = "Name VLAN Mode Allowed VLANs Native VLAN Admin Status Role Speed Duplex POE In Use Authentication Method STP Trusted"
	if len(lines) < 6 || lines[0] != "Wired Port Profiles" || !divider.MatchString(lines[1]) ||
		strings.Join(strings.Fields(lines[2]), " ") != header || !divider.MatchString(lines[3]) {
		return nil, false
	}
	for i, line := range lines[4:] {
		if line == "Port Profile Assignments" {
			return lines[4 : i+4], i > 0
		}
	}
	return nil, false
}

func instantVLANConfig(raw string, assigned map[string]string) (map[string]string, bool) {
	doc, ok := parseInstantConfig(raw)
	if !ok || len(doc) == 0 || doc[0].command != "version" || doc[0].args != instantConfigVersion || len(doc[0].children) != 0 {
		return nil, false
	}
	cfg := make(map[string]string)
	for _, row := range doc[1:] {
		key, value := row.command, row.args
		if _, duplicate := cfg[key]; duplicate || len(row.children) != 0 {
			return nil, false
		}
		switch key {
		case "enet0-port-profile", "enet1-port-profile":
			if value == "" || assigned[key[4:5]] != value {
				return nil, false
			}
		case "enet-vlan":
			if _, ok := instantVLANNumber(value, 1, 4093); !ok {
				return nil, false
			}
		case "enet0-bridging", "uplink-enforce-wired-port-vlan-setting":
			if value != "" {
				return nil, false
			}
		default:
			return nil, false
		}
		cfg[key] = value
	}
	return cfg, true
}

func instantManagementVLAN(raw string) (int, *int, bool) {
	lines := instantLines(raw)
	if len(lines) != 2 {
		return 0, nil, false
	}
	labels := []string{"Uplink Vlan Current", "Uplink Vlan Provisioned"}
	var numbers [2]*int
	for i, line := range lines {
		label, value, ok := strings.Cut(line, ":")
		if !ok || strings.TrimSpace(label) != labels[i] {
			return 0, nil, false
		}
		if value = strings.TrimSpace(value); i == 1 && value == "" {
			continue
		}
		n, ok := instantVLANNumber(value, 0, 4093)
		if !ok {
			return 0, nil, false
		}
		numbers[i] = &n
	}
	return *numbers[0], numbers[1], true
}

func instantNativeVLAN(value string) bool {
	_, ok := instantVLANNumber(value, 1, 4095)
	return ok || value == "guest" || value == "default"
}

func instantAllowedVLANs(value string) bool {
	if value == "all" {
		return true
	}
	for entry := range strings.SplitSeq(value, ",") {
		first, last, rangeSet := strings.Cut(entry, "-")
		n, ok := instantVLANNumber(first, 1, 4095)
		if !ok {
			return false
		}
		if rangeSet {
			if _, ok := instantVLANNumber(last, n, 4095); !ok {
				return false
			}
		}
	}
	return true
}

func instantVLANNumber(text string, low, high int) (int, bool) {
	n, err := strconv.Atoi(text)
	return n, err == nil && n >= low && n <= high && strconv.Itoa(n) == text
}
