package arubainstant

import (
	"context"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/wireless"
)

const instantDisplayKeyFilter = ` | include ^(wlan[[:blank:]]|[[:blank:]]+(essid|opmode|mpsk-local|mpsk-local-passphrase|wpa-passphrase|vlan|rf-band)[[:blank:]])`

var _ wireless.RunningConfigSecretsReader = (*AP)(nil)

type instantDisplayKeyRow struct {
	id, value, role string
}

type instantDisplayPolicy struct {
	stanzas map[string][]string
	keys    map[string][]instantDisplayKeyRow
}

// RunningConfigWithSecrets serves the shared CLI display policy. File copy
// and mutation verification continue to use their stricter, separate readers.
func (ap *AP) RunningConfigWithSecrets(ctx context.Context) (wireless.RunningConfig, error) {
	ap.mu.Lock()
	defer ap.mu.Unlock()
	bad := badInstantKeyProjection
	member, err := ap.displayMember(ctx)
	if err != nil {
		return wireless.RunningConfig{}, err
	}
	summary, err := ap.command(ctx, "List WLANs", showNetwork)
	if err != nil {
		return wireless.RunningConfig{}, err
	}
	masked, ok := ap.readInstantDisplayPolicy(ctx, false)
	if !ok {
		return wireless.RunningConfig{}, bad()
	}
	config, err := projectInstantWLANProfiles(summary, masked.stanzas)
	if err != nil {
		return wireless.RunningConfig{}, err
	}
	ap.appendRunningRadios(ctx, member, &config)
	if len(config.WLANs) == 0 && len(masked.keys) == 0 {
		return config, ctx.Err()
	}
	if _, ok := instantDisplayConfig(config, masked, false); !ok {
		return wireless.RunningConfig{}, bad()
	}
	// The identical native projection includes every displayed WLAN field.
	// Compare those stanzas and key identities directly; do not repeat an
	// independent per-SSID scan or RF probe after reading credentials.
	plain, ok := ap.readInstantDisplayPolicy(ctx, true)
	if !ok || !reflect.DeepEqual(masked.stanzas, plain.stanzas) || !sameInstantDisplayKeyRows(masked.keys, plain.keys) {
		return wireless.RunningConfig{}, bad()
	}
	confirmed, ok := instantDisplayConfig(config, plain, true)
	if !ok {
		return wireless.RunningConfig{}, bad()
	}
	return confirmed, ctx.Err()
}

func sameInstantDisplayKeyRows(masked, plain map[string][]instantDisplayKeyRow) bool {
	if len(masked) != len(plain) {
		return false
	}
	for stanza, keys := range masked {
		if !slices.EqualFunc(keys, plain[stanza], func(a, b instantDisplayKeyRow) bool {
			return a.id == b.id && a.role == b.role && a.value != b.value
		}) {
			return false
		}
	}
	return true
}

func (ap *AP) readInstantDisplayPolicy(ctx context.Context, private bool) (instantDisplayPolicy, bool) {
	cmd := "show running-config"
	if private {
		cmd += " no-encrypt"
	}
	raw, err := ap.command(ctx, "Read WLAN key display", cmd+instantDisplayKeyFilter)
	if err != nil {
		return instantDisplayPolicy{}, false
	}
	doc, ok := parseInstantConfig(raw)
	if !ok {
		return instantDisplayPolicy{}, false
	}
	policy := instantDisplayPolicy{keys: make(map[string][]instantDisplayKeyRow)}
	for i := range doc {
		row := &doc[i]
		if row.command != "wlan" {
			return instantDisplayPolicy{}, false
		}
		stanza := "wlan " + strings.Join(strings.Fields(row.args), " ")
		shape := row.children[:0]
		for _, child := range row.children {
			fields := strings.Fields(child.args)
			var key instantDisplayKeyRow
			switch child.command {
			case "wpa-passphrase":
				if !strings.HasPrefix(stanza, "wlan ssid-profile ") || len(fields) != 1 {
					return instantDisplayPolicy{}, false
				}
				key = instantDisplayKeyRow{id: "shared", value: fields[0]}
			case "mpsk-local-passphrase":
				if !strings.HasPrefix(stanza, "wlan mpsk-local ") || len(fields) != 3 || !instantRunningProfileToken.MatchString(fields[0]) || !instantRunningProfileToken.MatchString(fields[2]) {
					return instantDisplayPolicy{}, false
				}
				key = instantDisplayKeyRow{id: fields[0], value: fields[1], role: fields[2]}
			default:
				shape = append(shape, child)
				continue
			}
			valid := instantBackupMask.MatchString(key.value)
			if key.role != "" {
				valid = instantMPSKMask.MatchString(key.value)
			}
			if private {
				valid = instantBackupKey.MatchString(key.value)
			}
			if !valid || slices.ContainsFunc(policy.keys[stanza], func(old instantDisplayKeyRow) bool { return strings.EqualFold(old.id, key.id) }) {
				return instantDisplayPolicy{}, false
			}
			policy.keys[stanza] = append(policy.keys[stanza], key)
		}
		row.children = shape
	}
	policy.stanzas, ok = decodeInstantMPSKStructure(doc)
	return policy, ok
}

func instantDisplayConfig(config wireless.RunningConfig, policy instantDisplayPolicy, private bool) (wireless.RunningConfig, bool) {
	config.WLANs = slices.Clone(config.WLANs)
	bands := make(map[string][]wireless.Band)
	for _, w := range config.WLANs {
		for _, r := range config.Radios {
			if w.RadioID == r.ID {
				bands[w.ID] = append(bands[w.ID], r.Band)
			}
		}
	}
	seen := make(map[string]bool)
	for i := range config.WLANs {
		w := &config.WLANs[i]
		profile := "wlan ssid-profile " + w.ID
		stanza := policy.stanzas[profile]
		ssid, ssidOK := instantMPSKInventoryValue(stanza, "essid ")
		opmode, modeOK := instantMPSKInventoryValue(stanza, "opmode ")
		band, bandOK := instantMPSKInventoryValue(stanza, "rf-band ")
		if !ssidOK || ssid != w.SSID || !modeOK || !bandOK || band != instantBand(bands[w.ID]) {
			return wireless.RunningConfig{}, false
		}
		vlan, hasVLAN := instantMPSKInventoryValue(stanza, "vlan ")
		if w.VLAN == nil && (!w.DefaultVLAN || hasVLAN || slices.ContainsFunc(stanza, func(s string) bool { return strings.HasPrefix(s, "vlan ") })) || w.VLAN != nil && (!hasVLAN || vlan != strconv.Itoa(*w.VLAN)) {
			return wireless.RunningConfig{}, false
		}
		keyStanza := profile
		switch {
		case w.Security == wireless.WPA2 && opmode == "wpa2-psk-aes":
			if len(policy.keys[profile]) != 1 {
				return wireless.RunningConfig{}, false
			}
		case w.Security == "" && w.NativeSecurity == "mpsk-local" && opmode == "mpsk-local" && w.DefaultVLAN:
			group, ok := instantMPSKInventoryValue(stanza, "mpsk-local ")
			keyStanza = "wlan mpsk-local " + group
			if !ok || !instantRunningProfileToken.MatchString(group) || len(policy.keys[keyStanza]) < 2 {
				return wireless.RunningConfig{}, false
			}
			w.Security, w.NativeSecurity, w.PPSK = wireless.WPA2, "", true
		default:
			return wireless.RunningConfig{}, false
		}
		seen[keyStanza] = true
		keys := policy.keys[keyStanza]
		w.CredentialCount, w.CredentialPolicyKnown = new(len(keys)), true
		vids := map[int]bool{}
		for _, k := range keys {
			credential := wireless.RunningCredential{ID: k.id, Passphrase: k.value}
			if w.PPSK {
				role := policy.stanzas["wlan access-rule "+k.role]
				vlan, ok := instantMPSKInventoryValue(role, "vlan ")
				vid, valid := instantVLANNumber(vlan, 1, 4094)
				if !ok || !valid {
					return wireless.RunningConfig{}, false
				}
				credential.VLAN, vids[vid] = &vid, true
			}
			if private {
				w.Credentials = append(w.Credentials, credential)
			}
		}
		for v := range vids {
			w.CredentialVLANs = append(w.CredentialVLANs, v)
		}
		slices.Sort(w.CredentialVLANs)
	}
	return config, len(seen) == len(policy.keys)
}
