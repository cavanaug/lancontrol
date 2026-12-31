package arubainstant

import (
	"context"
	"errors"
	"reflect"
	"slices"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

// An existing WLAN restore changes either its band policy or its key,
// never both. VLAN and comparison-only settings are not writable here.
type instantBandRestore struct {
	ap            *AP
	step          int
	plan          instantWLANPlan
	keyUpdate     *instantKeyUpdatePlan
	before, after wireless.RunningConfig
}

func (ap *AP) SupportsConfigRestore() bool { return ap.SupportsRunningConfig() }

type instantFileRestoreBaseline struct {
	ap       *AP
	before   wireless.RunningConfig
	steps    []instantFileRestoreStep
	mutation changeset.Preview
}

type instantFileRestoreStep struct {
	number  int
	ssid    string
	changed bool
}

func (ap *AP) PreviewConfigRestore(ctx context.Context, ops []changeset.Operation[wireless.Mutation], expected wireless.RunningConfig) (changeset.Preview, error) {
	steps, change, err := instantFileRestoreSteps(ops, expected)
	if err != nil {
		return changeset.Preview{}, err
	}
	var native changeset.Preview
	switch {
	case change < 0:
		err = ap.checkInstantFileRestoreBaseline(ctx, expected)
	case ops[change].Mutation.Operation == wireless.CreateWLAN:
		native, err = ap.previewBackupCreate(ctx, ops[change], expected)
	default:
		native, err = ap.previewBackupBandRestoreAgainst(ctx, ops[change:change+1], &expected)
	}
	if err != nil {
		return changeset.Preview{}, err
	}
	return changeset.Preview{
		Steps:    instantFileRestoreResults(steps, change, native.Steps),
		Baseline: instantFileRestoreBaseline{ap: ap, before: expected, steps: steps, mutation: native},
	}, nil
}

func (ap *AP) CommitConfigRestore(ctx context.Context, ops []changeset.Operation[wireless.Mutation], preview *changeset.Preview) (changeset.Result, error) {
	if preview == nil {
		return changeset.Result{}, staleInstantPreview()
	}
	prior, ok := preview.Baseline.(instantFileRestoreBaseline)
	if !ok || prior.ap != ap {
		return changeset.Result{}, staleInstantPreview()
	}
	steps, change, err := instantFileRestoreSteps(ops, prior.before)
	if err != nil || !slices.Equal(steps, prior.steps) {
		return changeset.Result{}, staleInstantPreview()
	}
	var native changeset.Result
	switch {
	case change < 0:
		err = ap.checkInstantFileRestoreBaseline(ctx, prior.before)
	case ops[change].Mutation.Operation == wireless.CreateWLAN:
		native, err = ap.commitBackupCreate(ctx, ops[change], &prior.mutation)
	default:
		native, err = ap.commitBackupBandRestore(ctx, ops[change:change+1], &prior.mutation)
	}
	if err != nil {
		return native, err
	}
	native.Steps = instantFileRestoreResults(steps, change, native.Steps)
	return native, nil
}

func (ap *AP) checkInstantFileRestoreBaseline(ctx context.Context, expected wireless.RunningConfig) error {
	current, err := ap.RunningConfigForBackup(ctx)
	if err != nil {
		return err
	}
	if !sameInstantRestoreConfig(current, expected) {
		return staleInstantPreview()
	}
	return nil
}

// Exact matches are comparison-only even when the profile is not managed.
// The selected writer still guards and verifies the entire private snapshot.
func instantFileRestoreSteps(ops []changeset.Operation[wireless.Mutation], expected wireless.RunningConfig) ([]instantFileRestoreStep, int, error) {
	steps := make([]instantFileRestoreStep, len(ops))
	change := -1
	ssids, numbers := make(map[string]bool), make(map[int]bool)
	for i, op := range ops {
		if op.Step <= 0 || op.Force || (op.Mutation.Operation != wireless.CreateWLAN && op.Mutation.Operation != wireless.UpdateWLAN) {
			return nil, -1, wireless.Unsupported("Aruba Instant backup restore requires WLAN updates or creation without force")
		}
		if err := op.Mutation.Validate(); err != nil {
			return nil, -1, err
		}
		w := *op.Mutation.WLAN
		if ssids[w.SSID] || numbers[op.Step] {
			return nil, -1, wireless.Unsupported("Aruba Instant backup restore requires distinct WLANs and steps")
		}
		ssids[w.SSID], numbers[op.Step] = true, true
		steps[i] = instantFileRestoreStep{number: op.Step, ssid: w.SSID}
		if op.Mutation.Operation == wireless.UpdateWLAN && instantFileWLANMatches(w, expected) {
			continue
		}
		if change >= 0 {
			return nil, -1, wireless.Unsupported("Aruba Instant backup restore can change only one WLAN")
		}
		change, steps[i].changed = i, true
	}
	return steps, change, nil
}

func instantFileWLANMatches(w wireless.WLAN, expected wireless.RunningConfig) bool {
	if w.Security != wireless.WPA2 || w.VLAN == nil || len(w.Credentials) != 1 || w.Credentials[0].VLAN != nil {
		return false
	}
	var profile string
	var bands []wireless.Band
	for _, native := range expected.WLANs {
		if native.SSID != w.SSID {
			continue
		}
		if native.ID == "" || (profile != "" && profile != native.ID) || native.Security != w.Security || native.NativeSecurity != "" ||
			native.DefaultVLAN || native.VLAN == nil || *native.VLAN != *w.VLAN || !native.CredentialPolicyKnown || native.PPSK ||
			len(native.Credentials) != 1 || native.Credentials[0].VLAN != nil || native.Credentials[0].Passphrase != w.Credentials[0].Passphrase {
			return false
		}
		profile = native.ID
		i := slices.IndexFunc(expected.Radios, func(r wireless.RunningRadioConfig) bool { return r.ID == native.RadioID })
		if i < 0 || slices.Contains(bands, expected.Radios[i].Band) {
			return false
		}
		bands = append(bands, expected.Radios[i].Band)
	}
	return len(bands) != 0 && len(bands) == len(w.Bands) && instantBand(bands) == instantBand(w.Bands)
}

func instantFileRestoreResults(steps []instantFileRestoreStep, change int, native []changeset.Step) []changeset.Step {
	out := make([]changeset.Step, len(steps))
	for i, step := range steps {
		out[i] = changeset.Step{Step: step.number, Status: "unchanged"}
	}
	if change >= 0 {
		out[change] = native[0]
	}
	return out
}

// Caller holds ap.mu. All secret comparisons stay inside the driver.
func (ap *AP) planBackupBandRestore(ctx context.Context, ops []changeset.Operation[wireless.Mutation]) (instantBandRestore, error) {
	if len(ops) != 1 || ops[0].Step <= 0 || ops[0].Force || ops[0].Mutation.Operation != wireless.UpdateWLAN {
		return instantBandRestore{}, wireless.Unsupported("Aruba Instant backup restore requires one existing managed WLAN without force")
	}
	op := ops[0]
	if err := op.Mutation.Validate(); err != nil {
		return instantBandRestore{}, err
	}
	w := *op.Mutation.WLAN
	if w.Security != wireless.WPA2 || w.VLAN == nil || len(w.Credentials) != 1 || w.Credentials[0].VLAN != nil || !instantBackupKey.MatchString(w.Credentials[0].Passphrase) {
		return instantBandRestore{}, wireless.Unsupported("Aruba Instant backup restore requires WPA2, one supported credential and an explicit numeric VLAN")
	}
	key := w.Credentials[0].Passphrase
	w.Credentials = nil
	req := op.Mutation
	req.WLAN = &w
	plan, err := ap.planInstantWLAN(ctx, req)
	if err != nil {
		return instantBandRestore{}, err
	}
	before, err := ap.readBackupRunningWLANsLocked(ctx, nil)
	if err != nil {
		return instantBandRestore{}, err
	}
	after := wireless.RunningConfig{Radios: before.Radios}
	var target wireless.RunningWLANConfig
	var bands []wireless.Band
	for _, entry := range before.WLANs {
		if entry.ID != plan.profile {
			after.WLANs = append(after.WLANs, entry)
			continue
		}
		if entry.SSID != plan.ssid || entry.VLAN == nil || *entry.VLAN != *w.VLAN || len(entry.Credentials) != 1 {
			return instantBandRestore{}, wireless.Conflict("backup_wlan_mismatch", "Aruba Instant backup must match the managed WLAN and numeric VLAN")
		}
		for _, radio := range before.Radios {
			if radio.ID == entry.RadioID {
				bands = append(bands, radio.Band)
			}
		}
		target = entry
	}
	if target.ID == "" || instantBand(bands) != plan.before.band {
		return instantBandRestore{}, staleInstantPreview()
	}
	if target.Credentials[0].Passphrase != key {
		keyPlan, err := instantKeyUpdateFromConfig(plan, key, before)
		if err != nil {
			return instantBandRestore{}, err
		}
		return instantBandRestore{ap: ap, step: op.Step, plan: keyPlan.wlan, keyUpdate: &keyPlan, before: keyPlan.before, after: keyPlan.after}, nil
	}
	for _, radio := range before.Radios {
		if slices.Contains(w.Bands, radio.Band) {
			target.RadioID = radio.ID
			after.WLANs = append(after.WLANs, target)
		}
	}
	if len(after.WLANs)-len(before.WLANs)+len(bands) != len(w.Bands) {
		return instantBandRestore{}, wireless.Unsupported("Aruba Instant could not verify every destination radio in the backup")
	}
	return instantBandRestore{ap: ap, step: op.Step, plan: plan, before: before, after: after}, nil
}

// Compare the exact profiles and settings, independent of stock table order.
func sameInstantRestoreConfig(lhs, rhs wireless.RunningConfig) bool {
	if !reflect.DeepEqual(lhs.Radios, rhs.Radios) || len(lhs.WLANs) != len(rhs.WLANs) {
		return false
	}
	for _, w := range lhs.WLANs {
		if !slices.ContainsFunc(rhs.WLANs, func(other wireless.RunningWLANConfig) bool { return reflect.DeepEqual(w, other) }) {
			return false
		}
	}
	return true
}

func (ap *AP) previewBackupBandRestore(ctx context.Context, ops []changeset.Operation[wireless.Mutation]) (changeset.Preview, error) {
	return ap.previewBackupBandRestoreAgainst(ctx, ops, nil)
}

func (ap *AP) previewBackupBandRestoreAgainst(ctx context.Context, ops []changeset.Operation[wireless.Mutation], expected *wireless.RunningConfig) (changeset.Preview, error) {
	ap.mu.Lock()
	defer ap.mu.Unlock()
	baseline, err := ap.planBackupBandRestore(ctx, ops)
	if err != nil {
		return changeset.Preview{}, err
	}
	if expected != nil && !sameInstantRestoreConfig(baseline.before, *expected) {
		return changeset.Preview{}, staleInstantPreview()
	}
	status := "unchanged"
	if baseline.plan.change.Changed {
		status = "planned"
	}
	step := instantSessionStep(baseline.step, status, baseline.plan)
	if baseline.keyUpdate != nil {
		step.Warnings = []string{"This restore will replace the WLAN passphrase without changing its bands or VLAN."}
	}
	return changeset.Preview{Steps: []changeset.Step{step}, Baseline: baseline}, nil
}

func (ap *AP) commitBackupBandRestore(ctx context.Context, ops []changeset.Operation[wireless.Mutation], preview *changeset.Preview) (changeset.Result, error) {
	if preview == nil {
		return changeset.Result{}, staleInstantPreview()
	}
	prior, ok := preview.Baseline.(instantBandRestore)
	if !ok || prior.ap != ap {
		return changeset.Result{}, staleInstantPreview()
	}
	ap.mu.Lock()
	defer ap.mu.Unlock()
	lock, err := lockInstantWLAN(prior.plan.before.address)
	if err != nil {
		return changeset.Result{}, err
	}
	defer lock.Unlock()
	current, err := ap.planBackupBandRestore(ctx, ops)
	if err != nil {
		return changeset.Result{}, err
	}
	if current.step != prior.step || current.plan.ssid != prior.plan.ssid || current.plan.band != prior.plan.band || !current.plan.before.equal(prior.plan.before) ||
		!sameInstantRestoreConfig(current.before, prior.before) || !sameInstantRestoreConfig(current.after, prior.after) {
		return changeset.Result{}, staleInstantPreview()
	}
	step := instantSessionStep(current.step, "unchanged", current.plan)
	result := func(attempted bool) changeset.Result {
		return changeset.Result{Steps: []changeset.Step{step}, Attempted: attempted}
	}
	if !current.plan.change.Changed {
		return result(false), nil
	}
	if current.keyUpdate != nil {
		_, err := ap.applyInstantKeyUpdate(ctx, *current.keyUpdate)
		return instantSessionApplyResult(step, err)
	}
	check := func(pending []string) error {
		want := current.after
		if pending != nil {
			want = current.before
		}
		got, err := ap.readBackupRunningWLANsLocked(ctx, func() error {
			out, err := ap.instantRead(ctx, instantPending)
			if err != nil || !slices.Equal(instantLines(out), pending) {
				return staleInstantPreview()
			}
			return nil
		})
		if err != nil || !sameInstantRestoreConfig(got, want) {
			return staleInstantPreview()
		}
		// The credential projection takes several reads. Recheck the live
		// target and its ACL after it, not just before it, while still locked.
		live, err := ap.instantWLANState(ctx, current.plan.ssid, current.plan.profile)
		expected := current.plan.before
		if pending == nil {
			expected.band = current.plan.band
			// A new association after a successful commit is not config drift.
			expected.clients = live.clients
		}
		if err != nil || !expected.equal(live) {
			return staleInstantPreview()
		}
		out, err := ap.instantRead(ctx, instantPending)
		if err != nil || !slices.Equal(instantLines(out), pending) {
			return staleInstantPreview()
		}
		return nil
	}
	_, err = ap.applyInstantWLAN(ctx, current.plan, check)
	if err != nil {
		var failure *wireless.Failure
		if errors.As(err, &failure) && failure.Code == "apply_uncertain" {
			step.Status = "uncertain"
			return result(true), err
		}
		step.Status = "failed_before_write"
		return result(false), err
	}
	step.Status = "verified"
	step.Persistence = &changeset.Persistence{SaveMode: "separate_save"}
	return result(true), nil
}
