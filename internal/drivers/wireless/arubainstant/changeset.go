package arubainstant

import (
	"context"
	"errors"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

var _ changeset.Service[wireless.Mutation] = (*AP)(nil)

// Only one managed WLAN mutation is admitted. Create and key plans contain
// private configuration for readback; it never crosses the API boundary.
type instantSessionBaseline struct {
	ap        *AP
	step      int
	operation string
	vlan      *int
	plan      instantWLANPlan
	create    *instantCreatePlan
	mpsk      *instantMPSKCreatePlan
	keyUpdate *instantKeyUpdatePlan
}

type sessionWLANState struct {
	SSID  string          `json:"ssid"`
	Bands []wireless.Band `json:"bands"`
	VLAN  int             `json:"vlan"`
}

func instantSessionWLAN(ssid, band string, vlan int) sessionWLANState {
	var bands []wireless.Band
	switch band {
	case "2.4":
		bands = []wireless.Band{wireless.Band2GHz}
	case "5.0":
		bands = []wireless.Band{wireless.Band5GHz}
	case "all":
		bands = []wireless.Band{wireless.Band2GHz, wireless.Band5GHz}
	}
	return sessionWLANState{SSID: ssid, Bands: bands, VLAN: vlan}
}

func (ap *AP) instantSessionOperation(ops []changeset.Operation[wireless.Mutation]) (changeset.Operation[wireless.Mutation], error) {
	if reason := ap.OperatingModeRestriction(); reason != "" {
		return changeset.Operation[wireless.Mutation]{}, wireless.Unsupported(reason)
	}
	if len(ops) != 1 || ops[0].Step <= 0 || ops[0].Force ||
		(ops[0].Mutation.Operation != wireless.CreateWLAN && ops[0].Mutation.Operation != wireless.UpdateWLAN && ops[0].Mutation.Operation != wireless.DeleteWLAN) {
		return changeset.Operation[wireless.Mutation]{}, wireless.Unsupported("Aruba Instant WLAN sessions accept one managed creation, update or deletion without force")
	}
	op := ops[0]
	if err := op.Mutation.Validate(); err != nil {
		return changeset.Operation[wireless.Mutation]{}, err
	}
	if op.Mutation.Operation == wireless.UpdateWLAN && op.Mutation.WLAN.Security != wireless.WPA2 {
		return changeset.Operation[wireless.Mutation]{}, wireless.Unsupported("Aruba Instant WLAN session updates require WPA2")
	}
	return op, nil
}

func instantSessionStep(op int, status string, plan instantWLANPlan) changeset.Step {
	step := changeset.Step{Step: op, Status: status}
	if plan.before.band != "" {
		step.Before = instantSessionWLAN(plan.ssid, plan.before.band, plan.before.vlan)
	}
	if plan.band != "" {
		step.After = instantSessionWLAN(plan.ssid, plan.band, plan.before.vlan)
	}
	return step
}

func (ap *AP) PreviewChangeSet(ctx context.Context, ops []changeset.Operation[wireless.Mutation]) (changeset.Preview, error) {
	op, err := ap.instantSessionOperation(ops)
	if err != nil {
		return changeset.Preview{}, err
	}
	ap.mu.Lock()
	defer ap.mu.Unlock()
	baseline := instantSessionBaseline{ap: ap, step: op.Step, operation: op.Mutation.Operation}
	if op.Mutation.Operation == wireless.CreateWLAN {
		if len(op.Mutation.WLAN.Credentials) > 1 {
			plan, err := ap.planInstantMPSKCreate(ctx, *op.Mutation.WLAN)
			if err != nil {
				return changeset.Preview{}, err
			}
			baseline.mpsk = &plan
			step := changeset.Step{Step: op.Step, Status: "planned", After: plan.publicState()}
			return changeset.Preview{Steps: []changeset.Step{step}, Baseline: baseline}, nil
		}
		plan, err := ap.planInstantCreate(ctx, *op.Mutation.WLAN)
		if err != nil {
			return changeset.Preview{}, err
		}
		baseline.create = &plan
		step := changeset.Step{Step: op.Step, Status: "planned", After: instantSessionWLAN(plan.ssid, "5.0", plan.vlan)}
		return changeset.Preview{Steps: []changeset.Step{step}, Baseline: baseline}, nil
	}
	if op.Mutation.Operation == wireless.UpdateWLAN && op.Mutation.WLAN.Credentials != nil {
		plan, err := ap.planInstantKeyUpdate(ctx, op.Mutation)
		if err != nil {
			return changeset.Preview{}, err
		}
		baseline.keyUpdate = &plan
		status := "unchanged"
		if plan.wlan.change.Changed {
			status = "planned"
		}
		step := instantSessionStep(op.Step, status, plan.wlan)
		return changeset.Preview{Steps: []changeset.Step{step}, Baseline: baseline}, nil
	}
	plan, err := ap.planInstantWLAN(ctx, op.Mutation)
	if err != nil {
		return changeset.Preview{}, err
	}
	if op.Mutation.WLAN != nil && op.Mutation.WLAN.VLAN != nil {
		baseline.vlan = new(*op.Mutation.WLAN.VLAN)
	}
	baseline.plan = plan
	status := "unchanged"
	if plan.change.Changed {
		status = "planned"
	}
	step := instantSessionStep(op.Step, status, plan)
	return changeset.Preview{Steps: []changeset.Step{step}, Baseline: baseline}, nil
}

func staleInstantPreview() error {
	return wireless.Conflict("stale_preview", "Aruba Instant WLAN state or intent changed; preview the operation again")
}

func (ap *AP) CommitChangeSet(ctx context.Context, ops []changeset.Operation[wireless.Mutation], expected *changeset.Preview) (changeset.Result, error) {
	op, err := ap.instantSessionOperation(ops)
	if err != nil {
		return changeset.Result{}, err
	}
	if expected == nil {
		return changeset.Result{}, staleInstantPreview()
	}
	baseline, ok := expected.Baseline.(instantSessionBaseline)
	if !ok || baseline.ap != ap || baseline.step != op.Step || baseline.operation != op.Mutation.Operation {
		return changeset.Result{}, staleInstantPreview()
	}
	if op.Mutation.Operation == wireless.CreateWLAN {
		if baseline.mpsk != nil {
			if ap.verifiedOnly || !baseline.mpsk.matches(*op.Mutation.WLAN) {
				return changeset.Result{}, staleInstantPreview()
			}
			ap.mu.Lock()
			defer ap.mu.Unlock()
			plan := *baseline.mpsk
			step := changeset.Step{Step: op.Step, After: plan.publicState()}
			_, err := ap.commitInstantMPSKCreate(ctx, plan)
			return instantSessionApplyResult(step, err)
		}
		if baseline.create == nil || !baseline.create.matches(*op.Mutation.WLAN) {
			return changeset.Result{}, staleInstantPreview()
		}
		ap.mu.Lock()
		defer ap.mu.Unlock()
		plan := *baseline.create
		step := changeset.Step{Step: op.Step, After: instantSessionWLAN(plan.ssid, "5.0", plan.vlan)}
		_, err := ap.commitInstantCreate(ctx, plan)
		return instantSessionApplyResult(step, err)
	}
	if op.Mutation.Operation == wireless.UpdateWLAN && (baseline.keyUpdate != nil || op.Mutation.WLAN.Credentials != nil) {
		if baseline.keyUpdate == nil || !baseline.keyUpdate.matches(*op.Mutation.WLAN) {
			return changeset.Result{}, staleInstantPreview()
		}
		ap.mu.Lock()
		defer ap.mu.Unlock()
		plan := *baseline.keyUpdate
		step := instantSessionStep(op.Step, "unchanged", plan.wlan)
		change, err := ap.commitInstantKeyUpdate(ctx, plan)
		if err == nil && !change.Changed {
			return changeset.Result{Steps: []changeset.Step{step}}, nil
		}
		return instantSessionApplyResult(step, err)
	}
	if baseline.plan.ssid != op.Mutation.SSID {
		return changeset.Result{}, staleInstantPreview()
	}
	if op.Mutation.WLAN != nil {
		vlan := op.Mutation.WLAN.VLAN
		if baseline.plan.band != instantBand(op.Mutation.WLAN.Bands) || (baseline.vlan == nil) != (vlan == nil) ||
			vlan != nil && *baseline.vlan != *vlan {
			return changeset.Result{}, staleInstantPreview()
		}
	}
	ap.mu.Lock()
	defer ap.mu.Unlock()
	current, err := ap.planInstantWLAN(ctx, op.Mutation)
	if err != nil {
		return changeset.Result{}, err
	}
	if !baseline.plan.before.equal(current.before) || baseline.plan.change.Changed != current.change.Changed {
		return changeset.Result{}, staleInstantPreview()
	}
	step := instantSessionStep(op.Step, "unchanged", current)
	if !current.change.Changed {
		return changeset.Result{Steps: []changeset.Step{step}}, nil
	}
	_, err = ap.commitInstantWLAN(ctx, current)
	return instantSessionApplyResult(step, err)
}

func instantSessionApplyResult(step changeset.Step, err error) (changeset.Result, error) {
	if err != nil {
		var failure *wireless.Failure
		attempted := errors.As(err, &failure) && failure.Code == "apply_uncertain"
		step.Status = "failed_before_write"
		if attempted {
			step.Status = "uncertain"
		}
		return changeset.Result{Steps: []changeset.Step{step}, Attempted: attempted}, err
	}
	step.Status = "verified"
	step.Persistence = &changeset.Persistence{SaveMode: "separate_save"}
	return changeset.Result{Steps: []changeset.Step{step}, Attempted: true}, nil
}
