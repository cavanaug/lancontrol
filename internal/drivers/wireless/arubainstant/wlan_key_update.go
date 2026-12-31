package arubainstant

import (
	"context"
	"slices"

	"github.com/cavanaug/lancontrol/internal/wireless"
)

// Key updates preserve band, VLAN and security. Keep both snapshots private;
// opaque passphrases from the scoped detail command cannot prove equality.
type instantKeyUpdatePlan struct {
	wlan          instantWLANPlan
	key           string
	before, after wireless.RunningConfig
}

func (p instantKeyUpdatePlan) matches(w wireless.WLAN) bool {
	return w.SSID == p.wlan.ssid && w.Security == wireless.WPA2 && instantBand(w.Bands) == p.wlan.band &&
		w.VLAN != nil && *w.VLAN == p.wlan.before.vlan && len(w.Credentials) == 1 && w.Credentials[0].VLAN == nil && w.Credentials[0].Passphrase == p.key
}

// Caller holds ap.mu.
func (ap *AP) planInstantKeyUpdate(ctx context.Context, req wireless.Mutation) (instantKeyUpdatePlan, error) {
	var plan instantKeyUpdatePlan
	if err := req.Validate(); err != nil {
		return plan, err
	}
	w := *req.WLAN
	if w.Security != wireless.WPA2 || w.VLAN == nil || len(w.Credentials) != 1 || w.Credentials[0].VLAN != nil || !instantBackupKey.MatchString(w.Credentials[0].Passphrase) {
		return plan, wireless.Unsupported("Aruba Instant key updates require WPA2, an explicit numeric WLAN VLAN and one CLI-safe passphrase")
	}
	key := w.Credentials[0].Passphrase
	w.Credentials = nil
	req.WLAN = &w
	wlan, err := ap.planInstantWLAN(ctx, req)
	if err != nil {
		return plan, err
	}
	if err := checkInstantKeyUpdateScope(wlan); err != nil {
		return plan, err
	}
	before, err := ap.readBackupRunningWLANsLocked(ctx, nil)
	if err != nil {
		return plan, err
	}
	return instantKeyUpdateFromConfig(wlan, key, before)
}

func checkInstantKeyUpdateScope(wlan instantWLANPlan) error {
	if wlan.band != wlan.before.band || wlan.band != "5.0" {
		return wireless.Unsupported("Aruba Instant key updates require an unchanged 5 GHz-only band policy")
	}
	if wlan.before.clients != 0 {
		return wireless.Conflict("associated_clients", "Aruba Instant WLAN has associated clients")
	}
	return nil
}

func instantKeyUpdateFromConfig(wlan instantWLANPlan, key string, before wireless.RunningConfig) (instantKeyUpdatePlan, error) {
	var plan instantKeyUpdatePlan
	if err := checkInstantKeyUpdateScope(wlan); err != nil {
		return plan, err
	}
	after := wireless.RunningConfig{Radios: before.Radios, WLANs: slices.Clone(before.WLANs)}
	index := -1
	for i, entry := range before.WLANs {
		if entry.ID != wlan.profile {
			continue
		}
		if index != -1 || entry.SSID != wlan.ssid || entry.RadioID != radioID(wireless.Band5GHz) || entry.VLAN == nil || *entry.VLAN != wlan.before.vlan || len(entry.Credentials) != 1 {
			return plan, staleInstantPreview()
		}
		index = i
	}
	if index < 0 {
		return plan, staleInstantPreview()
	}
	if before.WLANs[index].Credentials[0].Passphrase != key {
		after.WLANs[index].Credentials = []wireless.RunningCredential{{Passphrase: key}}
		wlan.change.Changed = true
		wlan.change.Steps = []string{"replace only the managed WLAN's WPA2 shared passphrase"}
	}
	return instantKeyUpdatePlan{wlan: wlan, key: key, before: before, after: after}, nil
}

func (ap *AP) commitInstantKeyUpdate(ctx context.Context, plan instantKeyUpdatePlan) (wireless.Change, error) {
	lock, err := lockInstantWLAN(plan.wlan.before.address)
	if err != nil {
		return wireless.Change{}, err
	}
	defer lock.Unlock()
	return ap.applyInstantKeyUpdate(ctx, plan)
}

// Caller holds ap.mu and the per-device write lock.
func (ap *AP) applyInstantKeyUpdate(ctx context.Context, plan instantKeyUpdatePlan) (wireless.Change, error) {
	if err := ap.checkInstantKeyConfig(ctx, plan, plan.before, nil, false); err != nil {
		return wireless.Change{}, err
	}
	if !plan.wlan.change.Changed {
		return plan.wlan.change, nil
	}
	pending := []string{"wlan ssid-profile " + plan.wlan.profile, "wpa-passphrase " + plan.key, "exit"}
	return ap.applyInstantWLANDelta(ctx, plan.wlan, pending, "running_wlan_profile_bss_access_rule_and_credential", func(pending []string) error {
		if pending != nil {
			return ap.checkInstantKeyConfig(ctx, plan, plan.before, pending, false)
		}
		return ap.checkInstantKeyConfig(ctx, plan, plan.after, nil, true)
	})
}

func (ap *AP) checkInstantKeyConfig(ctx context.Context, plan instantKeyUpdatePlan, expected wireless.RunningConfig, pending []string, committed bool) error {
	got, err := ap.readBackupRunningWLANsLocked(ctx, func() error { return ap.checkInstantPending(ctx, pending) })
	if err != nil {
		return err
	}
	if !sameInstantRestoreConfig(got, expected) {
		return staleInstantPreview()
	}
	live, err := ap.instantWLANState(ctx, plan.wlan.ssid, plan.wlan.profile)
	before := plan.wlan.before
	if committed {
		before.clients = live.clients // Associations after commit are not configuration drift.
	}
	if err != nil || !before.equal(live) {
		return staleInstantPreview()
	}
	return ap.checkInstantPending(ctx, pending)
}
