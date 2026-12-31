package arubainstant

import (
	"context"
	"slices"
	"strings"

	"github.com/cavanaug/lancontrol/internal/wireless"
)

// Keep native stanza boundaries, but omit credential lines from this read.
const instantRunningWLANConfig = `show running-config | include ^(version[[:blank:]]|wlan[[:blank:]]|[[:blank:]]+(essid|opmode|rf-band|vlan|mpsk-local)[[:blank:]])`

func (ap *AP) readInstantWLANProfiles(ctx context.Context) (map[string][]string, error) {
	out, err := ap.command(ctx, "Read WLAN configuration", instantRunningWLANConfig)
	if err != nil {
		return nil, err
	}
	doc, ok := parseInstantConfig(out)
	if !ok || len(doc) == 0 || doc[0].command != "version" || doc[0].args != instantConfigVersion || len(doc[0].children) != 0 {
		return nil, badRunningConfig()
	}
	for _, row := range doc[1:] {
		if row.command != "wlan" {
			return nil, badRunningConfig()
		}
		for _, child := range row.children {
			switch child.command {
			case "essid", "opmode", "rf-band", "vlan", "mpsk-local":
			default:
				return nil, badRunningConfig()
			}
		}
	}
	stanzas, ok := decodeInstantMPSKStructure(doc[1:])
	if !ok {
		return nil, badRunningConfig()
	}
	return stanzas, nil
}

// The network table corroborates security, bands and Default versus NAT
// without loading per-SSID detail or operational BSS data.
func projectInstantWLANProfiles(summary string, stanzas map[string][]string) (wireless.RunningConfig, error) {
	bad := badRunningConfig()
	cols, rows, err := table(summary, "Profile Name ")
	if err != nil || !slices.Equal(cols, instantRunningColumns) {
		return wireless.RunningConfig{}, bad
	}
	var config wireless.RunningConfig
	seen, ssids := map[string]bool{}, map[string]bool{}
	for _, row := range rows {
		f := spacing.Split(row, -1)
		if len(f) != len(cols) || !instantRunningProfileToken.MatchString(f[0]) || !wireless.ValidSSID(f[1]) ||
			(f[8] != "Enabled" && f[8] != "Disabled") || seen[strings.ToLower(f[0])] || ssids[f[1]] {
			return wireless.RunningConfig{}, bad
		}
		seen[strings.ToLower(f[0])], ssids[f[1]] = true, true
		values := map[string]string{}
		for _, line := range stanzas["wlan ssid-profile "+f[0]] {
			key, value, ok := strings.Cut(line, " ")
			if !ok || value == "" || values[key] != "" {
				return wireless.RunningConfig{}, bad
			}
			values[key] = value
		}
		ssid, opmode, rf := values["essid"], values["opmode"], values["rf-band"]
		var bands []wireless.Band
		switch rf {
		case "2.4":
			bands = []wireless.Band{wireless.Band2GHz}
		case "5.0":
			bands = []wireless.Band{wireless.Band5GHz}
		case "all":
			bands = []wireless.Band{wireless.Band2GHz, wireless.Band5GHz}
		}
		tableBands := strings.Split(f[4], ",")
		slices.Sort(tableBands)
		if ssid != f[1] || opmode == "" || !slices.EqualFunc(bands, tableBands, func(b wireless.Band, s string) bool { return string(b) == s }) {
			return wireless.RunningConfig{}, bad
		}
		w := wireless.RunningWLANConfig{ID: f[0], SSID: ssid}
		if f[5] == "None" && f[6] == "WPA2-AES" {
			switch opmode {
			case "wpa2-psk-aes":
				if values["mpsk-local"] != "" {
					return wireless.RunningConfig{}, bad
				}
				w.Security = wireless.WPA2
			case "mpsk-local":
				if !instantRunningProfileToken.MatchString(values["mpsk-local"]) {
					return wireless.RunningConfig{}, bad
				}
				if f[8] == "Enabled" && f[3] == "employee" {
					w.NativeSecurity = "mpsk-local"
				}
			default:
				return wireless.RunningConfig{}, bad
			}
		}
		vlan := values["vlan"]
		switch {
		case f[7] == "Default VLAN":
			if vlan != "" {
				return wireless.RunningConfig{}, bad
			}
			w.DefaultVLAN = true
		case strings.HasPrefix(f[7], "VLAN "):
			id, ok := instantVLANNumber(vlan, 1, 4094)
			if !ok || f[7] != "VLAN "+vlan {
				return wireless.RunningConfig{}, bad
			}
			w.VLAN = &id
		}
		for _, band := range bands {
			w.RadioID = radioID(band)
			config.WLANs = append(config.WLANs, w)
		}
	}
	for stanza := range stanzas {
		if name, ok := strings.CutPrefix(stanza, "wlan ssid-profile "); ok && !seen[strings.ToLower(name)] {
			return wireless.RunningConfig{}, bad
		}
	}
	return config, nil
}
