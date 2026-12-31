package arubainstant

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/wireless"
	"github.com/gofrs/flock"
)

const (
	instantPending      = "show uncommitted-config"
	instantConfigBanner = `We now support CLI commit model, please type "commit apply" for configuration to take effect`
)

var (
	instantSSIDToken       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,31}$`)
	instantCredentialField = regexp.MustCompile(`^[0-9A-Fa-f]{16,256}$`)
)

var _ wireless.Mutator = (*AP)(nil)

// The reserved native profile namespace matches the ESSID, not a BSSID or a
// display label. Never adopt a WLAN because its ESSID alone happens to match.
func ownedInstantProfile(ssid string) string {
	sum := sha256.Sum256([]byte(ssid))
	return fmt.Sprintf("lcw-%x", sum[:12])
}

func instantBand(bands []wireless.Band) string {
	if len(bands) == 1 {
		switch bands[0] {
		case wireless.Band2GHz:
			return "2.4"
		case wireless.Band5GHz:
			return "5.0"
		}
	}
	if len(bands) == 2 && slices.Contains(bands, wireless.Band2GHz) && slices.Contains(bands, wireless.Band5GHz) {
		return "all"
	}
	return ""
}

type instantWLANState struct {
	address            netip.Addr
	other              []string
	otherSecuredActive bool
	// Target-only state; never keep the AP's opaque passphrase text.
	band, role, vlanType string
	vlan, clients        int
}

func (s instantWLANState) equal(other instantWLANState) bool {
	return s.address == other.address && slices.Equal(s.other, other.other) &&
		s.band == other.band && s.rolesAndVLANEqual(other) && s.clients == other.clients
}

func (s instantWLANState) rolesAndVLANEqual(other instantWLANState) bool {
	return s.role == other.role && s.vlan == other.vlan && s.vlanType == other.vlanType
}

func (ap *AP) instantRead(ctx context.Context, cmd string) (string, error) {
	out, err := ap.command(ctx, "Read WLAN", cmd)
	if err != nil {
		return "", wireless.OperationFailed("Aruba Instant did not return a complete WLAN guard response")
	}
	return out, nil
}

func (ap *AP) instantPendingEmpty(ctx context.Context) error {
	out, err := ap.instantRead(ctx, instantPending)
	if err != nil {
		return err
	}
	if strings.TrimSpace(out) != "" {
		return wireless.Conflict("pending_configuration", "Aruba Instant has pending CLI configuration; no mutation was attempted")
	}
	return nil
}

// Guard diagnostics use fixed descriptions and allowlisted field labels only.
// Do not return native responses, commands, or received field values.
func instantReadUnavailable(guard string) error {
	return wireless.OperationFailed("Aruba Instant " + guard)
}

func (ap *AP) instantWLANBSS(ctx context.Context, ssid string) (localAP, []activeBSS, int, error) {
	mode, err := readMode(ctx, ap.ssh)
	if err != nil || mode != "Standalone" || mode != ap.mode {
		return localAP{}, nil, 0, instantReadUnavailable("did not verify Standalone mode")
	}
	raw, err := ap.instantRead(ctx, showAPs)
	if err != nil {
		return localAP{}, nil, 0, err
	}
	member, err := parseLocalAP(raw)
	if err != nil || member.name != ap.id.Hostname || !member.address.Is4() {
		return localAP{}, nil, 0, instantReadUnavailable("did not verify the local AP identity")
	}
	raw, err = ap.instantRead(ctx, showBSS)
	if err != nil {
		return localAP{}, nil, 0, err
	}
	bsses, err := parseBSS(raw, member)
	if err != nil {
		return localAP{}, nil, 0, instantReadUnavailable("did not verify the active BSS table")
	}
	// parseBSS already checked the table shape and every row. Count target
	// associations from that same reply, without collecting the station list.
	_, rows, _ := table(raw, "bss ")
	clients := 0
	for _, row := range rows {
		if m := bssPattern.FindStringSubmatch(row); len(m) > 0 && m[2] == ssid {
			n, err := strconv.Atoi(m[8])
			if err != nil || n > 4096 {
				return localAP{}, nil, 0, instantReadUnavailable("did not verify the active BSS client count")
			}
			clients += n
		}
	}
	return member, bsses, clients, nil
}

func (ap *AP) instantWLANState(ctx context.Context, ssid, profile string) (s instantWLANState, err error) {
	version, err := ap.instantRead(ctx, showVersion)
	if err != nil || !versionRE.MatchString(version) || !buildRE.MatchString(version) {
		return s, wireless.Unsupported("Aruba Instant WLAN mutation requires exact AP-515 firmware build 95415")
	}
	member, bsses, bssClients, err := ap.instantWLANBSS(ctx, ssid)
	if err != nil {
		return s, err
	}
	s.address = member.address
	network, err := ap.instantRead(ctx, showNetwork)
	if err != nil {
		return s, err
	}
	wlans, err := parseNetworks(network, bsses)
	if err != nil {
		return s, instantReadUnavailable("did not verify the WLAN summary against the active BSS table")
	}
	cols, rows, err := table(network, "Profile Name ")
	if err != nil || len(cols) != 14 || len(rows) != len(wlans) || cols[13] != "MBSSID Group Profile" {
		return s, instantReadUnavailable("did not verify the exact WLAN summary table layout")
	}
	var target []string
	profiles := make(map[string]bool, len(rows))
	for _, row := range rows {
		fields := spacing.Split(row, -1)
		fold := strings.ToLower(fields[0])
		if profiles[fold] || fields[0] == "" {
			return s, instantReadUnavailable("did not verify unique WLAN profile names")
		}
		profiles[fold] = true
		if strings.EqualFold(fields[0], profile) || strings.EqualFold(fields[1], ssid) ||
			strings.EqualFold(fields[0], ssid) || strings.EqualFold(fields[1], profile) {
			if target != nil || fields[0] != profile || fields[1] != ssid {
				return s, wireless.Conflict("unmanaged_wlan", "requested WLAN overlaps an unmanaged Aruba Instant profile")
			}
			target = fields
		} else {
			if fields[5] == "None" && fields[6] == "WPA2-AES" && fields[8] == "Enabled" && fields[11] == "Yes" && slices.ContainsFunc(bsses, func(b activeBSS) bool { return b.ssid == fields[1] }) {
				s.otherSecuredActive = true
			}
			fields[2] = "" // Client churn outside the target is not a configuration change.
			s.other = append(s.other, "network:"+strings.Join(fields, "\x00"))
		}
	}
	for _, b := range bsses {
		if b.ssid != ssid {
			s.other = append(s.other, "bss:"+b.ssid+"\x00"+b.mac+"\x00"+string(b.band))
		}
	}
	slices.Sort(s.other)
	if target == nil {
		return s, &wireless.Failure{Code: "not_found", Message: "no managed Aruba Instant WLAN has this exact SSID"}
	}
	s.clients, err = strconv.Atoi(target[2])
	if err != nil || s.clients < 0 {
		return s, instantReadUnavailable("did not verify the WLAN summary client count")
	}
	if s.clients != bssClients {
		return s, instantReadUnavailable("WLAN summary and BSS client counts disagree")
	}
	for _, field := range []struct {
		index int
		want  string
	}{
		{3, "employee"}, {5, "None"}, {6, "WPA2-AES"}, {8, "Enabled"},
		{9, "-"}, {10, "Default"}, {11, "Yes"}, {13, "N/A"},
	} {
		if target[field.index] != field.want {
			label := cols[field.index]
			return s, instantReadUnavailable("WLAN summary did not verify the " + label + " field")
		}
	}
	if !strings.HasPrefix(target[7], "VLAN ") {
		return s, wireless.Unsupported("Aruba Instant WLAN mutation requires an existing numeric VLAN binding")
	}
	s.vlan, err = strconv.Atoi(strings.TrimPrefix(target[7], "VLAN "))
	if err != nil || s.vlan < 1 || s.vlan > 4094 {
		return s, instantReadUnavailable("did not verify the numeric WLAN VLAN binding")
	}
	for _, w := range wlans {
		if w.SSID != ssid {
			continue
		}
		s.band = instantBand(w.Bands)
		seen := map[wireless.Band]bool{}
		for _, inst := range w.Instances {
			if seen[inst.Band] {
				return s, instantReadUnavailable("reported multiple target BSSes for one WLAN band")
			}
			seen[inst.Band] = true
		}
		if s.band == "" || len(seen) != len(w.Bands) {
			return s, instantReadUnavailable("did not verify one active BSS on each configured target band")
		}
	}
	if s.band == "" {
		return s, instantReadUnavailable("did not verify the target WLAN band")
	}
	if err := ap.instantProfileDetail(ctx, ssid, profile, &s); err != nil {
		return s, err
	}
	acl, err := ap.instantRead(ctx, "show access-rule "+profile)
	if err != nil || !instantAccessRuleComplete(acl) {
		return s, instantReadUnavailable("did not verify the target WLAN access rule")
	}
	s.role = strings.TrimSpace(acl)
	return s, nil
}

func instantAccessRuleComplete(out string) bool {
	// Stock CLI emits ACL metadata before the rule table. Validate the table
	// framing but retain the whole response for the readback comparison.
	lines := instantLines(out)
	i := slices.Index(lines, "Access Rules")
	return i >= 0 && len(lines)-i >= 5 && !slices.Contains(lines[i+1:], "Access Rules") &&
		divider.MatchString(lines[i+1]) && !divider.MatchString(lines[i+2]) &&
		divider.MatchString(lines[i+3]) && !divider.MatchString(lines[i+4])
}

func instantDetailKV(line string) (string, string) {
	line = strings.TrimSpace(line)
	pair := spacing.Split(line, 2)
	if len(pair) == 2 && !strings.HasPrefix(pair[1], ":") {
		return strings.ToLower(pair[0]), strings.TrimSpace(pair[1])
	}
	label, value, _ := strings.Cut(line, ":")
	return strings.ToLower(strings.TrimSpace(label)), strings.TrimSpace(value)
}

func (ap *AP) instantProfileDetail(ctx context.Context, ssid, profile string, s *instantWLANState) error {
	// Only the exact managed profile; never collect another WLAN's detail.
	detail, err := ap.instantRead(ctx, "show network "+profile)
	if err != nil {
		return err
	}
	want := map[string]string{"name": profile, "essid": ssid, "status": "enabled", "mode": "wpa2-psk-aes",
		"band": s.band, "type": "employee", "vlan": strconv.Itoa(s.vlan), "mpsk": "disabled", "mpsk-local": "disabled"}
	seen := map[string]bool{}
	for _, line := range strings.Split(detail, "\n") {
		label, value := instantDetailKV(line)
		if label == "mpsk local" {
			label = "mpsk-local"
		}
		switch {
		case label == "passphrase":
			if seen[label] || !instantCredentialField.MatchString(value) {
				return instantReadUnavailable("WLAN detail did not verify the passphrase field")
			}
			seen[label] = true
		case label == "vlan type":
			s.vlanType = value
			if s.vlanType == "" {
				return instantReadUnavailable("WLAN detail did not verify the VLAN Type field")
			}
			if !seen["passphrase"] {
				return instantReadUnavailable("WLAN detail is missing the passphrase field")
			}
			for _, field := range []string{"name", "essid", "status", "mode", "band", "type", "vlan", "mpsk", "mpsk-local"} {
				if !seen[field] {
					return instantReadUnavailable("WLAN detail is missing the " + field + " field")
				}
			}
			return nil
		default:
			if expected, relevant := want[label]; relevant {
				// Stock status and MPSK flags are title-cased on the AP. Other
				// fields stay exact, including the owned profile name and ESSID.
				if label == "status" || label == "mpsk" || label == "mpsk-local" {
					value = strings.ToLower(value)
				}
				if seen[label] || value != expected {
					return instantReadUnavailable("WLAN detail did not verify the " + label + " field")
				}
				seen[label] = true
			}
		}
	}
	return instantReadUnavailable("WLAN detail is missing the VLAN Type field")
}

func lockInstantWLAN(address netip.Addr) (*flock.Flock, error) {
	dir, err := switches.ApplyLockDir()
	if err != nil || os.MkdirAll(dir, 0700) != nil {
		return nil, wireless.OperationFailed("could not initialize the Aruba Instant apply lock")
	}
	lock := flock.New(filepath.Join(dir, "arubainstant-"+address.String()+".lock"))
	locked, err := lock.TryLock()
	if err != nil {
		return nil, wireless.OperationFailed("could not take the Aruba Instant apply lock")
	}
	if !locked {
		return nil, wireless.Conflict("apply_in_progress", "another Aruba Instant apply is in progress")
	}
	return lock, nil
}

// SupportsWLANEditor is false because the shared editor assumes a single
// band and offers provisioning, not just the qualified API operations.
func (*AP) SupportsWLANEditor() bool { return false }

// Mutate supports narrowly qualified changes to managed WPA2 WLANs.
// Native staging is session-local, with no external compare-and-swap.
func (ap *AP) Mutate(ctx context.Context, req wireless.Mutation, apply bool) (wireless.Change, error) {
	ap.mu.Lock()
	defer ap.mu.Unlock()
	if req.Operation == wireless.CreateWLAN {
		if err := req.Validate(); err != nil {
			return wireless.Change{}, err
		}
		if reason := ap.OperatingModeRestriction(); reason != "" {
			return wireless.Change{}, wireless.Unsupported(reason)
		}
		if len(req.WLAN.Credentials) > 1 {
			plan, err := ap.planInstantMPSKCreate(ctx, *req.WLAN)
			if err != nil {
				return wireless.Change{}, err
			}
			if !apply {
				return instantMPSKCreateChange(), nil
			}
			return ap.commitInstantMPSKCreate(ctx, plan)
		}
		plan, err := ap.planInstantCreate(ctx, *req.WLAN)
		if err != nil {
			return wireless.Change{}, err
		}
		if !apply {
			return instantCreateChange(), nil
		}
		return ap.commitInstantCreate(ctx, plan)
	}
	if req.Operation == wireless.UpdateWLAN && req.WLAN != nil && req.WLAN.Credentials != nil {
		plan, err := ap.planInstantKeyUpdate(ctx, req)
		if err != nil || !apply || !plan.wlan.change.Changed {
			return plan.wlan.change, err
		}
		return ap.commitInstantKeyUpdate(ctx, plan)
	}
	plan, err := ap.planInstantWLAN(ctx, req)
	if err != nil || !apply || !plan.change.Changed {
		return plan.change, err
	}
	return ap.commitInstantWLAN(ctx, plan)
}

type instantWLANPlan struct {
	ssid, profile, band string
	before              instantWLANState
	change              wireless.Change
}

func (ap *AP) planInstantWLAN(ctx context.Context, req wireless.Mutation) (instantWLANPlan, error) {
	var plan instantWLANPlan
	if err := req.Validate(); err != nil {
		return plan, err
	}
	if reason := ap.OperatingModeRestriction(); reason != "" {
		return plan, wireless.Unsupported(reason)
	}
	deleting := req.Operation == wireless.DeleteWLAN
	if !deleting && (req.Operation != wireless.UpdateWLAN || req.WLAN.Security != wireless.WPA2 || req.WLAN.Credentials != nil) {
		return plan, wireless.Unsupported("Aruba Instant only qualifies managed WPA2 WLAN deletion and band updates with credentials omitted")
	}
	if !instantSSIDToken.MatchString(req.SSID) {
		return plan, wireless.Unsupported("Aruba Instant WLAN writes require a CLI-safe SSID")
	}
	band := ""
	if !deleting {
		band = instantBand(req.WLAN.Bands)
		if band == "" {
			return plan, wireless.Unsupported("Aruba Instant WLAN updates require 2.4 GHz, 5 GHz, or both bands")
		}
	}
	profile := ownedInstantProfile(req.SSID)
	if err := ap.instantPendingEmpty(ctx); err != nil {
		return plan, err
	}
	before, err := ap.instantWLANState(ctx, req.SSID, profile)
	if err != nil {
		if deleting && instantWLANNotFound(err) {
			if err := ap.verifyInstantWLANAbsent(ctx, req.SSID, profile); err != nil {
				return plan, err
			}
			return instantWLANPlan{ssid: req.SSID, profile: profile, before: before, change: wireless.Change{Resource: "wlan"}}, nil
		}
		return plan, err
	}
	if !deleting && req.WLAN.VLAN != nil && *req.WLAN.VLAN != before.vlan {
		return plan, wireless.Unsupported("Aruba Instant WLAN updates cannot change the VLAN binding")
	}
	plan = instantWLANPlan{ssid: req.SSID, profile: profile, band: band, before: before, change: wireless.Change{Resource: "wlan"}}
	if before.band == band {
		return plan, nil // Credentials were explicitly omitted, not compared.
	}
	if before.clients != 0 {
		return instantWLANPlan{}, wireless.Conflict("associated_clients", "Aruba Instant WLAN has associated clients")
	}
	if deleting {
		if !before.otherSecuredActive {
			return instantWLANPlan{}, wireless.Conflict("last_secured_wlan", "Aruba Instant requires another active WPA2 WLAN before deletion")
		}
		if err := ap.verifyInstantRuleAbsent(ctx, req.SSID); err != nil {
			return instantWLANPlan{}, err
		}
	}
	plan.change.Changed = true
	plan.change.Steps = []string{"change only the managed WLAN band"}
	if deleting {
		plan.change.Steps = []string{"delete only the managed WLAN and verify removal of its native access rule"}
	}
	return plan, nil
}

// commitInstantWLAN revalidates the preview baseline under the same lock
// used for all Aruba WLAN applies. Caller also holds ap.mu.
func (ap *AP) commitInstantWLAN(ctx context.Context, plan instantWLANPlan) (wireless.Change, error) {
	lock, err := lockInstantWLAN(plan.before.address)
	if err != nil {
		return wireless.Change{}, err
	}
	defer lock.Unlock()
	fresh, err := ap.instantWLANState(ctx, plan.ssid, plan.profile)
	if err != nil || !plan.before.equal(fresh) {
		return wireless.Change{}, wireless.Conflict("state_changed", "Aruba Instant WLAN baseline changed before staging; inspect the device")
	}
	if err := ap.instantPendingEmpty(ctx); err != nil {
		return wireless.Change{}, err
	}
	return ap.applyInstantWLAN(ctx, plan, nil)
}

func instantWLANNotFound(err error) bool {
	var failure *wireless.Failure
	return errors.As(err, &failure) && failure.Code == "not_found"
}

func (ap *AP) verifyInstantRuleAbsent(ctx context.Context, name string) error {
	out, err := ap.instantRead(ctx, "show access-rule "+name)
	if err != nil {
		return err
	}
	if !strings.EqualFold(strings.TrimSpace(out), "Access rule not found") {
		return wireless.Conflict("remaining_access_rule", "Aruba Instant could not confirm the overlapping access rule is absent")
	}
	return nil
}

func (ap *AP) verifyInstantWLANAbsent(ctx context.Context, ssid, profile string) error {
	for _, name := range []string{profile, ssid} {
		out, err := ap.instantRead(ctx, showNetwork+" "+name)
		if err != nil {
			return err
		}
		if !strings.EqualFold(strings.TrimSpace(out), "Network not found") {
			return instantReadUnavailable("did not independently confirm WLAN removal")
		}
		if err := ap.verifyInstantRuleAbsent(ctx, name); err != nil {
			return err
		}
	}
	return nil
}

func instantLines(out string) []string {
	var lines []string
	for _, line := range strings.Split(out, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

type instantWLANApplyCheck func(pending []string) error

func (ap *AP) instantWLANUncertain(message string) error {
	// Session-local staging is discarded on disconnect. Never revert or
	// retry blindly, especially if the commit could already have applied.
	ap.ssh.Close()
	return &wireless.Failure{Code: "apply_uncertain", Message: message}
}

func (ap *AP) stageInstantWLAN(ctx context.Context, pending []string) error {
	commands := append([]string{"configure terminal"}, pending...)
	commands = append(commands, "exit")
	if len(strings.Join(commands, "\n"))+1 >= 4096 {
		return wireless.Unsupported("Aruba Instant WLAN mutation exceeds the staging limit")
	}
	for i, cmd := range commands {
		out, err := ap.command(ctx, "Stage configuration", cmd)
		out = strings.TrimSpace(out)
		if err != nil || (out != "" && (i != 0 || (out != instantConfigBanner && out != instantConfigBanner+"."))) {
			// Never include the command or native response: both can contain a key.
			reason := "unexpected response"
			if errors.Is(err, context.DeadlineExceeded) {
				reason = "prompt timeout"
			} else if err != nil {
				reason = "command failed"
			}
			return ap.instantWLANUncertain("Aruba Instant rejected WLAN staging at step " + strconv.Itoa(i+1) + " (" + reason + "); no commit was sent")
		}
	}
	return nil
}

func (ap *AP) checkInstantPending(ctx context.Context, pending []string) error {
	if pending == nil {
		return ap.instantPendingEmpty(ctx)
	}
	out, err := ap.instantRead(ctx, instantPending)
	if err != nil || !slices.Equal(instantLines(out), pending) {
		return wireless.Conflict("pending_configuration", "Aruba Instant pending configuration did not match the requested delta")
	}
	return nil
}

func (ap *AP) sendInstantWLANCommit(ctx context.Context) error {
	defer ap.snapshots.Invalidate()
	out, err := ap.command(ctx, "Apply running changes", "commit apply no-save")
	if err != nil || !slices.Equal(instantLines(out), []string{"committing configuration...", "configuration committed."}) {
		return ap.instantWLANUncertain("Aruba Instant commit acknowledgement was not verified; reconnect and inspect; do not retry blindly")
	}
	if err := ap.instantPendingEmpty(ctx); err != nil {
		return ap.instantWLANUncertain("Aruba Instant pending configuration could not be verified after commit")
	}
	return nil
}

func (ap *AP) applyInstantWLAN(ctx context.Context, plan instantWLANPlan, check instantWLANApplyCheck) (wireless.Change, error) {
	profile, band := plan.profile, plan.band
	pending := []string{"wlan ssid-profile " + profile, "rf-band " + band, "exit"}
	if band == "" {
		pending = []string{"no wlan ssid-profile " + profile}
	}
	return ap.applyInstantWLANDelta(ctx, plan, pending, "running_wlan_profile_and_active_bss_metadata", check)
}

func (ap *AP) applyInstantWLANDelta(ctx context.Context, plan instantWLANPlan, pending []string, verified string, check instantWLANApplyCheck) (wireless.Change, error) {
	ssid, profile, band, before, change := plan.ssid, plan.profile, plan.band, plan.before, plan.change
	if err := ap.stageInstantWLAN(ctx, pending); err != nil {
		return change, err
	}
	fail := func(message string) (wireless.Change, error) { return change, ap.instantWLANUncertain(message) }
	fresh, err := ap.instantWLANState(ctx, ssid, profile)
	if err != nil || !before.equal(fresh) {
		return fail("Aruba Instant running state changed during staging; no commit was sent")
	}
	if ap.checkInstantPending(ctx, pending) != nil {
		return fail("Aruba Instant pending configuration did not match the requested delta; no commit was sent")
	}
	if band == "" && ap.verifyInstantRuleAbsent(ctx, ssid) != nil {
		return fail("Aruba Instant WLAN access rule changed during staging; no commit was sent")
	}
	if check != nil && check(pending) != nil {
		return fail("Aruba Instant additional WLAN guards could not be verified during staging; no commit was sent")
	}
	if err := ap.sendInstantWLANCommit(ctx); err != nil {
		return change, err
	}
	for retry := 0; ; retry++ {
		after, err := ap.instantWLANState(ctx, ssid, profile)
		if after.address == before.address && slices.Equal(before.other, after.other) {
			if band == "" && instantWLANNotFound(err) && ap.verifyInstantWLANAbsent(ctx, ssid, profile) == nil {
				change.Applied = true
				change.Verification = "running_wlan_bss_and_access_rule_absent"
				return change, nil
			}
			if band != "" && err == nil && after.band == band && before.rolesAndVLANEqual(after) {
				if check != nil && check(nil) != nil {
					return fail("Aruba Instant commit was attempted but additional WLAN readback could not be verified")
				}
				change.Applied = true
				change.Verification = verified
				return change, nil
			}
		}
		if retry >= 2 {
			return fail("Aruba Instant commit was attempted but WLAN or unrelated state could not be verified")
		}
		select {
		case <-ctx.Done():
			return fail("Aruba Instant commit was attempted but verification was interrupted")
		case <-time.After(500 * time.Millisecond):
		}
	}
}
