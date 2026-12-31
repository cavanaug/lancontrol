package switchcli

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/switches"
)

type interfaceAdminDraft struct {
	service  changeset.Service[switches.Mutation]
	op       changeset.Operation[switches.Mutation]
	preview  changeset.Preview
	previous switches.Plan // Clean editor to restore if the edit is canceled.
	before   bool
}

func (c *console) configureInterfaceAdmin(ctx context.Context, words []string) error {
	port, selected := strings.CutPrefix(c.stagedTarget, "interface ")
	if c.configMode != "config-if" || !selected || c.logicalDescriptionSelected() {
		return fmt.Errorf("%w: select a physical interface to edit its administrative state", switches.ErrUnsupported)
	}
	if c.device.WriteCapabilityError != nil {
		return c.device.WriteCapabilityError
	}
	if c.device.ChangeSet == nil {
		return fmt.Errorf("%w: interface administrative state requires a native change-set writer", switches.ErrUnsupported)
	}
	request, err := parseInterfaceCommand(append([]string{"interface", port}, words...))
	if err != nil {
		return err
	}
	if draft, ok := c.plan.(*interfaceAdminDraft); ok {
		if *request.Interface.Enabled == draft.before {
			c.plan = draft.previous
		}
		return nil
	}
	if c.pending() {
		return errors.New("finish the pending change before editing interface administrative state")
	}
	draft := &interfaceAdminDraft{
		service:  c.device.ChangeSet,
		op:       changeset.Operation[switches.Mutation]{Step: 1, Mutation: request},
		previous: c.plan,
	}
	return c.retryExpiredRead(ctx, func() error {
		preview, before, err := draft.preflight(ctx)
		if err != nil {
			return err
		}
		if before != *request.Interface.Enabled {
			draft.preview, draft.before = preview, before
			c.plan = draft
			for _, warning := range preview.Steps[0].Warnings {
				fmt.Fprintf(c.out, "Warning: %s\n", warning)
			}
		}
		return nil
	})
}

func (d *interfaceAdminDraft) preflight(ctx context.Context) (changeset.Preview, bool, error) {
	preview, err := d.service.PreviewChangeSet(ctx, []changeset.Operation[switches.Mutation]{d.op})
	if err != nil {
		return changeset.Preview{}, false, fmt.Errorf("interface administrative state preflight: %w", err)
	}
	if preview.Baseline == nil || len(preview.Steps) != 1 || preview.Steps[0].Step != d.op.Step {
		return changeset.Preview{}, false, errors.New("driver did not preview interface administrative state")
	}
	step, intent := preview.Steps[0], d.op.Mutation.Interface
	before, after := interfaceAdminValue(step.Before, intent.Port), interfaceAdminValue(step.After, intent.Port)
	if before == nil || after == nil || *after != *intent.Enabled {
		return changeset.Preview{}, false, fmt.Errorf("%w: driver did not preview the requested administrative state", switches.ErrUnsupported)
	}
	if (*before == *after && step.Status != "unchanged") || (*before != *after && step.Status != "planned") {
		return changeset.Preview{}, false, errors.New("driver returned an inconsistent interface administrative state preview")
	}
	return preview, *before, nil
}

func (d *interfaceAdminDraft) Change() switches.Change {
	intent := d.op.Mutation.Interface
	port := "interface " + sessionDisplayValue(intent.Port)
	before := []string{port, " " + snoopingToggle("shutdown", !d.before)}
	after := []string{port, " " + snoopingToggle("shutdown", !*intent.Enabled)}
	return switches.Change{BeforeSettings: &before, AfterSettings: &after}
}

func (d *interfaceAdminDraft) Check(ctx context.Context) error {
	// Check fresh preflight without replacing the baseline from staging.
	_, before, err := d.preflight(ctx)
	if err == nil && before != d.before {
		return fmt.Errorf("%w: staged interface administrative state changed; abort and restage", switches.ErrConflict)
	}
	return err
}

func (d *interfaceAdminDraft) Apply(ctx context.Context) (bool, error) {
	result, err := d.service.CommitChangeSet(ctx, []changeset.Operation[switches.Mutation]{d.op}, &d.preview)
	if err != nil {
		return result.Attempted || errors.Is(err, switches.ErrApplyUncertain), err
	}
	if result.Attempted && len(result.Steps) == 1 {
		step, intent := result.Steps[0], d.op.Mutation.Interface
		after := interfaceAdminValue(step.After, intent.Port)
		if step.Step == d.op.Step && step.Status == "verified" && after != nil && *after == *intent.Enabled {
			return true, nil
		}
	}
	return true, fmt.Errorf("%w: driver did not verify the requested interface administrative state", switches.ErrApplyUncertain)
}

func interfaceAdminValue(value any, port string) *bool {
	if state, ok := value.(switches.Interface); ok && state.Port == port {
		return state.Enabled
	}
	return nil
}
