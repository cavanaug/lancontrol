package arubainstant

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/wireless"
)

const (
	instantRunningFilterProbe = `show network | include ^(Networks|Profile)[[:space:]]*`
	instantRunningFields      = ` | include ^(Name|ESSID|Band|Mode|Status|VLAN|MPSK|MPSK-local)[[:space:]]*:`
)

var (
	_ wireless.RunningConfigReader = (*AP)(nil)

	instantRunningColumns      = []string{"Profile Name", "ESSID", "Clients", "Type", "Band", "Authentication Method", "Key Management", "IP Assignment", "Status", "Zone", "Coding", "Active", "Max IPv4 Users", "MBSSID Group Profile"}
	instantRunningVLAN         = regexp.MustCompile(`^VLAN ([0-9]+)$`)
	instantRunningProfileToken = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,31}$`)
)

func (ap *AP) SupportsRunningConfig() bool { return ap.OperatingModeRestriction() == "" }

func badRunningConfig() error {
	return wireless.OperationFailed("Aruba Instant did not return a consistent sanitized WLAN configuration")
}

// RunningConfig projects applied WLAN profiles and qualified local RF policy,
// not active BSSes, pending changes, or RF observations. Its native filters
// keep passphrase lines out of profile and policy responses.
func (ap *AP) RunningConfig(ctx context.Context) (wireless.RunningConfig, error) {
	ap.mu.Lock()
	defer ap.mu.Unlock()
	config, err := ap.readRunningDisplayConfig(ctx)
	if err != nil || !slices.ContainsFunc(config.WLANs, func(w wireless.RunningWLANConfig) bool { return w.NativeSecurity == "mpsk-local" }) {
		return config, err
	}
	policy, ok := ap.readInstantDisplayPolicy(ctx, false)
	if ok {
		if enriched, ok := instantDisplayConfig(config, policy, false); ok {
			return enriched, nil
		}
	}
	return wireless.RunningConfig{}, badRunningConfig()
}

// Caller holds ap.mu. Backup and mutation verification keep their separate,
// stricter projections; this is the ordinary operator configuration view.
func (ap *AP) readRunningDisplayConfig(ctx context.Context) (wireless.RunningConfig, error) {
	member, err := ap.displayMember(ctx)
	if err != nil {
		return wireless.RunningConfig{}, err
	}
	summary, err := ap.command(ctx, "List WLANs", showNetwork)
	if err != nil {
		return wireless.RunningConfig{}, err
	}
	profiles, err := ap.readInstantWLANProfiles(ctx)
	if err != nil {
		return wireless.RunningConfig{}, err
	}
	config, err := projectInstantWLANProfiles(summary, profiles)
	if err != nil {
		return wireless.RunningConfig{}, err
	}
	ap.appendRunningRadios(ctx, member, &config)
	return config, ctx.Err()
}

// Caller holds ap.mu.
func (ap *AP) readRunningConfig(ctx context.Context) (wireless.RunningConfig, error) {
	member, err := ap.localInventory(ctx)
	if err != nil {
		return wireless.RunningConfig{}, err
	}
	raw, err := ap.command(ctx, "List WLANs", showNetwork)
	if err != nil {
		return wireless.RunningConfig{}, badRunningConfig()
	}
	columns, rows, err := table(raw, "Profile Name ")
	if err != nil || !slices.Equal(columns, instantRunningColumns) {
		return wireless.RunningConfig{}, badRunningConfig()
	}
	// First demonstrate that the exact regex constructs work on a command
	// that has no passphrase fields, even if the pipe were ignored.
	probe, err := ap.command(ctx, "Check config filter", instantRunningFilterProbe)
	lines := strings.Split(strings.TrimSpace(probe), "\n")
	if err != nil || len(lines) != 2 || strings.TrimSpace(lines[0]) != "Networks" || !slices.Equal(spacing.Split(strings.TrimSpace(lines[1]), -1), columns) {
		return wireless.RunningConfig{}, badRunningConfig()
	}
	var config wireless.RunningConfig
	profiles := make(map[string]bool, len(rows))
	ssids := make(map[string]bool, len(rows))
	for _, row := range rows {
		fields := spacing.Split(row, -1)
		if len(fields) != len(columns) || !wireless.ValidSSID(fields[1]) || (fields[8] != "Enabled" && fields[8] != "Disabled") {
			return wireless.RunningConfig{}, badRunningConfig()
		}
		profile := strings.ToLower(fields[0])
		if !instantRunningProfileToken.MatchString(fields[0]) || profiles[profile] || ssids[fields[1]] {
			return wireless.RunningConfig{}, badRunningConfig()
		}
		profiles[profile], ssids[fields[1]] = true, true
		wlans, err := ap.runningWLAN(ctx, fields)
		if err != nil {
			return wireless.RunningConfig{}, err
		}
		config.WLANs = append(config.WLANs, wlans...)
	}
	ap.appendRunningRadios(ctx, member, &config)
	return config, nil
}

func (ap *AP) appendRunningRadios(ctx context.Context, member localAP, config *wireless.RunningConfig) {
	auto := ap.runningAutoChannels(ctx, member)
	// With no qualified channel setting, keep a band reference only if
	// required by a WLAN stanza. Never infer a configured power or width.
	for _, band := range []wireless.Band{wireless.Band2GHz, wireless.Band5GHz} {
		id := radioID(band)
		radio := wireless.RunningRadioConfig{ID: id, Band: band}
		if auto[band] {
			radio.Channel = "auto"
		}
		if radio.Channel != "" || slices.ContainsFunc(config.WLANs, func(w wireless.RunningWLANConfig) bool { return w.RadioID == id }) {
			config.Radios = append(config.Radios, radio)
		}
	}
}

func (ap *AP) runningWLAN(ctx context.Context, fields []string) ([]wireless.RunningWLANConfig, error) {
	out, err := ap.command(ctx, "Read WLAN", showNetwork+" "+fields[0]+instantRunningFields)
	if err != nil {
		return nil, badRunningConfig()
	}
	values := make(map[string]string, 8)
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		label, value, ok := strings.Cut(line, ":")
		label = strings.TrimSpace(label)
		switch label {
		case "Name", "ESSID", "Band", "Mode", "Status", "VLAN", "MPSK", "MPSK-local":
		default:
			return nil, badRunningConfig()
		}
		if _, dup := values[label]; !ok || dup {
			return nil, badRunningConfig()
		}
		values[label] = strings.TrimSpace(value)
	}
	if len(values) != 8 || values["Name"] != fields[0] || values["ESSID"] != fields[1] || values["Status"] != fields[8] || values["Mode"] == "" {
		return nil, badRunningConfig()
	}
	var bands []wireless.Band
	switch values["Band"] {
	case "2.4":
		bands = []wireless.Band{wireless.Band2GHz}
	case "5.0":
		bands = []wireless.Band{wireless.Band5GHz}
	case "all":
		bands = []wireless.Band{wireless.Band2GHz, wireless.Band5GHz}
	}
	tableBands := strings.Split(fields[4], ",")
	slices.Sort(tableBands)
	if !slices.EqualFunc(bands, tableBands, func(b wireless.Band, tableBand string) bool { return string(b) == tableBand }) {
		return nil, badRunningConfig()
	}
	wlan := wireless.RunningWLANConfig{ID: values["Name"], SSID: values["ESSID"]}
	if values["Mode"] == "wpa2-psk-aes" && fields[5] == "None" && fields[6] == "WPA2-AES" && values["MPSK"] == "Disabled" && values["MPSK-local"] == "Disabled" {
		wlan.Security = wireless.WPA2
	}
	if values["Mode"] == "mpsk-local" && fields[5] == "None" && fields[6] == "WPA2-AES" && values["MPSK"] == "Disabled" && values["MPSK-local"] == "Enabled" && values["Status"] == "Enabled" && fields[3] == "employee" {
		wlan.NativeSecurity = "mpsk-local"
	}
	// Default is an independently observed policy, never a numeric VLAN.
	// NAT and other opaque WLAN attachments remain unmapped.
	if fields[7] == "Default VLAN" && values["VLAN"] == "" {
		wlan.DefaultVLAN = true
	} else if match := instantRunningVLAN.FindStringSubmatch(fields[7]); match != nil {
		vlan, err := strconv.Atoi(match[1])
		if err != nil || vlan < 1 || vlan > 4094 || values["VLAN"] != match[1] {
			return nil, badRunningConfig()
		}
		wlan.VLAN = &vlan
	}
	result := make([]wireless.RunningWLANConfig, 0, len(bands))
	for _, band := range bands {
		wlan.RadioID = radioID(band)
		result = append(result, wlan)
	}
	return result, nil
}
