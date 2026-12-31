package arubainstant

import (
	"context"
	"slices"
	"strconv"
	"time"

	"github.com/cavanaug/lancontrol/internal/wireless"
)

// The plan is private to this connection. Only the non-secret change
// summary and resource metadata may be returned to the caller.
type instantCreatePlan struct {
	ssid, profile, key string
	vlan               int
	before             instantWLANState
	config             wireless.RunningConfig
}

func (p instantCreatePlan) matches(w wireless.WLAN) bool {
	return w.SSID == p.ssid && w.Security == wireless.WPA2 && instantBand(w.Bands) == "5.0" &&
		w.VLAN != nil && *w.VLAN == p.vlan && len(w.Credentials) == 1 && w.Credentials[0].VLAN == nil && w.Credentials[0].Passphrase == p.key
}

// Caller holds ap.mu and has validated the typed mutation.
func (ap *AP) planInstantCreate(ctx context.Context, w wireless.WLAN) (instantCreatePlan, error) {
	var plan instantCreatePlan
	if !instantSSIDToken.MatchString(w.SSID) || w.Security != wireless.WPA2 || instantBand(w.Bands) != "5.0" || w.VLAN == nil ||
		len(w.Credentials) != 1 || w.Credentials[0].VLAN != nil || !instantBackupKey.MatchString(w.Credentials[0].Passphrase) {
		return plan, wireless.Unsupported("Aruba Instant WLAN creation requires a CLI-safe SSID, 5 GHz, WPA2, a numeric WLAN VLAN and one CLI-safe passphrase")
	}
	profile := ownedInstantProfile(w.SSID)
	if err := ap.instantPendingEmpty(ctx); err != nil {
		return plan, err
	}
	before, err := ap.instantCreateBaseline(ctx, w.SSID, profile)
	if err != nil {
		return plan, err
	}
	config, err := ap.readBackupRunningWLANsLocked(ctx, nil)
	if err != nil {
		return plan, err
	}
	radio := radioID(wireless.Band5GHz)
	if !slices.ContainsFunc(config.Radios, func(r wireless.RunningRadioConfig) bool { return r.ID == radio && r.Band == wireless.Band5GHz }) {
		return plan, instantReadUnavailable("could not confirm the destination 5 GHz radio")
	}
	return instantCreatePlan{ssid: w.SSID, profile: profile, key: w.Credentials[0].Passphrase, vlan: *w.VLAN, before: before, config: config}, nil
}

func instantCreateChange() wireless.Change {
	return wireless.Change{Resource: "wlan", Changed: true, Steps: []string{"create one secured managed 5 GHz WPA2 WLAN with the requested VLAN"}}
}

// Recheck the original preview under the device lock; never replace it
// with a fresh plan to make a stale commit succeed. Caller holds ap.mu.
func (ap *AP) commitInstantCreate(ctx context.Context, plan instantCreatePlan) (wireless.Change, error) {
	change := instantCreateChange()
	before, config := plan.before, plan.config
	lock, err := lockInstantWLAN(before.address)
	if err != nil {
		return wireless.Change{}, err
	}
	defer lock.Unlock()
	check := func(pending []string) error {
		freshConfig, err := ap.readBackupRunningWLANsLocked(ctx, func() error { return ap.checkInstantPending(ctx, pending) })
		if err != nil {
			return err
		}
		fresh, err := ap.instantCreateBaseline(ctx, plan.ssid, plan.profile)
		if err != nil || !before.equal(fresh) || !sameInstantRestoreConfig(config, freshConfig) {
			return wireless.Conflict("state_changed", "Aruba Instant WLAN creation baseline changed; inspect the device")
		}
		return ap.checkInstantPending(ctx, pending)
	}
	if err := check(nil); err != nil {
		return wireless.Change{}, err
	}
	pending := []string{"wlan ssid-profile " + plan.profile, "disable", "type employee", "essid " + plan.ssid,
		"opmode wpa2-psk-aes", "wpa-passphrase " + plan.key, "vlan " + strconv.Itoa(plan.vlan), "rf-band 5.0", "enable", "exit"}
	if err := ap.stageInstantWLAN(ctx, pending); err != nil {
		return change, err
	}
	if err := check(pending); err != nil {
		return change, ap.instantWLANUncertain("Aruba Instant WLAN creation baseline could not be verified during staging; no commit was sent")
	}
	if err := ap.sendInstantWLANCommit(ctx); err != nil {
		return change, err
	}
	expected := wireless.RunningConfig{Radios: config.Radios, WLANs: append(slices.Clone(config.WLANs), wireless.RunningWLANConfig{
		ID: plan.profile, RadioID: radioID(wireless.Band5GHz), SSID: plan.ssid, Security: wireless.WPA2, VLAN: new(plan.vlan),
		Credentials: []wireless.RunningCredential{{Passphrase: plan.key}}, CredentialCount: new(1), CredentialPolicyKnown: true,
	})}
	for retry := 0; ; retry++ {
		after, err := ap.instantWLANState(ctx, plan.ssid, plan.profile)
		if err == nil && after.address == before.address && slices.Equal(before.other, after.other) && after.band == "5.0" && after.vlan == plan.vlan {
			got, err := ap.readBackupRunningWLANsLocked(ctx, nil)
			if err != nil || !sameInstantRestoreConfig(expected, got) {
				return change, ap.instantWLANUncertain("Aruba Instant committed WLAN creation but credential or running configuration readback differed")
			}
			change.Applied = true
			change.Verification = "running_wlan_profile_bss_access_rule_and_credential"
			return change, nil
		}
		if retry >= 2 {
			return change, ap.instantWLANUncertain("Aruba Instant attempted WLAN creation but WLAN or unrelated state could not be verified")
		}
		select {
		case <-ctx.Done():
			return change, ap.instantWLANUncertain("Aruba Instant attempted WLAN creation but verification was interrupted")
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (ap *AP) instantCreateBaseline(ctx context.Context, ssid, profile string) (instantWLANState, error) {
	before, err := ap.instantWLANState(ctx, ssid, profile)
	if err == nil {
		return before, wireless.Conflict("ssid_already_exists", "a managed Aruba Instant WLAN with this exact SSID already exists")
	}
	if !instantWLANNotFound(err) {
		return before, err
	}
	return before, ap.verifyInstantWLANAbsent(ctx, ssid, profile)
}
