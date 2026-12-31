package arubainstant

import (
	"context"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/wireless"
)

const (
	instantKeyFilter         = ` | include ^([[:blank:]]*$|wlan[[:blank:]]+ssid-profile[[:blank:]]|[[:blank:]]+(essid|opmode|rf-band|vlan|type|wpa-passphrase)[[:blank:]]|[[:blank:]]+(enable|disable)[[:blank:]]*$)`
	instantMaskedWLANs       = "show running-config" + instantKeyFilter
	instantPrivateWLANs      = "show running-config no-encrypt" + instantKeyFilter
	instantKeyFilterWithMPSK = ` | include ^(wlan[[:blank:]]+(ssid-profile|mpsk-local|access-rule|traffic-management-profile|external-captive-portal|wired-port-profile)[[:blank:]]|[[:blank:]]+(essid|opmode|rf-band|vlan|type|wpa-passphrase)[[:blank:]]|[[:blank:]]+(enable|disable)[[:blank:]]*$)`
)

// Keep the initial credential scope to unquoted, CLI-safe passphrases. The
// same bytes must eventually be accepted by a guarded restore writer.
var (
	instantBackupKey = regexp.MustCompile(`^[A-Za-z0-9_.-]{8,63}$`)
	// The qualified firmware emits both lengths in the ordinary running
	// view. A short hex value can also be a literal PSK, so require a
	// different value from the explicit plaintext view below.
	instantBackupMask = regexp.MustCompile(`^(?:[0-9A-Fa-f]{48}|[0-9A-Fa-f]{128})$`)
)

type instantKeyProfile struct {
	ssid, mode, band, vlan, kind, status string
	key                                  string
}

func badInstantKeyProjection() error {
	return wireless.OperationFailed("Aruba Instant did not return a consistent running WLAN credential projection")
}

// parseInstantKeyProfiles processes only the native allowlisted projection.
// Stock blank lines delimit WLAN stanzas, including the last one. An
// allowlisted non-key field can occur in another stanza; a key there is
// never accepted. Neither output nor request data is used in diagnostics.
func parseInstantKeyProfiles(raw string) (map[string]instantKeyProfile, error) {
	return parseInstantKeyProfilesExcept(raw, "")
}

func parseInstantKeyProfilesExcept(raw, excludeMPSK string) (map[string]instantKeyProfile, error) {
	profiles := map[string]instantKeyProfile{}
	var id string
	var p instantKeyProfile
	finish := func() bool {
		if id == "" {
			return true
		}
		if id == excludeMPSK {
			if p.mode != "mpsk-local" || p.key != "" || p.vlan != "" || p.status != "enable" || p.band != "5.0" || p.kind != "employee" || !instantSSIDToken.MatchString(p.ssid) {
				return false
			}
			id, p = "", instantKeyProfile{}
			return true
		}
		if p.ssid == "" || p.mode == "" || p.band == "" || p.kind == "" || p.status == "" || p.key == "" {
			return false
		}
		profiles[id] = p
		id, p = "", instantKeyProfile{}
		return true
	}
	seen := map[string]bool{}
	for line := range strings.SplitSeq(raw, "\n") {
		if strings.TrimSpace(line) == "" {
			if !finish() {
				return nil, badInstantKeyProjection()
			}
			continue
		}
		if name, ok := strings.CutPrefix(line, "wlan ssid-profile "); ok {
			fold := strings.ToLower(name)
			if excludeMPSK == "" && id != "" || !finish() || seen[fold] || !instantRunningProfileToken.MatchString(name) {
				return nil, badInstantKeyProjection()
			}
			id, seen[fold] = name, true
			continue
		}
		if excludeMPSK != "" && strings.HasPrefix(line, "wlan ") && line[0] != ' ' && line[0] != '	' {
			if !finish() {
				return nil, badInstantKeyProjection()
			}
			continue
		}
		field, value, _ := strings.Cut(strings.TrimLeft(line, " 	"), " ")
		var dst *string
		switch field {
		case "essid":
			dst = &p.ssid
		case "opmode":
			dst = &p.mode
		case "rf-band":
			dst = &p.band
		case "vlan":
			dst = &p.vlan
		case "type":
			dst = &p.kind
		case "wpa-passphrase":
			dst = &p.key
		case "enable", "disable":
			if value != "" {
				return nil, badInstantKeyProjection()
			}
			dst, value = &p.status, field
		default:
			return nil, badInstantKeyProjection()
		}
		if line[0] != ' ' && line[0] != '\t' || value == "" || value != strings.TrimSpace(value) {
			return nil, badInstantKeyProjection()
		}
		if id == "" {
			if field == "wpa-passphrase" {
				return nil, badInstantKeyProjection()
			}
			continue
		}
		if *dst != "" {
			return nil, badInstantKeyProjection()
		}
		*dst = value
	}
	// The transport strips trailing newlines, so the final WLAN can end
	// at EOF when there are no later matching lines.
	if !finish() {
		return nil, badInstantKeyProjection()
	}
	if excludeMPSK != "" && !seen[strings.ToLower(excludeMPSK)] {
		return nil, badInstantKeyProjection()
	}
	return profiles, nil
}

func instantKeyProfilesMatch(config wireless.RunningConfig, profiles map[string]instantKeyProfile) bool {
	bands := map[string][]wireless.Band{}
	radios := map[string]wireless.Band{}
	for _, r := range config.Radios {
		radios[r.ID] = r.Band
	}
	for _, w := range config.WLANs {
		p, ok := profiles[w.ID]
		vlan := ""
		if w.VLAN != nil && !w.DefaultVLAN && *w.VLAN >= 1 && *w.VLAN <= 4094 {
			vlan = strconv.Itoa(*w.VLAN)
		} else if w.VLAN != nil || !w.DefaultVLAN {
			return false
		}
		if !ok || w.Security != wireless.WPA2 || p.ssid != w.SSID || p.mode != "wpa2-psk-aes" || p.vlan != vlan || p.kind != "employee" || p.status != "enable" {
			return false
		}
		bands[w.ID] = append(bands[w.ID], radios[w.RadioID])
	}
	if len(profiles) != len(bands) {
		return false
	}
	for id, b := range bands {
		if native := instantBand(b); native == "" || native != profiles[id].band {
			return false
		}
	}
	return true
}

// RunningConfigForBackup is used only for file export and guarded restore,
// never for ordinary display or the automation API.
func (ap *AP) RunningConfigForBackup(ctx context.Context) (wireless.RunningConfig, error) {
	return ap.readBackupRunningWLANs(ctx)
}

func (ap *AP) readBackupRunningWLANs(ctx context.Context) (wireless.RunningConfig, error) {
	ap.mu.Lock()
	defer ap.mu.Unlock()
	return ap.readBackupRunningWLANsLocked(ctx, nil)
}

// Caller holds ap.mu. A non-nil pendingCheck is used only by restore to
// verify its own staged delta while confirming that running state is intact.
func (ap *AP) readBackupRunningWLANsLocked(ctx context.Context, pendingCheck func() error) (wireless.RunningConfig, error) {
	return ap.readBackupRunningWLANsExcept(ctx, pendingCheck, "")
}

// The exception is private to post-create verification. The caller independently
// verifies the exact owned Local MPSK profile, bindings and BSS. Backup/restore
// must continue to reject this security mode rather than omit it from the file.
func (ap *AP) readBackupRunningWLANsExcept(ctx context.Context, pendingCheck func() error, excludeMPSK string) (wireless.RunningConfig, error) {
	if reason := ap.OperatingModeRestriction(); reason != "" {
		return wireless.RunningConfig{}, wireless.Unsupported(reason)
	}
	if pendingCheck == nil {
		pendingCheck = func() error { return ap.instantPendingEmpty(ctx) }
	}
	if err := pendingCheck(); err != nil {
		return wireless.RunningConfig{}, err
	}
	config, err := ap.readRunningConfig(ctx)
	if err != nil {
		return wireless.RunningConfig{}, err
	}
	config, ok := withoutInstantMPSK(config, excludeMPSK)
	if !ok {
		return wireless.RunningConfig{}, badInstantKeyProjection()
	}
	for _, w := range config.WLANs {
		if w.Security != wireless.WPA2 || w.VLAN == nil && !w.DefaultVLAN {
			return wireless.RunningConfig{}, wireless.Unsupported("Aruba Instant backup requires enabled WPA2 WLANs with a verified VLAN policy")
		}
	}
	if len(config.WLANs) == 0 && excludeMPSK == "" {
		return config, nil
	}
	maskedCommand, privateCommand := instantMaskedWLANs, instantPrivateWLANs
	if excludeMPSK != "" {
		maskedCommand = "show running-config" + instantKeyFilterWithMPSK
		privateCommand = "show running-config no-encrypt" + instantKeyFilterWithMPSK
	}
	masked, err := ap.command(ctx, "Read masked WLAN keys", maskedCommand)
	if err != nil {
		return wireless.RunningConfig{}, badInstantKeyProjection()
	}
	prior, err := parseInstantKeyProfilesExcept(masked, excludeMPSK)
	if err != nil || !instantKeyProfilesMatch(config, prior) {
		return wireless.RunningConfig{}, badInstantKeyProjection()
	}
	for _, p := range prior {
		if !instantBackupMask.MatchString(p.key) {
			return wireless.RunningConfig{}, badInstantKeyProjection()
		}
	}
	plain, err := ap.command(ctx, "Read WLAN keys", privateCommand)
	if err != nil {
		return wireless.RunningConfig{}, badInstantKeyProjection()
	}
	profiles, err := parseInstantKeyProfilesExcept(plain, excludeMPSK)
	if err != nil || !instantKeyProfilesMatch(config, profiles) {
		return wireless.RunningConfig{}, badInstantKeyProjection()
	}
	for id, p := range profiles {
		m := prior[id]
		if p.key == m.key || !instantBackupKey.MatchString(p.key) {
			return wireless.RunningConfig{}, badInstantKeyProjection()
		}
		p.key, m.key = "", ""
		if p != m {
			return wireless.RunningConfig{}, badInstantKeyProjection()
		}
	}
	after, err := ap.readRunningConfig(ctx)
	after, ok = withoutInstantMPSK(after, excludeMPSK)
	if err != nil || !ok || !reflect.DeepEqual(config, after) {
		return wireless.RunningConfig{}, badInstantKeyProjection()
	}
	if err := pendingCheck(); err != nil {
		return wireless.RunningConfig{}, err
	}
	for i := range config.WLANs {
		w := &config.WLANs[i]
		w.Credentials = []wireless.RunningCredential{{Passphrase: profiles[w.ID].key}}
		w.CredentialCount = new(1)
		w.CredentialPolicyKnown = true
	}
	return config, nil
}

func withoutInstantMPSK(config wireless.RunningConfig, exclude string) (wireless.RunningConfig, bool) {
	if exclude == "" {
		return config, true
	}
	var rest []wireless.RunningWLANConfig
	count := 0
	for _, wlan := range config.WLANs {
		if wlan.ID != exclude {
			rest = append(rest, wlan)
			continue
		}
		count++
		if wlan.RadioID != radioID(wireless.Band5GHz) || wlan.Security != "" || wlan.VLAN != nil || !wlan.DefaultVLAN {
			return wireless.RunningConfig{}, false
		}
	}
	config.WLANs = rest
	return config, count == 1
}
