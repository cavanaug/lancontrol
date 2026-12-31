package tplink

import (
	"context"
	"fmt"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/switches"
)

type batchBaseline struct {
	device *device
	state  writeState
}

func (d *device) changeSetState(ctx context.Context) (writeState, error) {
	mac, err := d.readIdentity(ctx)
	if err != nil {
		return writeState{}, err
	}
	if mac == "" || mac != d.mac {
		return writeState{}, fmt.Errorf("%w: TP-Link device identity changed", switches.ErrConflict)
	}
	return d.readWriteState(ctx)
}

func (d *device) changeSet() changeset.Projected[switches.Mutation, writeState, writeStep] {
	return changeset.Projected[switches.Mutation, writeState, writeStep]{
		Plan: func(before writeState, op changeset.Operation[switches.Mutation]) ([]writeStep, func(writeState) any, error) {
			if op.Force || op.Mutation.Interface != nil && (op.Mutation.Interface.Force || op.Mutation.Interface.Isolated != nil) {
				return nil, nil, switches.ErrUnsupported
			}
			return before.planWrite(op.Mutation)
		},
		Run: d.runWrites,
		Verify: func(ctx context.Context, wanted writeState, _ []writeStep) error {
			actual, err := d.changeSetState(ctx)
			if err == nil && !wanted.equalConfig(actual) {
				return fmt.Errorf("TP-Link running configuration differs from the final draft")
			}
			return err
		},
		Uncertain: switches.ErrApplyUncertain,
	}
}

func (d *device) PreviewChangeSet(ctx context.Context, ops []changeset.Operation[switches.Mutation]) (changeset.Preview, error) {
	before, err := d.changeSetState(ctx)
	if err != nil {
		return changeset.Preview{}, err
	}
	return d.changeSet().Preview(ctx, before, ops, batchBaseline{d, before})
}

func (d *device) CommitChangeSet(ctx context.Context, ops []changeset.Operation[switches.Mutation], expected *changeset.Preview) (changeset.Result, error) {
	if d.mac == "" {
		return changeset.Result{}, switches.ErrUnsupported
	}
	lock, err := lockDevice("apply", d.mac)
	if err != nil {
		return changeset.Result{}, err
	}
	defer lock.Close()
	current, err := d.changeSetState(ctx)
	if err != nil {
		return changeset.Result{}, err
	}
	if expected != nil {
		baseline, ok := expected.Baseline.(batchBaseline)
		if !ok || baseline.device != d || !baseline.state.equalConfig(current) {
			return changeset.Result{}, fmt.Errorf("%w: TP-Link change-set preview is stale", switches.ErrConflict)
		}
	}
	return d.changeSet().Commit(ctx, current, ops)
}
