package hrui

import (
	"context"
	"fmt"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/switches"
)

// Only the SL-SWTGW218AS V1.1/V1.9 services bind this writer.
type changeSetWriter struct{ device *Device }

type changeSetBaseline struct {
	device *Device
	state  switchState
}

func (w changeSetWriter) planner() changeset.Projected[switches.Mutation, switchState, *Plan] {
	return changeset.Projected[switches.Mutation, switchState, *Plan]{
		Plan:      w.plan,
		Run:       w.run,
		Verify:    w.verify,
		Uncertain: switches.ErrApplyUncertain,
	}
}

func (w changeSetWriter) verify(ctx context.Context, expected switchState, plans []*Plan) error {
	if err := w.device.checkWriteIdentity(ctx); err != nil {
		return err
	}
	actual, err := w.device.snapshot(ctx)
	if err != nil {
		return err
	}
	if !actual.equal(expected) {
		return fmt.Errorf("HRUI running configuration differs from the final draft")
	}
	for _, plan := range plans {
		_, _, ports, err := plan.writeForm()
		if err != nil {
			return err
		}
		if len(ports) > 0 {
			if err := w.device.checkWritePorts(ctx, ports); err != nil {
				return err
			}
		}
	}
	return nil
}

func (w changeSetWriter) plan(before switchState, op changeset.Operation[switches.Mutation]) ([]*Plan, func(switchState) any, error) {
	intent := op.Mutation.Interface
	if op.Force || intent != nil && (intent.Force || intent.Isolated != nil) {
		return nil, nil, switches.ErrUnsupported
	}
	plan, err := w.device.planMutation(op.Mutation, func() (switchState, error) { return before, nil })
	if err != nil {
		return nil, nil, err
	}
	value := func(state switchState) any {
		if plan.port != nil {
			// The session diff represents configuration, not current carrier or
			// administrative status, which this native form does not change.
			return switches.InterfaceFromPort(state.ports[plan.port.Port], switches.PortStatus{})
		}
		return state.vlanResource(plan.vlanID)
	}
	if plan.before.equal(plan.desired()) {
		return nil, value, nil
	}
	return []*Plan{plan}, value, nil
}

func (w changeSetWriter) run(ctx context.Context, before switchState, plans []*Plan, apply bool) (switchState, error) {
	if len(plans) == 0 {
		return before, nil
	}
	plan := plans[0]
	if !apply {
		// Validate dependencies against projected config. Protection inputs
		// are live and none of the allowed forms is meant to change them.
		_, _, affected, err := plan.writeForm()
		if err != nil {
			return switchState{}, err
		}
		if len(affected) != 0 {
			if err := w.device.checkWritePorts(ctx, affected); err != nil {
				return switchState{}, err
			}
		}
		return plan.desired(), nil
	}
	// The session already holds the same lock as Plan.Apply. prepare checks
	// the full expected intermediate state immediately before the POST.
	attempted, err := plan.applyLocked(ctx)
	if err != nil {
		if attempted {
			return switchState{}, fmt.Errorf("%w: %v", switches.ErrApplyUncertain, err)
		}
		return switchState{}, err
	}
	// applyLocked compared the full native VLAN/PVID readback to this state.
	return plan.desired(), nil
}

func (w changeSetWriter) PreviewChangeSet(ctx context.Context, ops []changeset.Operation[switches.Mutation]) (changeset.Preview, error) {
	if err := w.device.checkWriteIdentity(ctx); err != nil {
		return changeset.Preview{}, err
	}
	before, err := w.device.snapshot(ctx)
	if err != nil {
		return changeset.Preview{}, err
	}
	preview, err := w.planner().Preview(ctx, before, ops, changeSetBaseline{w.device, before})
	if err != nil {
		return changeset.Preview{}, err
	}
	// Confirm the configuration baseline after reading port protection.
	current, err := w.device.snapshot(ctx)
	if err != nil {
		return changeset.Preview{}, err
	}
	if !before.equal(current) {
		return changeset.Preview{}, staleChangeSetPreview()
	}
	return preview, nil
}

func (w changeSetWriter) CommitChangeSet(ctx context.Context, ops []changeset.Operation[switches.Mutation], expected *changeset.Preview) (changeset.Result, error) {
	lockDir, err := switches.ApplyLockDir()
	if err != nil {
		return changeset.Result{}, err
	}
	return w.commitChangeSet(ctx, ops, expected, lockDir)
}

func (w changeSetWriter) commitChangeSet(ctx context.Context, ops []changeset.Operation[switches.Mutation], expected *changeset.Preview, lockDir string) (changeset.Result, error) {
	lock, err := w.device.lockApply(lockDir)
	if err != nil {
		return changeset.Result{}, err
	}
	defer lock.Unlock()
	if err := w.device.checkWriteIdentity(ctx); err != nil {
		return changeset.Result{}, err
	}
	before, err := w.device.snapshot(ctx)
	if err != nil {
		return changeset.Result{}, err
	}
	if expected != nil {
		baseline, ok := expected.Baseline.(changeSetBaseline)
		if !ok || baseline.device != w.device || !baseline.state.equal(before) {
			return changeset.Result{}, staleChangeSetPreview()
		}
	}
	return w.planner().Commit(ctx, before, ops)
}

func staleChangeSetPreview() error {
	return fmt.Errorf("%w: HRUI change-set preview is stale", switches.ErrConflict)
}
