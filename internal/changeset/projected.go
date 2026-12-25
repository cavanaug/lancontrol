package changeset

import (
	"context"
	"errors"
	"fmt"
	"slices"
)

// Projected reuses a driver's single-operation planner and checked native
// executor. Run with apply=false must only check and project state. Drivers
// own identity checks, preview comparison and locking around Commit.
type Projected[T, S, N any] struct {
	Plan          func(S, Operation[T]) ([]N, func(S) any, error)
	Run           func(context.Context, S, []N, bool) (S, error)
	ValidateFinal func(S) error
	Verify        func(context.Context, S, []N) error
	Uncertain     error
}

type projectedStep[S, N any] struct {
	native []N
	value  func(S) any
}

func (p Projected[T, S, N]) preflight(ctx context.Context, before S, ops []Operation[T], preview []Step) ([]projectedStep[S, N], S, error) {
	plan := make([]projectedStep[S, N], 0, len(ops))
	for i, op := range ops {
		native, value, err := p.Plan(before, op)
		if err != nil {
			return plan, before, err
		}
		after, err := p.Run(ctx, before, native, false)
		if err != nil {
			return plan, before, err
		}
		plan = append(plan, projectedStep[S, N]{native, value})
		if preview != nil {
			status := "planned"
			if len(native) == 0 {
				status = "unchanged"
			}
			preview[i] = Step{Step: op.Step, Status: status, Before: value(before), After: value(after)}
		}
		before = after
	}
	if p.ValidateFinal != nil {
		return plan, before, p.ValidateFinal(before)
	}
	return plan, before, nil
}

func (p Projected[T, S, N]) Preview(ctx context.Context, state S, ops []Operation[T], baseline any) (Preview, error) {
	preview := Preview{Steps: make([]Step, len(ops)), Baseline: baseline}
	if plan, _, err := p.preflight(ctx, state, ops, preview.Steps); err != nil {
		if len(plan) == len(ops) {
			return Preview{}, fmt.Errorf("final configuration: %w", err)
		}
		return Preview{}, fmt.Errorf("step %d: %w", ops[len(plan)].Step, err)
	}
	return preview, nil
}

func (p Projected[T, S, N]) Commit(ctx context.Context, current S, ops []Operation[T]) (Result, error) {
	result := Result{Steps: make([]Step, len(ops))}
	for i, op := range ops {
		result.Steps[i] = Step{Step: op.Step, Status: "not_attempted"}
	}
	plan, desired, err := p.preflight(ctx, current, ops, nil)
	if err != nil {
		if len(plan) == len(ops) {
			return result, fmt.Errorf("final configuration: %w", err)
		}
		step := &result.Steps[len(plan)]
		step.Status = "failed_before_write"
		return result, fmt.Errorf("step %d: %w", step.Step, err)
	}
	if p.Verify == nil && slices.ContainsFunc(plan, func(step projectedStep[S, N]) bool { return len(step.native) != 0 }) {
		return result, errors.New("missing final change-set verifier")
	}
	var native []N
	for i, change := range plan {
		step := &result.Steps[i]
		step.Before = change.value(current)
		if len(change.native) == 0 {
			step.Status, step.After = "unchanged", step.Before
			continue
		}
		after, err := p.Run(ctx, current, change.native, true)
		if err != nil {
			step.Status = "failed_before_write"
			if errors.Is(err, p.Uncertain) {
				step.Status = "uncertain"
				step.Persistence = unknownPersistence()
				result.Attempted = true
			} else if result.Attempted {
				err = fmt.Errorf("%w: %v", p.Uncertain, err)
			}
			return result, fmt.Errorf("step %d: %w", step.Step, err)
		}
		result.Attempted = true
		step.Status, step.After = "verified", change.value(after)
		step.Persistence = unknownPersistence()
		native = append(native, change.native...)
		current = after
	}
	if result.Attempted {
		if err := p.Verify(ctx, desired, native); err != nil {
			for i := range result.Steps {
				step := &result.Steps[i]
				if step.Status == "verified" {
					step.Status = "uncertain"
					step.After = nil
					step.Warnings = append(step.Warnings, "The final change set could not be verified.")
				}
			}
			return result, fmt.Errorf("%w: final change-set readback: %v", p.Uncertain, err)
		}
	}
	return result, nil
}

func unknownPersistence() *Persistence {
	return &Persistence{SaveMode: "unknown"}
}
