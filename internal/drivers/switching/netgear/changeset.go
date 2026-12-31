package netgear

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const vlanAutosaveWarning = "Firmware saves automatically on VLAN Apply."

type vlanChangeSetBaseline struct {
	device *device
	serial string
	draft  string
	state  vlanWriteState
}

type vlanChangeSetStep struct {
	preview  changeset.Step
	vid      int
	affected []string
	native   []configurationStep[vlanWriteState]
}

func (d *device) PreviewChangeSet(ctx context.Context, ops []changeset.Operation[switches.Mutation]) (changeset.Preview, error) {
	if !d.profile.vlanChangeSet || d.verifiedOnly || webmgmt.VerifiedOnly(ctx) {
		return changeset.Preview{}, switches.ErrUnsupported
	}
	token, unlock, err := d.beginConfigurationSession(ctx, false)
	if err != nil {
		return changeset.Preview{}, err
	}
	defer unlock()
	before, err := d.readVLANChangeSetState(ctx)
	if err != nil {
		return changeset.Preview{}, err
	}
	plan, err := d.planVLANChangeSet(ctx, before, token, ops)
	if err != nil {
		return changeset.Preview{}, err
	}
	draft, err := json.Marshal(ops)
	if err != nil {
		return changeset.Preview{}, err
	}
	preview := changeset.Preview{
		Steps:    make([]changeset.Step, len(plan)),
		Baseline: vlanChangeSetBaseline{device: d, serial: d.serial, draft: string(draft), state: before},
	}
	for i, change := range plan {
		preview.Steps[i] = change.preview
	}
	return preview, nil
}

func (d *device) CommitChangeSet(ctx context.Context, ops []changeset.Operation[switches.Mutation], preview *changeset.Preview) (changeset.Result, error) {
	result := changeset.Result{Steps: make([]changeset.Step, len(ops))}
	for i, op := range ops {
		result.Steps[i] = changeset.Step{Step: op.Step, Status: "not_attempted"}
	}
	if !d.profile.vlanChangeSet || d.verifiedOnly || webmgmt.VerifiedOnly(ctx) {
		return result, switches.ErrUnsupported
	}
	if len(ops) == 0 && preview == nil {
		return result, nil
	}
	token, unlock, err := d.beginConfigurationSession(ctx, true)
	if err != nil {
		return result, err
	}
	defer unlock()
	before, err := d.readVLANChangeSetState(ctx)
	if err != nil {
		return result, err
	}
	if preview != nil {
		draft, err := json.Marshal(ops)
		if err != nil {
			return result, err
		}
		baseline, ok := preview.Baseline.(vlanChangeSetBaseline)
		if !ok || baseline.device != d || baseline.serial != d.serial || baseline.draft != string(draft) ||
			!baseline.state.equal(before) {
			return result, fmt.Errorf("%w: NETGEAR change-set preview is stale", switches.ErrConflict)
		}
	}
	plan, err := d.planVLANChangeSet(ctx, before, token, ops)
	if err != nil {
		result.Steps[len(plan)].Status = "failed_before_write"
		return result, err
	}

	current := before
	for i, change := range plan {
		step := &result.Steps[i]
		current, token, err = d.applyVLANChangeSetStep(ctx, current, token, change, step)
		result.Attempted = result.Attempted || step.Persistence != nil
		if err != nil {
			if step.Status == "uncertain" {
				scope := fmt.Sprintf("VLAN %d and related switch configuration", change.vid)
				if len(change.affected) != 0 {
					scope += " (affected ports: " + strings.Join(change.affected, ", ") + ")"
				}
				step.Warnings = append(step.Warnings, scope+" could not be verified")
			}
			if result.Attempted && !errors.Is(err, switches.ErrApplyUncertain) {
				err = fmt.Errorf("%w: %v", switches.ErrApplyUncertain, err)
			}
			return result, fmt.Errorf("step %d: %w", step.Step, err)
		}
	}
	return result, nil
}

func (d *device) readVLANChangeSetState(ctx context.Context) (vlanWriteState, error) {
	// Recheck the chassis without fetching another form token between writes.
	var info struct {
		nativeSystemIdentity
		Serial string `json:"sysSN"`
	}
	if err := d.get(ctx, "sys_info", &info); err != nil {
		return vlanWriteState{}, err
	}
	if !d.profile.matches(info.identity()) || info.Serial != d.serial {
		return vlanWriteState{}, fmt.Errorf("%w: NETGEAR change-set identity could not be verified", switches.ErrConflict)
	}
	return d.readVLANWriteState(ctx)
}

func (d *device) planVLANChangeSet(ctx context.Context, before vlanWriteState, token string, ops []changeset.Operation[switches.Mutation]) ([]vlanChangeSetStep, error) {
	plan := make([]vlanChangeSetStep, 0, len(ops))
	projected := before
	for _, op := range ops {
		change, err := d.planVLANChangeSetStep(ctx, projected, token, op)
		if err != nil {
			return plan, fmt.Errorf("step %d: %w", op.Step, err)
		}
		if len(change.native) != 0 {
			projected = change.native[len(change.native)-1].after
		}
		plan = append(plan, change)
	}
	return plan, nil
}

func (d *device) planVLANChangeSetStep(ctx context.Context, before vlanWriteState, token string, op changeset.Operation[switches.Mutation]) (vlanChangeSetStep, error) {
	if op.Force || op.Mutation.Resource != "vlan" {
		return vlanChangeSetStep{}, fmt.Errorf("%w: NETGEAR change sets support VLAN operations without force", switches.ErrUnsupported)
	}
	intent := op.Mutation.VLAN
	if intent == nil || intent.ID < 1 || intent.ID > 4093 {
		return vlanChangeSetStep{}, switches.ErrInvalidRequest
	}
	row := before.vlans[intent.ID]
	if err := intent.CheckBaseline(row.value); err != nil {
		return vlanChangeSetStep{}, err
	}
	change := vlanChangeSetStep{vid: intent.ID, preview: changeset.Step{
		Step: op.Step, Status: "unchanged", Before: before.result(intent.ID), After: before.result(intent.ID),
	}}
	// Copy resolves the exported default VLAN stanza as an update. Only the
	// observed VLAN 1/default-type row can be compared here; all other cases
	// still go through the normal writer's protection checks.
	const defaultVLANKind = 1
	if op.Mutation.Action == "update" && intent.ID == 1 && row.kind == defaultVLANKind &&
		(intent.Name != nil || intent.Tagged != nil || intent.Untagged != nil) &&
		(intent.Name == nil || (*intent.Name != "" && *intent.Name == row.value.Name)) &&
		matchesSpecifiedMembership(intent.Tagged, row.value.Tagged) &&
		matchesSpecifiedMembership(intent.Untagged, row.value.Untagged) {
		return change, nil
	}
	native, affected, err := d.planVLANWrite(before, op.Mutation.Action, *intent)
	if err != nil {
		return vlanChangeSetStep{}, err
	}
	change.native, change.affected = native, affected
	if len(native) == 0 {
		return change, nil
	}
	if !validFormToken(token) {
		return vlanChangeSetStep{}, errors.New("NETGEAR did not issue a configuration form token")
	}
	if err := d.checkWritePorts(ctx, affected); err != nil {
		return vlanChangeSetStep{}, err
	}
	change.preview.Status = "planned"
	change.preview.After = native[len(native)-1].after.result(intent.ID)
	// Stock GS308T 1.0.5.12 sends VLAN add, edit, delete and membership
	// responses through the same save routine used by the explicit save handler.
	change.preview.Warnings = []string{vlanAutosaveWarning}
	return change, nil
}

func matchesSpecifiedMembership(want *[]string, current []string) bool {
	return want == nil || slices.Equal(slices.Sorted(slices.Values(*want)), slices.Sorted(slices.Values(current)))
}

func (d *device) applyVLANChangeSetStep(ctx context.Context, current vlanWriteState, token string,
	change vlanChangeSetStep, step *changeset.Step) (vlanWriteState, string, error) {
	if len(change.native) == 0 {
		*step = change.preview
		return current, token, nil
	}
	step.Status, step.Before, step.Warnings = "failed_before_write", change.preview.Before, change.preview.Warnings
	for _, native := range change.native {
		if err := validateConfigurationStep(ctx, d, current, change.affected, token, d.readVLANChangeSetState, vlanWriteState.equal); err != nil {
			return current, token, err
		}
		if err := ctx.Err(); err != nil {
			return current, token, err
		}
		step.Status = "uncertain"
		step.Persistence = &changeset.Persistence{SaveMode: "automatic"}
		actual, nextToken, err := writeConfigurationStep(ctx, d, native, token, d.readVLANChangeSetState, vlanWriteState.equal)
		if err != nil {
			return current, token, err
		}
		if err := d.checkWritePorts(ctx, change.affected); err != nil {
			return current, token, err
		}
		current, token = actual, nextToken
	}
	step.Status, step.After = "verified", current.result(change.vid)
	return current, token, nil
}
