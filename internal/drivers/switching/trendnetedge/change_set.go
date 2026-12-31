package trendnetedge

import (
	"context"
	"fmt"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/switches"
)

type changeSetBaseline struct {
	device *device
	state  writeState
}

func (d *device) changeSet() changeset.Projected[switches.Mutation, writeState, writePlan] {
	return changeset.Projected[switches.Mutation, writeState, writePlan]{
		Plan: func(before writeState, op changeset.Operation[switches.Mutation]) ([]writePlan, func(writeState) any, error) {
			intent := op.Mutation.Interface
			if op.Force || intent != nil && (intent.Force || intent.Isolated != nil) {
				return nil, nil, switches.ErrUnsupported
			}
			plan, err := d.planMutation(before, op.Mutation)
			if err != nil {
				return nil, nil, err
			}
			value := func(s writeState) any {
				if intent != nil {
					return s.managedInterface(d.portIndex(intent.Port))
				}
				if vlan, found := s.vlans[op.Mutation.VLAN.ID]; found {
					return vlan.resource()
				}
				return nil
			}
			if !plan.result.Changed {
				return nil, value, nil
			}
			return []writePlan{plan}, value, nil
		},
		Run: func(ctx context.Context, before writeState, plans []writePlan, apply bool) (writeState, error) {
			if len(plans) == 0 {
				return before, nil
			}
			if !apply {
				return plans[0].after, nil
			}
			return d.applyWritePlan(ctx, before, plans[0])
		},
		Verify: func(ctx context.Context, wanted writeState, _ []writePlan) error {
			if err := d.checkIdentity(ctx); err != nil {
				return err
			}
			actual, err := d.readWriteState(ctx)
			if err == nil && !wanted.sameConfig(actual) {
				return fmt.Errorf("EdgeSmart running configuration differs from the final draft")
			}
			return err
		},
		Uncertain: switches.ErrApplyUncertain,
	}
}

func (d *device) PreviewChangeSet(ctx context.Context, ops []changeset.Operation[switches.Mutation]) (changeset.Preview, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.checkIdentity(ctx); err != nil {
		return changeset.Preview{}, err
	}
	before, err := d.readWriteState(ctx)
	if err != nil {
		return changeset.Preview{}, err
	}
	return d.changeSet().Preview(ctx, before, ops, changeSetBaseline{d, before})
}

func (d *device) CommitChangeSet(ctx context.Context, ops []changeset.Operation[switches.Mutation], preview *changeset.Preview) (changeset.Result, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	lock, err := lockApply(d.mac)
	if err != nil {
		return changeset.Result{}, err
	}
	defer lock.Close()
	if err := d.checkIdentity(ctx); err != nil {
		return changeset.Result{}, err
	}
	before, err := d.readWriteState(ctx)
	if err != nil {
		return changeset.Result{}, err
	}
	if preview != nil {
		baseline, ok := preview.Baseline.(changeSetBaseline)
		if !ok || baseline.device != d || !baseline.state.sameConfig(before) {
			return changeset.Result{}, fmt.Errorf("%w: EdgeSmart change-set preview is stale", switches.ErrConflict)
		}
	}
	return d.changeSet().Commit(ctx, before, ops)
}
