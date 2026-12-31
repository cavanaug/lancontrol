package openwrt

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

var _ changeset.Service[wireless.Mutation] = (*Device)(nil)

type wlanChangeSetBaseline struct {
	device  *Device
	intents [sha256.Size]byte
	targets []wlanCandidate
	restore *restoreBaseline
}

type wlanChangeSetPlan struct {
	targets []wlanCandidate
	native  wlanCandidate
	command string
}

type wlanChangeSetState struct {
	SSID            string            `json:"ssid"`
	Security        wireless.Security `json:"security"`
	Bands           []wireless.Band   `json:"bands"`
	VLAN            int               `json:"vlan,omitempty"`
	CredentialCount int               `json:"credential_count"`
	CredentialVLANs []int             `json:"credential_vlans,omitempty"`
}

func (d *Device) PreviewChangeSet(ctx context.Context, ops []changeset.Operation[wireless.Mutation]) (changeset.Preview, error) {
	return d.previewWLANChangeSet(ctx, ops, nil)
}

func (d *Device) previewWLANChangeSet(ctx context.Context, ops []changeset.Operation[wireless.Mutation], expected *wireless.RunningConfig) (changeset.Preview, error) {
	intents, err := wlanChangeSetIntents(ops)
	if err != nil {
		return changeset.Preview{}, err
	}
	plan, _, err := d.planWLANChangeSet(ctx, ops, nil, expected != nil)
	if err != nil {
		return changeset.Preview{}, err
	}
	if expected != nil {
		if err := d.prepareRestoreChangeSet(ctx, &plan, *expected); err != nil {
			return changeset.Preview{}, err
		}
	}
	preview := changeset.Preview{
		Steps:    make([]changeset.Step, len(ops)),
		Baseline: wlanChangeSetBaseline{device: d, intents: intents, targets: plan.targets, restore: plan.native.restore},
	}
	for i, target := range plan.targets {
		preview.Steps[i] = wlanChangeSetStep(ops[i].Step, target)
	}
	return preview, nil
}

func (d *Device) CommitChangeSet(ctx context.Context, ops []changeset.Operation[wireless.Mutation], expected *changeset.Preview) (changeset.Result, error) {
	return d.commitWLANChangeSet(ctx, ops, expected, false)
}

func (d *Device) commitWLANChangeSet(ctx context.Context, ops []changeset.Operation[wireless.Mutation], expected *changeset.Preview, restore bool) (changeset.Result, error) {
	result := changeset.Result{Steps: make([]changeset.Step, len(ops))}
	for i, operation := range ops {
		result.Steps[i] = changeset.Step{Step: operation.Step, Status: "not_attempted"}
	}
	var previous []wlanCandidate
	var restoreConfig *restoreBaseline
	if restore && expected == nil {
		return result, staleWLANChangeSet()
	}
	if expected != nil {
		intents, err := wlanChangeSetIntents(ops)
		if err != nil {
			return result, err
		}
		baseline, ok := expected.Baseline.(wlanChangeSetBaseline)
		if !ok || baseline.device != d || baseline.intents != intents || len(baseline.targets) != len(ops) || (baseline.restore != nil) != restore {
			return result, staleWLANChangeSet()
		}
		previous = baseline.targets
		restoreConfig = baseline.restore
	}
	plan, failed, err := d.planWLANChangeSet(ctx, ops, previous, restore)
	if err != nil {
		if failed >= 0 {
			result.Steps[failed].Status = "failed_before_write"
		}
		return result, err
	}
	if restore {
		if err := d.prepareRestoreChangeSet(ctx, &plan, restoreConfig.config); err != nil {
			return result, err
		}
	}
	for i, target := range plan.targets {
		result.Steps[i] = wlanChangeSetStep(ops[i].Step, target)
	}
	if plan.command == "" {
		return result, nil
	}

	// Run one transaction under the same device-side lock as one-shot WLAN
	// and radio changes. Its guards revalidate the common baseline and every
	// attachment under that lock immediately before committing wireless UCI.
	outcome, err := d.applyWLANPlan(ctx, plan.native, plan.targets, plan.command)
	result.Attempted = outcome.attempted
	for i := range result.Steps {
		step := &result.Steps[i]
		if !plan.targets[i].change.Changed {
			if outcome.attempted && err != nil {
				// A reload can affect a WLAN whose saved settings did not
				// need edits. Do not claim its running state is unchanged.
				step.Status = "uncertain"
			}
			continue
		}
		if !outcome.attempted {
			step.Status = "failed_before_write"
			continue
		}
		step.Status = "verified"
		if err != nil {
			step.Status = "uncertain"
		}
		step.Persistence = &changeset.Persistence{SaveMode: "automatic"}
	}
	return result, err
}

func wlanChangeSetIntents(ops []changeset.Operation[wireless.Mutation]) ([sha256.Size]byte, error) {
	data, err := json.Marshal(ops)
	if err != nil {
		return [sha256.Size]byte{}, wireless.OperationFailed("could not encode the scoped WLAN intents")
	}
	return sha256.Sum256(data), nil
}

func staleWLANChangeSet() error {
	return wlanConflict("the OpenWrt WLAN preview is stale; preview the change set again")
}

func (d *Device) planWLANChangeSet(ctx context.Context, ops []changeset.Operation[wireless.Mutation], previous []wlanCandidate, restore bool) (wlanChangeSetPlan, int, error) {
	if len(ops) == 0 {
		return wlanChangeSetPlan{}, -1, nil
	}
	ssids := make([]string, len(ops))
	sections := make(map[string]bool, len(ops))
	for i, operation := range ops {
		ssid, err := d.checkWLANChangeSetOperation(operation)
		if err != nil {
			return wlanChangeSetPlan{}, i, wlanChangeSetStepError(operation.Step, err)
		}
		section := ownedWLANSection(ssid, qualified5GHzRadio)
		if sections[section] {
			err := wireless.Unsupported("an OpenWrt change set requires distinct WLAN SSIDs and sections")
			return wlanChangeSetPlan{}, i, wlanChangeSetStepError(operation.Step, err)
		}
		sections[section] = true
		ssids[i] = ssid
	}
	var existingSSID string
	if len(ops) == 1 && (ops[0].Mutation.Operation == wireless.UpdateWLAN || ops[0].Mutation.Operation == wireless.DeleteWLAN) {
		existingSSID = ssids[0]
	}
	baseline, err := d.readWLANBaseline(ctx, existingSSID)
	if err != nil {
		return wlanChangeSetPlan{}, -1, err
	}
	if previous != nil && !reflect.DeepEqual(previous[0].wlanBaseline, baseline) {
		return wlanChangeSetPlan{}, -1, staleWLANChangeSet()
	}
	plan := wlanChangeSetPlan{
		targets: make([]wlanCandidate, 0, len(ops)),
		native:  wlanCandidate{wlanBaseline: baseline, attachments: make(map[string]vlanAttachment)},
	}
	for i, op := range ops {
		target, err := d.planWLANFrom(ctx, op.Mutation, ssids[i], baseline, restore)
		if err != nil {
			return wlanChangeSetPlan{}, i, wlanChangeSetStepError(op.Step, err)
		}
		if previous != nil && !reflect.DeepEqual(previous[i], target) {
			return wlanChangeSetPlan{}, -1, staleWLANChangeSet()
		}
		before, after := target.current[qualified5GHzRadio], target.desired[qualified5GHzRadio]
		if !target.nativeWLAN && before.key != "" && after.key != "" && before.key != after.key {
			err := wireless.Unsupported("OpenWrt cannot verify an in-place single-credential replacement in a change set")
			return wlanChangeSetPlan{}, i, wlanChangeSetStepError(op.Step, err)
		}
		plan.targets = append(plan.targets, target)
		if len(ops) == 1 {
			plan.native = target // Preserve the exact one-shot PPSK and VLAN guards.
			continue
		}
		if target.nativeWLAN || target.current[qualified5GHzRadio].section == existing5GHzBSS {
			err := wireless.Unsupported("native OpenWrt WLAN edits require a one-step change set")
			return wlanChangeSetPlan{}, i, wlanChangeSetStepError(op.Step, err)
		}
		if wlanUsesPPSK(target.current) || wlanUsesPPSK(target.desired) {
			err := wireless.Unsupported("grouped OpenWrt WLAN changes require single-credential WLANs")
			return wlanChangeSetPlan{}, i, wlanChangeSetStepError(op.Step, err)
		}
		// The targets have distinct managed sections and only read existing
		// VLAN attachments; applying one target's edits cannot invalidate
		// the next target's saved-state prerequisites.
		for name, attachment := range target.attachments {
			if prior, exists := plan.native.attachments[name]; exists && prior != attachment {
				err := wlanConflict("OpenWrt VLAN attachment changed during planning")
				return wlanChangeSetPlan{}, i, wlanChangeSetStepError(op.Step, err)
			}
			plan.native.attachments[name] = attachment
		}
		plan.native.edits = append(plan.native.edits, target.edits...)
	}
	if len(plan.native.edits) != 0 {
		plan.command, err = plan.native.writeCommand()
	}
	return plan, -1, err
}

func (d *Device) checkWLANChangeSetOperation(operation changeset.Operation[wireless.Mutation]) (string, error) {
	req := operation.Mutation
	switch {
	case operation.Force:
		return "", wireless.Unsupported("OpenWrt WLAN change sets do not accept force")
	case req.Operation == wireless.UpdateRadio:
		return "", wireless.Unsupported("radio changes are not qualified for OpenWrt change sets")
	case req.Operation == wireless.UpdateRegulatory:
		return "", wireless.Unsupported("regulatory changes are not qualified for OpenWrt change sets")
	case req.Operation == wireless.DisconnectClient:
		return "", wireless.Unsupported("client disconnects are not qualified for OpenWrt change sets")
	}
	if err := d.checkMutation(req); err != nil {
		return "", err
	}
	return mutationSSID(req)
}

func wlanChangeSetStepError(step int, err error) error {
	var failure *wireless.Failure
	if errors.As(err, &failure) {
		return &wireless.Failure{Code: failure.Code, Message: fmt.Sprintf("step %d: %s", step, failure.Message)}
	}
	return wireless.OperationFailed(fmt.Sprintf("step %d: could not plan the OpenWrt WLAN change", step))
}

func wlanUsesPPSK(instances map[string]wlanInstance) bool {
	for _, instance := range instances {
		if len(instance.keys) != 0 || len(instance.vlans) != 0 {
			return true
		}
	}
	return false
}

func wlanChangeSetStep(step int, target wlanCandidate) changeset.Step {
	result := changeset.Step{
		Step:   step,
		Status: "unchanged",
		Before: wlanChangeSetValue(target, target.current),
		After:  wlanChangeSetValue(target, target.desired),
	}
	if target.change.Changed {
		result.Status = "planned"
		result.Warnings = []string{"OpenWrt automatically saves the wireless change and reloads netifd; wireless clients may be interrupted."}
		for _, edit := range target.edits {
			if edit.Option == "key" {
				result.Warnings = append(result.Warnings, "This step changes WLAN credentials; credential values are omitted.")
				break
			}
		}
	}
	return result
}

func wlanChangeSetValue(target wlanCandidate, instances map[string]wlanInstance) any {
	if target.nativeWLAN {
		if len(instances) == 0 {
			return nil
		}
		state := wlanChangeSetState{SSID: target.ssid, CredentialCount: 1}
		for _, radio := range []string{"radio0", "radio1"} {
			instance, ok := instances[radio]
			if !ok {
				continue
			}
			mode := securityFor(instance.encryption)
			vid := configuredNativeVLAN(target.config.Network, instance.network)
			if len(state.Bands) == 0 {
				state.Security, state.VLAN = mode, vid
			} else {
				if state.Security != mode {
					state.Security = ""
				}
				if state.VLAN != vid {
					state.VLAN = 0
				}
			}
			state.Bands = append(state.Bands, bandFor(radioMutationBand(radio)))
		}
		return state
	}
	instance, ok := instances[qualified5GHzRadio]
	if !ok {
		return nil
	}
	state := wlanChangeSetState{
		SSID:            target.ssid,
		Security:        wireless.WPA2,
		Bands:           []wireless.Band{wireless.Band5GHz},
		VLAN:            target.attachments[instance.network].vlan,
		CredentialCount: max(len(instance.keys), 1),
	}
	for vid := range instance.vlans {
		state.CredentialVLANs = append(state.CredentialVLANs, vid)
	}
	slices.Sort(state.CredentialVLANs)
	return state
}
