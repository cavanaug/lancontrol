package tplinkjetstream

import (
	"context"
	"fmt"
	"slices"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/switches"
)

type replayChangeSetBaseline struct {
	replay *replayMutator
	state  snapshotState
}

type replayOperation struct {
	mutation switches.Mutation
	result   switches.Result
	native   []replayStep
}

func planReplayChangeSet(state snapshotState, operations []changeset.Operation[switches.Mutation]) ([]replayOperation, error) {
	plan := make([]replayOperation, 0, len(operations))
	for _, operation := range operations {
		mutation := operation.Mutation
		if operation.Force || mutation.Interface != nil && mutation.Interface.Force {
			return plan, fmt.Errorf("step %d: %w: TP-Link replay does not support force", operation.Step, switches.ErrUnsupported)
		}
		if mutation.Interface != nil && mutation.Interface.Isolated != nil {
			return plan, fmt.Errorf("step %d: %w: TP-Link replay does not support interface isolation", operation.Step, switches.ErrUnsupported)
		}
		result, native, err := state.planReplayMutation(mutation)
		if err != nil {
			return plan, fmt.Errorf("step %d: %w", operation.Step, err)
		}
		plan = append(plan, replayOperation{mutation: mutation, result: result, native: native})
		if len(native) != 0 {
			state = native[len(native)-1].want
		}
	}
	return plan, nil
}

func (r *replayMutator) PreviewChangeSet(ctx context.Context, operations []changeset.Operation[switches.Mutation]) (changeset.Preview, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	before, err := r.snapshot(ctx)
	if err != nil {
		return changeset.Preview{}, err
	}
	plan, err := planReplayChangeSet(before, operations)
	if err != nil {
		return changeset.Preview{}, err
	}
	preview := changeset.Preview{
		Steps:    make([]changeset.Step, len(plan)),
		Baseline: replayChangeSetBaseline{replay: r, state: before},
	}
	for i, operation := range plan {
		status := "planned"
		if len(operation.native) == 0 {
			status = "unchanged"
		}
		preview.Steps[i] = changeset.Step{
			Step:   operations[i].Step,
			Status: status,
			Before: detachReplayValue(operation.result.Before),
			After:  detachReplayValue(operation.result.After),
		}
	}
	return preview, nil
}

// A preview's VLAN membership must not alias the opaque baseline.
func detachReplayValue(value any) any {
	if vlan, ok := value.(switches.VLAN); ok {
		vlan.Tagged = slices.Clone(vlan.Tagged)
		vlan.Untagged = slices.Clone(vlan.Untagged)
		return vlan
	}
	if trunk, ok := value.(switches.TrunkVLAN); ok {
		trunk.Allowed = slices.Clone(trunk.Allowed)
		return trunk
	}
	return value
}

func (r *replayMutator) CommitChangeSet(ctx context.Context, operations []changeset.Operation[switches.Mutation], preview *changeset.Preview) (changeset.Result, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	result := changeset.Result{Steps: make([]changeset.Step, len(operations))}
	for i, operation := range operations {
		result.Steps[i] = changeset.Step{Step: operation.Step, Status: "not_attempted"}
	}
	current, err := r.snapshot(ctx)
	if err != nil {
		return result, err
	}
	if preview != nil {
		baseline, ok := preview.Baseline.(replayChangeSetBaseline)
		if !ok || baseline.replay != r || baseline.state.boot != current.boot || !sameSnapshotState(baseline.state, current) {
			return result, fmt.Errorf("%w: TP-Link replay preview is stale", switches.ErrConflict)
		}
	}
	plan, err := planReplayChangeSet(current, operations)
	if err != nil {
		result.Steps[len(plan)].Status = "failed_before_write"
		return result, err
	}
	for i, operation := range plan {
		step := &result.Steps[i]
		current, err = r.applyReplayOperation(ctx, current, operation, step)
		result.Attempted = result.Attempted || step.Persistence != nil
		if err != nil {
			step.Status = "failed_before_write"
			if step.Persistence != nil {
				step.Status = "uncertain"
			}
			if result.Attempted {
				err = fmt.Errorf("%w: %v", switches.ErrApplyUncertain, err)
			}
			return result, fmt.Errorf("step %d: %w", step.Step, err)
		}
	}
	return result, nil
}

func (r *replayMutator) applyReplayOperation(ctx context.Context, expected snapshotState, operation replayOperation, step *changeset.Step) (snapshotState, error) {
	current, err := r.revalidateReplayState(ctx, expected)
	if err != nil {
		return snapshotState{}, err
	}
	step.Before = current.replayValue(operation.mutation)
	for i, native := range operation.native {
		if i > 0 {
			current, err = r.revalidateReplayState(ctx, current)
			if err != nil {
				return snapshotState{}, err
			}
		}
		next, sent, err := r.applyReplayStep(ctx, native)
		if sent && step.Persistence == nil {
			step.Persistence = &changeset.Persistence{SaveMode: "unknown"}
		}
		if err != nil {
			return snapshotState{}, err
		}
		current = next
	}
	step.Status = "unchanged"
	if len(operation.native) != 0 {
		step.Status = "verified"
	}
	step.After = current.replayValue(operation.mutation)
	return current, nil
}

func (s snapshotState) replayValue(mutation switches.Mutation) any {
	if mutation.Resource == "interface" {
		port := mutation.Interface.Port
		return s.ports[port].iface(port)
	}
	if mutation.Resource == "trunk_vlan" {
		if trunk, ok := s.eosTrunk(mutation.TrunkVLAN.Port); ok {
			return trunk
		}
		return nil
	}
	if vlan, ok := s.vlans[mutation.VLAN.ID]; ok {
		return vlan
	}
	return nil
}
