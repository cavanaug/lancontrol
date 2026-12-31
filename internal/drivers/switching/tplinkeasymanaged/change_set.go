package tplinkeasymanaged

import (
	"context"
	"fmt"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/switches"
)

type changeSetBaseline struct {
	device *device
	state  state
}

func (d *device) changeSet() changeset.Projected[switches.Mutation, state, writeStep] {
	return changeset.Projected[switches.Mutation, state, writeStep]{
		Plan: func(before state, op changeset.Operation[switches.Mutation]) ([]writeStep, func(state) any, error) {
			if op.Force || op.Mutation.Interface != nil && (op.Mutation.Interface.Force || op.Mutation.Interface.Isolated != nil) {
				return nil, nil, switches.ErrUnsupported
			}
			return d.planWrite(before, op.Mutation)
		},
		Run: d.runSteps,
		Verify: func(ctx context.Context, wanted state, _ []writeStep) error {
			actual, err := d.writeState(ctx)
			if err == nil && !wanted.equalConfig(actual) {
				return fmt.Errorf("TP-Link Easy Managed running configuration differs from the final draft")
			}
			return err
		},
		Uncertain: switches.ErrApplyUncertain,
	}
}

func (d *device) PreviewChangeSet(ctx context.Context, ops []changeset.Operation[switches.Mutation]) (changeset.Preview, error) {
	if d.mac == "" {
		return changeset.Preview{}, switches.ErrUnsupported
	}
	before, err := d.writeState(ctx)
	if err != nil {
		return changeset.Preview{}, err
	}
	return d.changeSet().Preview(ctx, before, ops, changeSetBaseline{d, before})
}

func (d *device) CommitChangeSet(ctx context.Context, ops []changeset.Operation[switches.Mutation], preview *changeset.Preview) (changeset.Result, error) {
	if d.mac == "" {
		return changeset.Result{}, switches.ErrUnsupported
	}
	lock, err := d.lockApply()
	if err != nil {
		return changeset.Result{}, err
	}
	defer lock.Close()
	before, err := d.writeState(ctx)
	if err != nil {
		return changeset.Result{}, err
	}
	if preview != nil {
		baseline, ok := preview.Baseline.(changeSetBaseline)
		if !ok || baseline.device != d || !baseline.state.equalConfig(before) {
			return changeset.Result{}, fmt.Errorf("%w: TP-Link Easy Managed change-set preview is stale", switches.ErrConflict)
		}
	}
	return d.changeSet().Commit(ctx, before, ops)
}
