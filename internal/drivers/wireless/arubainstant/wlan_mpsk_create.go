package arubainstant

import (
	"context"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cavanaug/lancontrol/internal/wireless"
)

// Draft translation for Standalone AP-515, 8.13.2.0 LSR build 95415.
// The ordinary view establishes stanza membership and role policy. Only
// after it matches do we request plaintext rows scoped to the owned roles.
const (
	instantMPSKProfileFields = ` | include ^(Name|ESSID|Band|Mode|Status|MPSK|MPSK-local)[[:space:]]*:`
	instantMPSKStructure     = `show running-config | include ^([^[:blank:]]|[[:blank:]]+(essid|opmode|rf-band|vlan|type|rule|mpsk-local|mpsk-local-passphrase)[[:blank:]]|[[:blank:]]+(enable|disable)[[:blank:]]*$)`
	instantMPSKPermit        = "rule any any match any any any permit"
)

type instantMPSKCredential struct {
	key  string
	vlan int
}

type instantMPSKCreatePlan struct {
	ssid, profile string
	keys          []instantMPSKCredential
	before        instantMPSKBaseline
}

type instantMPSKBaseline struct {
	address   netip.Addr
	serial    string
	other     []string
	structure map[string][]string
	config    wireless.RunningConfig
}

func (b instantMPSKBaseline) same(other instantMPSKBaseline) bool {
	return b.address == other.address && b.serial == other.serial && slices.Equal(b.other, other.other) &&
		maps.EqualFunc(b.structure, other.structure, slices.Equal[[]string]) && sameInstantRestoreConfig(b.config, other.config)
}

func (p instantMPSKCreatePlan) role(vlan int) string {
	// Retain 80 bits of the SSID-derived namespace while keeping native
	// access-rule names below 32 characters even with a four-digit VLAN.
	return p.profile[:24] + "-v" + strconv.Itoa(vlan)
}

func (p instantMPSKCreatePlan) roles() []int {
	var result []int
	for _, key := range p.keys {
		if !slices.Contains(result, key.vlan) {
			result = append(result, key.vlan)
		}
	}
	return result
}

type instantMPSKPublicState struct {
	SSID            string            `json:"ssid"`
	Bands           []wireless.Band   `json:"bands"`
	Security        wireless.Security `json:"security"`
	CredentialVLANs []int             `json:"credential_vlans"`
}

func (p instantMPSKCreatePlan) publicState() instantMPSKPublicState {
	state := instantMPSKPublicState{SSID: p.ssid, Bands: []wireless.Band{wireless.Band5GHz}, Security: wireless.WPA2}
	for _, k := range p.keys {
		state.CredentialVLANs = append(state.CredentialVLANs, k.vlan)
	}
	return state
}

func (p instantMPSKCreatePlan) matches(w wireless.WLAN) bool {
	if w.SSID != p.ssid || w.Security != wireless.WPA2 || instantBand(w.Bands) != "5.0" || w.VLAN != nil || len(w.Credentials) != len(p.keys) {
		return false
	}
	for i, k := range w.Credentials {
		if k.Passphrase != p.keys[i].key || k.VLAN == nil || *k.VLAN != p.keys[i].vlan {
			return false
		}
	}
	return true
}

func (p instantMPSKCreatePlan) pending() []string {
	var out []string
	for _, vlan := range p.roles() {
		out = append(out, "wlan access-rule "+p.role(vlan), "vlan "+strconv.Itoa(vlan), instantMPSKPermit, "exit")
	}
	out = append(out, "wlan mpsk-local "+p.profile)
	for i, key := range p.keys {
		out = append(out, fmt.Sprintf("mpsk-local-passphrase k%d %s %s", i+1, key.key, p.role(key.vlan)))
	}
	return append(out, "exit", "wlan ssid-profile "+p.profile, "disable", "type employee", "essid "+p.ssid,
		"opmode mpsk-local", "mpsk-local "+p.profile, "rf-band 5.0", "enable", "exit")
}

func instantMPSKCreateChange() wireless.Change {
	return wireless.Change{Resource: "wlan", Changed: true, Steps: []string{"create one managed 5 GHz WPA2 Local MPSK WLAN with the requested per-key VLANs"}}
}

// Caller holds ap.mu and has validated the typed mutation. Never derive a
// WLAN-level VLAN or silently inherit one for any supplied credential.
func (ap *AP) planInstantMPSKCreate(ctx context.Context, w wireless.WLAN) (instantMPSKCreatePlan, error) {
	if ap.verifiedOnly {
		return instantMPSKCreatePlan{}, wireless.Unsupported("Aruba Instant Local MPSK creation is draft and unavailable with verified-only")
	}
	if !instantSSIDToken.MatchString(w.SSID) || w.Security != wireless.WPA2 || instantBand(w.Bands) != "5.0" || w.VLAN != nil || len(w.Credentials) < 2 || len(w.Credentials) > 4 {
		return instantMPSKCreatePlan{}, wireless.Unsupported("Aruba Instant Local MPSK creation requires a CLI-safe SSID, WPA2, 5 GHz, two to four keys, and no WLAN-level VLAN")
	}
	plan := instantMPSKCreatePlan{ssid: w.SSID, profile: ownedInstantProfile(w.SSID)}
	for _, key := range w.Credentials {
		if key.VLAN == nil || !instantBackupKey.MatchString(key.Passphrase) {
			return instantMPSKCreatePlan{}, wireless.Unsupported("Aruba Instant Local MPSK creation requires CLI-safe passphrases with an explicit VLAN for each key")
		}
		plan.keys = append(plan.keys, instantMPSKCredential{key: key.Passphrase, vlan: *key.VLAN})
	}
	before, err := ap.instantMPSKSnapshot(ctx, plan, nil, false)
	if err != nil {
		return instantMPSKCreatePlan{}, err
	}
	plan.before = before
	return plan, nil
}

// The snapshot independently tracks loaded WLANs, active BSSes, native
// configuration namespaces/roles, and the existing private WPA2 baseline.
func (ap *AP) instantMPSKSnapshot(ctx context.Context, p instantMPSKCreatePlan, pending []string, applied bool) (instantMPSKBaseline, error) {
	var baseline instantMPSKBaseline
	bad := func() (instantMPSKBaseline, error) {
		return instantMPSKBaseline{}, instantReadUnavailable("could not verify the exact Local MPSK configuration")
	}
	if err := ap.checkInstantPending(ctx, pending); err != nil {
		return baseline, err
	}
	version, err := ap.instantRead(ctx, showVersion)
	if err != nil || !versionRE.MatchString(version) || !buildRE.MatchString(version) {
		return baseline, wireless.Unsupported("Aruba Instant Local MPSK creation requires exact AP-515 firmware build 95415")
	}
	member, bsses, _, err := ap.instantWLANBSS(ctx, p.ssid)
	if err != nil {
		return baseline, err
	}
	if member.serial == "" || member.serial != ap.serial || member.channels[0] == nil {
		return bad()
	}
	baseline.address, baseline.serial = member.address, member.serial
	raw, err := ap.instantRead(ctx, showNetwork)
	if err != nil {
		return baseline, err
	}
	columns, rows, err := table(raw, "Profile Name ")
	if err != nil || !slices.Equal(columns, instantRunningColumns) {
		return bad()
	}
	wlans, err := parseNetworks(raw, bsses)
	if err != nil {
		return bad()
	}
	var target bool
	for i, row := range rows {
		fields := spacing.Split(row, -1)
		if p.overlaps(fields[0]) || p.overlaps(fields[1]) {
			if fields[0] != p.profile || fields[1] != p.ssid || target {
				return baseline, wireless.Conflict("unmanaged_wlan", "requested WLAN overlaps an unmanaged Aruba Instant profile")
			}
			if !applied {
				return baseline, wireless.Conflict("ssid_already_exists", "a managed Aruba Instant WLAN with this exact SSID already exists")
			}
			target = true
			w := wlans[i]
			if fields[3] != "employee" || fields[7] != "Default VLAN" || fields[8] != "Enabled" || fields[11] != "Yes" || instantBand(w.Bands) != "5.0" || len(w.Instances) != 1 || w.Instances[0].Band != wireless.Band5GHz {
				return bad()
			}
			continue
		}
		fields[2] = "" // Unrelated association churn is not a config change.
		baseline.other = append(baseline.other, "network:"+strings.Join(fields, "\x00"))
	}
	if applied != target {
		return baseline, instantReadUnavailable("could not verify the Local MPSK operating profile")
	}
	for _, b := range bsses {
		if b.ssid != p.ssid {
			baseline.other = append(baseline.other, "bss:"+b.ssid+"\x00"+b.mac+"\x00"+string(b.band))
		}
	}
	slices.Sort(baseline.other)
	guard := func() error { return ap.checkInstantPending(ctx, pending) }
	if !applied {
		if err := ap.verifyInstantWLANAbsent(ctx, p.ssid, p.profile); err != nil {
			return baseline, err
		}
		baseline.config, err = ap.readBackupRunningWLANsLocked(ctx, guard)
	} else {
		if !ap.instantMPSKDetail(ctx, p) {
			return baseline, instantReadUnavailable("could not verify Local MPSK WLAN detail")
		}
		baseline.config, err = ap.readBackupRunningWLANsExcept(ctx, guard, p.profile)
	}
	if err != nil {
		if pendingErr := guard(); pendingErr != nil {
			return baseline, pendingErr
		}
		return instantMPSKBaseline{}, instantReadUnavailable("could not verify unrelated WLAN configuration and credentials")
	}
	if !slices.ContainsFunc(baseline.config.Radios, func(r wireless.RunningRadioConfig) bool {
		return r.ID == radioID(wireless.Band5GHz) && r.Band == wireless.Band5GHz
	}) {
		return bad()
	}
	raw, err = ap.instantRead(ctx, instantMPSKStructure)
	if err != nil {
		return baseline, err
	}
	structure, ok := parseInstantMPSKStructure(raw)
	if !ok {
		return baseline, instantReadUnavailable("could not parse Local MPSK stanza boundaries")
	}
	for _, w := range baseline.config.WLANs {
		if _, ok := structure["wlan ssid-profile "+w.ID]; !ok {
			return bad()
		}
	}
	if applied {
		if !p.removeVerifiedStructure(structure) {
			return baseline, instantReadUnavailable("could not verify the exact Local MPSK stanzas")
		}
	} else if pending != nil {
		// Instant materializes an empty MPSK object when the CLI mode is
		// entered, even without a commit. The locked preflight proved this
		// name was absent. Only that exact empty object may be ignored here;
		// any loaded key, role, profile or external reference still fails.
		name := "wlan mpsk-local " + p.profile
		if lines, exists := structure[name]; exists && len(lines) == 0 {
			delete(structure, name)
		}
	}
	for stanza, commands := range structure {
		name := strings.Fields(stanza)[2]
		if p.overlaps(name) || slices.ContainsFunc(commands, p.referencesOwnedName) {
			return baseline, wireless.Conflict("wlan_namespace_taken", "Aruba Instant Local MPSK profile or role namespace overlaps existing configuration")
		}
	}
	baseline.structure = structure
	if err := guard(); err != nil {
		return instantMPSKBaseline{}, err
	}
	return baseline, nil
}

func (p instantMPSKCreatePlan) overlaps(name string) bool {
	return strings.EqualFold(name, p.profile) || strings.EqualFold(name, p.ssid) || slices.ContainsFunc(p.roles(), func(v int) bool { return strings.EqualFold(name, p.role(v)) })
}

func (p instantMPSKCreatePlan) referencesOwnedName(command string) bool {
	field, args, _ := strings.Cut(command, " ")
	switch field {
	case "essid", "mpsk-local":
		return p.overlaps(args)
	case "mpsk-local-passphrase":
		return p.overlaps(command[strings.LastIndexByte(command, ' ')+1:])
	}
	return false
}

func parseInstantMPSKStructure(raw string) (map[string][]string, bool) {
	doc, ok := parseInstantConfig(raw)
	if !ok {
		return nil, false
	}
	return decodeInstantMPSKStructure(doc)
}

func decodeInstantMPSKStructure(doc []instantConfigStatement) (map[string][]string, bool) {
	stanzas := map[string][]string{}
	seen := map[string]bool{}
	for _, row := range doc {
		args := strings.Fields(row.args)
		if row.command != "wlan" || len(args) == 0 || !slices.Contains([]string{"ssid-profile", "access-rule", "mpsk-local"}, args[0]) {
			continue
		}
		if len(args) != 2 {
			return nil, false
		}
		stanza := "wlan " + strings.Join(args, " ")
		fold := strings.ToLower(stanza)
		if seen[fold] {
			return nil, false
		}
		seen[fold], stanzas[stanza] = true, nil
		for _, child := range row.children {
			value := child.args
			switch child.command {
			case "mpsk-local-passphrase":
				fields := strings.Fields(value)
				if args[0] != "mpsk-local" || len(fields) != 3 {
					return nil, false
				}
				value = fields[0] + " <key> " + fields[2]
			case "essid", "opmode", "rf-band", "vlan", "type", "rule", "mpsk-local", "enable", "disable":
			default:
				return nil, false
			}
			line := child.command
			if value != "" {
				line += " " + value
			}
			stanzas[stanza] = append(stanzas[stanza], line)
		}
	}
	for _, lines := range stanzas {
		slices.Sort(lines)
	}
	return stanzas, true
}

func (p instantMPSKCreatePlan) removeVerifiedStructure(stanzas map[string][]string) bool {
	match := func(name string, want []string) bool {
		slices.Sort(want)
		if !slices.Equal(stanzas[name], want) {
			return false
		}
		delete(stanzas, name)
		return true
	}
	if !match("wlan ssid-profile "+p.profile, []string{"enable", "type employee", "essid " + p.ssid, "opmode mpsk-local", "mpsk-local " + p.profile, "rf-band 5.0"}) {
		return false
	}
	var rows []string
	for i, k := range p.keys {
		rows = append(rows, fmt.Sprintf("mpsk-local-passphrase k%d <key> %s", i+1, p.role(k.vlan)))
	}
	if !match("wlan mpsk-local "+p.profile, rows) {
		return false
	}
	for _, v := range p.roles() {
		if !match("wlan access-rule "+p.role(v), []string{"vlan " + strconv.Itoa(v), instantMPSKPermit}) {
			return false
		}
	}
	// Instant may materialize the SSID's implicit, non-VLAN access rule.
	// Its policy is not a credential binding; never adopt an existing one.
	if rule, ok := stanzas["wlan access-rule "+p.profile]; ok {
		if len(rule) > 1 || len(rule) == 1 && rule[0] != instantMPSKPermit && rule[0] != "rule any any match any any any deny" {
			return false
		}
		delete(stanzas, "wlan access-rule "+p.profile)
	}
	return true
}

func (ap *AP) instantMPSKDetail(ctx context.Context, p instantMPSKCreatePlan) bool {
	out, err := ap.instantRead(ctx, showNetwork+" "+p.profile+instantMPSKProfileFields)
	if err != nil {
		return false
	}
	wanted := map[string]string{"Name": p.profile, "ESSID": p.ssid, "Band": "5.0", "Mode": "mpsk-local", "Status": "Enabled", "MPSK": "Disabled", "MPSK-local": "Enabled"}
	for _, line := range instantLines(out) {
		label, value, ok := strings.Cut(line, ":")
		label = strings.TrimSpace(label)
		want, known := wanted[label]
		if !ok || !known || strings.TrimSpace(value) != want {
			return false
		}
		delete(wanted, label)
	}
	return len(wanted) == 0
}

func (ap *AP) verifyInstantMPSKKeys(ctx context.Context, p instantMPSKCreatePlan) bool {
	var roles []string
	for _, v := range p.roles() {
		roles = append(roles, p.role(v))
	}
	// The opaque structure read already checked ownership and stanza membership.
	// Keep this filter short enough for the Instant regex parser with four roles.
	cmd := `show running-config no-encrypt | include ^[[:blank:]]+mpsk-local-passphrase[[:blank:]]+k[1-4][[:blank:]]+[^[:blank:]]+[[:blank:]]+(` + strings.Join(roles, "|") + `)[[:blank:]]*$`
	out, err := ap.instantRead(ctx, cmd)
	if err != nil {
		return false
	}
	lines := instantLines(out)
	if len(lines) != len(p.keys) {
		return false
	}
	want := map[string]string{}
	for i, k := range p.keys {
		want["k"+strconv.Itoa(i+1)] = k.key + " " + p.role(k.vlan)
	}
	got := map[string]string{}
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) != 4 || fields[0] != "mpsk-local-passphrase" || got[fields[1]] != "" {
			return false
		}
		got[fields[1]] = fields[2] + " " + fields[3]
	}
	return maps.Equal(want, got)
}

func (ap *AP) commitInstantMPSKCreate(ctx context.Context, p instantMPSKCreatePlan) (wireless.Change, error) {
	lock, err := lockInstantWLAN(p.before.address)
	if err != nil {
		return wireless.Change{}, err
	}
	defer lock.Unlock()
	fresh, err := ap.instantMPSKSnapshot(ctx, p, nil, false)
	if err != nil {
		return wireless.Change{}, err
	}
	if !p.before.same(fresh) {
		return wireless.Change{}, wireless.Conflict("state_changed", "Aruba Instant Local MPSK creation baseline changed; inspect the device")
	}
	change, pending := instantMPSKCreateChange(), p.pending()
	if err := ap.stageInstantWLAN(ctx, pending); err != nil {
		return change, err
	}
	fresh, err = ap.instantMPSKSnapshot(ctx, p, pending, false)
	if err != nil {
		return change, ap.instantWLANUncertain("Aruba Instant Local MPSK staging could not be verified; no commit was sent; inspect for an empty Local MPSK object")
	}
	if !p.before.same(fresh) {
		return change, ap.instantWLANUncertain("Aruba Instant Local MPSK baseline differed after staging; no commit was sent")
	}
	if err := ap.sendInstantWLANCommit(ctx); err != nil {
		return change, err
	}
	failure := "snapshot"
	for retry := 0; ; retry++ {
		after, err := ap.instantMPSKSnapshot(ctx, p, nil, true)
		switch {
		case err != nil:
			failure = "running snapshot"
			// Report only fixed, credential-free diagnostics from this reader.
			for _, detail := range []string{"could not verify unrelated WLAN configuration and credentials", "could not verify Local MPSK WLAN detail", "could not parse Local MPSK stanza boundaries", "could not verify the exact Local MPSK stanzas", "could not verify the exact Local MPSK configuration", "did not verify the active BSS table"} {
				if err.Error() == "Aruba Instant "+detail {
					failure += " (" + detail + ")"
				}
			}
		case !p.before.same(after):
			failure = "unrelated WLAN baseline"
		case !ap.verifyInstantMPSKKeys(ctx, p):
			failure = "private key-to-role bindings"
		case ap.instantPendingEmpty(ctx) != nil:
			failure = "pending state"
		default:
			change.Applied = true
			change.Verification = "running_wlan_profile_bss_and_local_mpsk_role_vlan_bindings"
			return change, nil
		}
		if retry >= 2 {
			break
		}
		select {
		case <-ctx.Done():
			return change, ap.instantWLANUncertain("Aruba Instant Local MPSK readback was interrupted; reconnect and inspect")
		case <-time.After(500 * time.Millisecond):
		}
	}
	return change, ap.instantWLANUncertain("Aruba Instant attempted Local MPSK creation but could not verify " + failure + "; reconnect and inspect")
}
