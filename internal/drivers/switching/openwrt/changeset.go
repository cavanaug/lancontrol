package openwrt

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/switches"
)

type changeSetBaseline struct {
	device           *device
	hasSyslog        bool
	syslogBoot       string
	syslogDigest     [sha256.Size]byte
	syslogDraft      [2]syslogChangeSetIntent
	syslogCount      int
	hasManagementWeb bool
	luciBoot         string
	luciDigest       [sha256.Size]byte
	managementWeb    managementWebChangeSetIntent
}

type syslogChangeSetIntent struct {
	index  int
	step   int
	action string
	host   string
	port   int // Zero means the intent leaves the native port unspecified.
}

type managementWebChangeSetIntent struct {
	index              int
	step               int
	idleTimeoutMinutes int
}

type changeSetPlan struct {
	hasSyslog            bool
	syslogBefore         syslogState
	syslogAfter          switches.SyslogConfig
	syslogChanged        bool
	syslogIndices        []int
	hasManagementWeb     bool
	luciBefore           luciTimeoutState
	managementWebAfter   switches.ManagementWeb
	managementWebChanged bool
	managementWebIndex   int
	baseline             changeSetBaseline
	steps                []changeset.Step
}

func (d *device) PreviewChangeSet(ctx context.Context, ops []changeset.Operation[switches.Mutation]) (changeset.Preview, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	plan, _, err := d.planChangeSet(ctx, ops, nil)
	if err != nil {
		return changeset.Preview{}, err
	}
	return changeset.Preview{Steps: plan.steps, Baseline: plan.baseline}, nil
}

func (d *device) CommitChangeSet(ctx context.Context, ops []changeset.Operation[switches.Mutation], expected *changeset.Preview) (changeset.Result, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	plan, failedStep, err := d.planChangeSet(ctx, ops, expected)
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
	if len(plan.steps) == 0 || (!plan.syslogChanged && !plan.managementWebChanged) {
		return changeset.Result{Steps: plan.steps}, nil
	}

	result := changeset.Result{Steps: make([]changeset.Step, len(ops))}
	for i, op := range ops {
		result.Steps[i] = changeset.Step{Step: op.Step, Status: "not_attempted"}
	}
	syslogDone := false
	for i, op := range ops {
		switch op.Mutation.Resource {
		case "syslog":
			if syslogDone {
				continue
			}
			syslogDone = true
			if !plan.syslogChanged {
				for _, idx := range plan.syslogIndices {
					result.Steps[idx] = plan.steps[idx]
				}
				continue
			}
			// Both logical steps of a replacement use the same guarded transaction.
			// No native state exists between the delete and create in the preview.
			err := d.applySyslog(ctx, plan.syslogBefore, plan.syslogAfter)
			attempted := err == nil || errors.Is(err, switches.ErrApplyUncertain)
			result.Attempted = result.Attempted || attempted
			for j, idx := range plan.syslogIndices {
				step := plan.steps[idx]
				if attempted {
					step.Persistence = &changeset.Persistence{SaveMode: "automatic"}
				}
				switch {
				case err == nil:
					step.Status = "verified"
				case attempted:
					step.Status, step.After = "uncertain", nil
				case j == 0:
					step.Status, step.After = "failed_before_write", nil
				default:
					step = changeset.Step{Step: step.Step, Status: "not_attempted"}
				}
				result.Steps[idx] = step
			}
			if err != nil {
				if result.Attempted && !errors.Is(err, switches.ErrApplyUncertain) {
					err = fmt.Errorf("%w: %v", switches.ErrApplyUncertain, err)
				}
				return result, err
			}
		case "management_web":
			if !plan.managementWebChanged {
				result.Steps[i] = plan.steps[i]
				continue
			}
			err := d.applyManagementWeb(ctx, plan.luciBefore, plan.managementWebAfter)
			attempted := err == nil || errors.Is(err, switches.ErrApplyUncertain)
			result.Attempted = result.Attempted || attempted
			step := plan.steps[i]
			if attempted {
				step.Persistence = &changeset.Persistence{SaveMode: "automatic"}
			}
			switch {
			case err == nil:
				step.Status = "verified"
			case attempted:
				step.Status, step.After = "uncertain", nil
			default:
				step.Status, step.After = "failed_before_write", nil
			}
			result.Steps[i] = step
			if err != nil {
				if result.Attempted && !errors.Is(err, switches.ErrApplyUncertain) {
					err = fmt.Errorf("%w: %v", switches.ErrApplyUncertain, err)
				}
				return result, err
			}
		}
	}
	return result, nil
}

// planChangeSet validates and projects typed syslog and management_web
// operations. The caller holds d.mu, which also protects one-shot writers.
func (d *device) planChangeSet(ctx context.Context, ops []changeset.Operation[switches.Mutation], expected *changeset.Preview) (changeSetPlan, int, error) {
	if !d.supportsSyslog(ctx) {
		return changeSetPlan{}, -1, switches.ErrUnsupported
	}
	plan := changeSetPlan{
		baseline: changeSetBaseline{device: d},
		steps:    make([]changeset.Step, len(ops)),
	}
	for i, op := range ops {
		request := op.Mutation
		if op.Force {
			return plan, i, fmt.Errorf("step %d: %w", op.Step, switches.ErrUnsupported)
		}
		switch request.Resource {
		case "syslog":
			if plan.baseline.syslogCount >= 2 {
				return plan, i, fmt.Errorf("step %d: %w", op.Step, switches.ErrUnsupported)
			}
			if err := request.Syslog.Validate(request.Action); err != nil {
				return plan, i, fmt.Errorf("step %d: %w", op.Step, err)
			}
			intent := syslogChangeSetIntent{index: i, step: op.Step, action: request.Action, host: request.Syslog.Host}
			if request.Syslog.Port != nil {
				intent.port = *request.Syslog.Port
			}
			plan.baseline.syslogDraft[plan.baseline.syslogCount] = intent
			plan.baseline.syslogCount++
			plan.baseline.hasSyslog = true
			plan.hasSyslog = true
			plan.syslogIndices = append(plan.syslogIndices, i)
		case "management_web":
			if plan.hasManagementWeb || request.Action != "update" || !d.supportsManagementWebWrite(ctx) {
				return plan, i, fmt.Errorf("step %d: %w", op.Step, switches.ErrUnsupported)
			}
			if request.ManagementWeb == nil {
				return plan, i, fmt.Errorf("step %d: %w", op.Step, switches.ErrInvalidRequest)
			}
			if err := validateManagementWebIntent(*request.ManagementWeb); err != nil {
				return plan, i, fmt.Errorf("step %d: %w", op.Step, err)
			}
			plan.hasManagementWeb = true
			plan.managementWebIndex = i
			plan.baseline.hasManagementWeb = true
			plan.baseline.managementWeb = managementWebChangeSetIntent{
				index:              i,
				step:               op.Step,
				idleTimeoutMinutes: *request.ManagementWeb.IdleTimeoutMinutes,
			}
		default:
			return plan, i, fmt.Errorf("step %d: %w", op.Step, switches.ErrUnsupported)
		}
	}
	replacing := plan.baseline.syslogCount == 2
	if replacing {
		remove, add := plan.baseline.syslogDraft[0], plan.baseline.syslogDraft[1]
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
		if plan.hasSyslog {
			plan.syslogBefore, err = d.readCleanSyslog(ctx)
			if err != nil {
				return plan, -1, err
			}
			plan.baseline.syslogBoot, plan.baseline.syslogDigest = plan.syslogBefore.boot, plan.syslogBefore.digest
		}
		if plan.hasManagementWeb {
			plan.luciBefore, err = d.readCleanLuCIState(ctx)
			if err != nil {
				return plan, -1, err
			}
			plan.baseline.luciBoot, plan.baseline.luciDigest = plan.luciBefore.boot, plan.luciBefore.digest
		}
	}
	if expected != nil {
		baseline, ok := expected.Baseline.(changeSetBaseline)
		if !ok || baseline != plan.baseline {
			return plan, -1, fmt.Errorf("%w: OpenWrt change-set preview is stale", switches.ErrConflict)
		}
	}

	if plan.hasSyslog {
		projected := plan.syslogBefore
		for _, idx := range plan.syslogIndices {
			op := ops[idx]
			change, err := projected.plan(op.Mutation.Action, *op.Mutation.Syslog)
			if err != nil {
				return plan, idx, fmt.Errorf("step %d: %w", op.Step, err)
			}
			if replacing && !change.Changed {
				return plan, idx, fmt.Errorf("step %d: %w: the old OpenWrt syslog destination is no longer configured", op.Step, switches.ErrConflict)
			}
			projected.config = change.After.(switches.SyslogConfig)
			step := changeset.Step{Step: op.Step, Status: "unchanged", Before: change.Before, After: change.After}
			if change.Changed {
				plan.syslogChanged = true
				step.Status = "planned"
				step.Warnings = []string{"OpenWrt automatically saves syslog changes and reloads the log service."}
				if replacing {
					step.Warnings = append(step.Warnings, "Both steps replace the destination in one write.")
				}
			}
			plan.steps[idx] = step
		}
		plan.syslogAfter = projected.config
		if replacing && *plan.syslogBefore.config.Enabled != *plan.syslogAfter.Enabled {
			return plan, plan.syslogIndices[1], fmt.Errorf("%w: grouped OpenWrt syslog changes require remote logging to already be enabled", switches.ErrUnsupported)
		}
	}
	if plan.hasManagementWeb {
		idx := plan.managementWebIndex
		op := ops[idx]
		change, err := plan.luciBefore.plan(*op.Mutation.ManagementWeb)
		if err != nil {
			return plan, idx, fmt.Errorf("step %d: %w", op.Step, err)
		}
		plan.managementWebAfter = change.After.(switches.ManagementWeb)
		step := changeset.Step{Step: op.Step, Status: "unchanged", Before: change.Before, After: change.After}
		if change.Changed {
			plan.managementWebChanged = true
			step.Status = "planned"
			step.Warnings = []string{"OpenWrt automatically saves LuCI session timeout changes."}
		}
		plan.steps[idx] = step
	}
	return plan, -1, nil
}
