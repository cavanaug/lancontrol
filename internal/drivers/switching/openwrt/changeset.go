package openwrt

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"

	"github.com/cavanaug/switchctl/internal/changeset"
	"github.com/cavanaug/switchctl/internal/switches"
)

type syslogChangeSetBaseline struct {
	device *device
	boot   string
	digest [sha256.Size]byte
	draft  [2]syslogChangeSetIntent
}

type syslogChangeSetIntent struct {
	step   int
	action string
	host   string
	port   int // Zero means the intent leaves the native port unspecified.
}

type syslogChangeSetPlan struct {
	before   syslogState
	after    switches.SyslogConfig
	baseline syslogChangeSetBaseline
	steps    []changeset.Step
}

func (d *device) PreviewChangeSet(ctx context.Context, ops []changeset.Operation[switches.Mutation]) (changeset.Preview, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	plan, _, err := d.planSyslogChangeSet(ctx, ops, nil)
	if err != nil {
		return changeset.Preview{}, err
	}
	return changeset.Preview{Steps: plan.steps, Baseline: plan.baseline}, nil
}

func (d *device) CommitChangeSet(ctx context.Context, ops []changeset.Operation[switches.Mutation], expected *changeset.Preview) (changeset.Result, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	plan, failedStep, err := d.planSyslogChangeSet(ctx, ops, expected)
	if err != nil {
		result := changeset.Result{Steps: make([]changeset.Step, len(ops))}
		for i, op := range ops {
			result.Steps[i] = changeset.Step{Step: op.Step, Status: "not_attempted"}
		}
		if failedStep >= 0 {
			result.Steps[failedStep].Status = "failed_before_write"
		}
		return result, err
	}
	result := changeset.Result{Steps: plan.steps}
	if len(plan.steps) == 0 || plan.steps[0].Status == "unchanged" {
		return result, nil
	}

	// Both logical steps of a replacement use the same guarded transaction.
	// No native state exists between the delete and create in the preview.
	err = d.applySyslog(ctx, plan.before, plan.after)
	result.Attempted = err == nil || errors.Is(err, switches.ErrApplyUncertain)
	for i := range result.Steps {
		step := &result.Steps[i]
		if result.Attempted {
			step.Persistence = &changeset.Persistence{SaveMode: "automatic"}
		}
		switch {
		case err == nil:
			step.Status = "verified"
		case result.Attempted:
			step.Status, step.After = "uncertain", nil
		case i == 0:
			step.Status, step.After = "failed_before_write", nil
		default:
			*step = changeset.Step{Step: step.Step, Status: "not_attempted"}
		}
	}
	return result, err
}

// planSyslogChangeSet validates and projects up to two typed operations. The
// caller holds d.mu, which also protects the one-shot syslog entry point.
func (d *device) planSyslogChangeSet(ctx context.Context, ops []changeset.Operation[switches.Mutation], expected *changeset.Preview) (syslogChangeSetPlan, int, error) {
	if !d.supportsSyslog(ctx) || len(ops) > 2 {
		return syslogChangeSetPlan{}, -1, switches.ErrUnsupported
	}
	plan := syslogChangeSetPlan{
		baseline: syslogChangeSetBaseline{device: d},
		steps:    make([]changeset.Step, len(ops)),
	}
	for i, op := range ops {
		request := op.Mutation
		if request.Resource != "syslog" || op.Force {
			return plan, i, fmt.Errorf("step %d: %w", op.Step, switches.ErrUnsupported)
		}
		if err := request.Syslog.Validate(request.Action); err != nil {
			return plan, i, fmt.Errorf("step %d: %w", op.Step, err)
		}
		intent := syslogChangeSetIntent{step: op.Step, action: request.Action, host: request.Syslog.Host}
		if request.Syslog.Port != nil {
			intent.port = *request.Syslog.Port
		}
		plan.baseline.draft[i] = intent
	}
	replacing := len(ops) == 2
	if replacing {
		remove, add := plan.baseline.draft[0], plan.baseline.draft[1]
		if remove.action != "delete" || add.action != "create" ||
			strings.TrimSuffix(switches.SyslogHostKey(remove.host), ".") == switches.SyslogHostKey(add.host) {
			return plan, -1, fmt.Errorf("%w: grouped OpenWrt syslog changes require deleting the existing destination before creating a different one", switches.ErrUnsupported)
		}
	}
	if len(ops) > 0 {
		board, err := d.readBoard(ctx)
		if err != nil {
			return plan, -1, err
		}
		if board.identity != d.identity {
			return plan, -1, fmt.Errorf("%w: OpenWrt identity changed", switches.ErrConflict)
		}
		plan.before, err = d.readCleanSyslog(ctx)
		if err != nil {
			return plan, -1, err
		}
		plan.baseline.boot, plan.baseline.digest = plan.before.boot, plan.before.digest
	}
	if expected != nil {
		baseline, ok := expected.Baseline.(syslogChangeSetBaseline)
		if !ok || baseline != plan.baseline {
			return plan, -1, fmt.Errorf("%w: OpenWrt syslog preview is stale", switches.ErrConflict)
		}
	}

	projected := plan.before
	for i, op := range ops {
		change, err := projected.plan(op.Mutation.Action, *op.Mutation.Syslog)
		if err != nil {
			return plan, i, fmt.Errorf("step %d: %w", op.Step, err)
		}
		if replacing && !change.Changed {
			return plan, i, fmt.Errorf("step %d: %w: the old OpenWrt syslog destination is no longer configured", op.Step, switches.ErrConflict)
		}
		projected.config = change.After.(switches.SyslogConfig)
		step := changeset.Step{Step: op.Step, Status: "unchanged", Before: change.Before, After: change.After}
		if change.Changed {
			step.Status = "planned"
			step.Warnings = []string{"OpenWrt automatically saves syslog changes and reloads the log service."}
			if replacing {
				step.Warnings = append(step.Warnings, "Both steps replace the destination in one write.")
			}
		}
		plan.steps[i] = step
	}
	plan.after = projected.config
	if replacing && *plan.before.config.Enabled != *plan.after.Enabled {
		return plan, 1, fmt.Errorf("%w: grouped OpenWrt syslog changes require remote logging to already be enabled", switches.ErrUnsupported)
	}
	return plan, -1, nil
}
