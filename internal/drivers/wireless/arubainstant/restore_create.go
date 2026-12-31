package arubainstant

import (
	"context"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

// File creation has a separate baseline from the session API. In particular,
// the file planner already matched the radio and comparison-only WLAN stanzas
// against a private running snapshot. Do not discard that comparison.
type instantFileCreateBaseline struct {
	ap   *AP
	step int
	plan instantCreatePlan
}

func (ap *AP) previewBackupCreate(ctx context.Context, op changeset.Operation[wireless.Mutation], expected wireless.RunningConfig) (changeset.Preview, error) {
	if reason := ap.OperatingModeRestriction(); reason != "" {
		return changeset.Preview{}, wireless.Unsupported(reason)
	}
	if op.Step <= 0 || op.Force {
		return changeset.Preview{}, wireless.Unsupported("Aruba Instant backup creation requires one managed WLAN without force")
	}
	if err := op.Mutation.Validate(); err != nil {
		return changeset.Preview{}, err
	}
	ap.mu.Lock()
	defer ap.mu.Unlock()
	plan, err := ap.planInstantCreate(ctx, *op.Mutation.WLAN)
	if err != nil {
		return changeset.Preview{}, err
	}
	if !sameInstantRestoreConfig(plan.config, expected) {
		return changeset.Preview{}, staleInstantPreview()
	}
	step := changeset.Step{Step: op.Step, Status: "planned", After: instantSessionWLAN(plan.ssid, "5.0", plan.vlan)}
	return changeset.Preview{Steps: []changeset.Step{step}, Baseline: instantFileCreateBaseline{ap: ap, step: op.Step, plan: plan}}, nil
}

func (ap *AP) commitBackupCreate(ctx context.Context, op changeset.Operation[wireless.Mutation], preview *changeset.Preview) (changeset.Result, error) {
	if preview == nil || op.Force {
		return changeset.Result{}, staleInstantPreview()
	}
	prior, ok := preview.Baseline.(instantFileCreateBaseline)
	if !ok || prior.ap != ap || prior.step != op.Step {
		return changeset.Result{}, staleInstantPreview()
	}
	if err := op.Mutation.Validate(); err != nil {
		return changeset.Result{}, err
	}
	if !prior.plan.matches(*op.Mutation.WLAN) {
		return changeset.Result{}, staleInstantPreview()
	}
	ap.mu.Lock()
	defer ap.mu.Unlock()
	_, err := ap.commitInstantCreate(ctx, prior.plan)
	step := changeset.Step{Step: op.Step, After: instantSessionWLAN(prior.plan.ssid, "5.0", prior.plan.vlan)}
	return instantSessionApplyResult(step, err)
}
