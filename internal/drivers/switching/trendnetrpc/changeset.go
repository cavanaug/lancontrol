package trendnetrpc

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

// This grouped write path is fixture-qualified for this stock bootloader.
const vlanChangeSetBoot = "2.00.001"

type vlanChangeSetState struct {
	state    State
	mac      string
	bindings []int
}

type vlanChangeSetBaseline struct {
	origin     string
	live       vlanChangeSetState
	operations []changeset.Operation[VLANChange]
}

type vlanChangeSetStep struct {
	write   vlanWrite
	allowed []int
	result  changeset.Step
}

func (s *session) readVLANChangeSet(ctx context.Context) (vlanChangeSetState, error) {
	info, err := s.identify(ctx)
	if err != nil {
		return vlanChangeSetState{}, err
	}
	if !s.stock3284 || info.Boot != vlanChangeSetBoot {
		return vlanChangeSetState{}, ErrUnsupportedProfile
	}
	mac, err := s.systemBaseMAC(ctx)
	if err != nil {
		return vlanChangeSetState{}, err
	}
	if mac == "" || s.client.vlanChangeSetMAC != "" && s.client.vlanChangeSetMAC != mac {
		return vlanChangeSetState{}, fmt.Errorf("%w: TRENDnet chassis identity cannot be confirmed", ErrConflict)
	}
	state, err := s.read(ctx)
	if err != nil {
		return vlanChangeSetState{}, err
	}
	if err := checkPhysicalLayout(state); err != nil {
		return vlanChangeSetState{}, err
	}
	bindings, err := s.vlanBindings(ctx)
	if err != nil {
		return vlanChangeSetState{}, err
	}
	slices.Sort(bindings)
	return vlanChangeSetState{state: state, mac: mac, bindings: bindings}, nil
}

func (expected vlanChangeSetState) check(actual vlanChangeSetState) error {
	if expected.mac != actual.mac || !slices.Equal(expected.bindings, actual.bindings) {
		return fmt.Errorf("%w: TRENDnet chassis or management VLAN bindings changed", ErrConflict)
	}
	return checkTopologyConfig(expected.state, actual.state)
}

func (c *Client) PreviewVLANChangeSet(ctx context.Context, ops []changeset.Operation[VLANChange]) (changeset.Preview, error) {
	var preview changeset.Preview
	if c.verifiedOnly || webmgmt.VerifiedOnly(ctx) {
		return preview, ErrUnsupportedProfile
	}
	err := c.withWriteSession(ctx, false, func(s *session) error {
		live, err := s.readVLANChangeSet(ctx)
		if err != nil {
			return err
		}
		if err := s.checkWritePrerequisites(ctx); err != nil {
			return err
		}
		plan, err := s.profile.planVLANChangeSet(live, ops)
		if err != nil {
			return err
		}
		preview.Baseline = vlanChangeSetBaseline{
			origin: c.origin.String(), live: live, operations: cloneVLANOperations(ops),
		}
		preview.Steps = make([]changeset.Step, len(plan))
		for i, step := range plan {
			preview.Steps[i] = step.result
			preview.Steps[i].After = changeSetVLANValue(step.write.transition.After)
		}
		return nil
	})
	return preview, err
}

func (c *Client) CommitVLANChangeSet(ctx context.Context, ops []changeset.Operation[VLANChange], preview *changeset.Preview) (changeset.Result, error) {
	result := changeset.Result{Steps: make([]changeset.Step, len(ops))}
	for i, op := range ops {
		result.Steps[i] = changeset.Step{Step: op.Step, Status: "not_attempted"}
	}
	if c.verifiedOnly || webmgmt.VerifiedOnly(ctx) {
		return result, ErrUnsupportedProfile
	}
	err := c.withWriteSession(ctx, true, func(s *session) error {
		live, err := s.readVLANChangeSet(ctx)
		if err != nil {
			return err
		}
		if preview != nil {
			baseline, ok := preview.Baseline.(vlanChangeSetBaseline)
			if !ok || baseline.origin != c.origin.String() || !reflect.DeepEqual(baseline.operations, ops) {
				return fmt.Errorf("%w: TRENDnet VLAN change-set preview is stale", ErrConflict)
			}
			if err := baseline.live.check(live); err != nil {
				return fmt.Errorf("TRENDnet VLAN change-set preview is stale: %w", err)
			}
		}
		if err := s.checkWritePrerequisites(ctx); err != nil {
			return err
		}
		plan, err := s.profile.planVLANChangeSet(live, ops)
		if err != nil {
			result.Steps[len(plan)].Status = "failed_before_write"
			return err
		}
		for i, step := range plan {
			result.Steps[i].Warnings = step.result.Warnings
		}
		for i, step := range plan {
			verified, err := s.applyVLANChangeSetStep(ctx, live, step, &result.Steps[i])
			result.Attempted = result.Attempted || result.Steps[i].Persistence != nil
			if err != nil {
				err = fmt.Errorf("step %d: %w", step.result.Step, err)
				var attemptedWrite *AttemptedError
				if result.Attempted && !errors.As(err, &attemptedWrite) {
					return attempted(err)
				}
				return err
			}
			live = verified
		}
		return nil
	})
	return result, err
}

func (p *profile) planVLANChangeSet(live vlanChangeSetState, ops []changeset.Operation[VLANChange]) ([]vlanChangeSetStep, error) {
	plan := make([]vlanChangeSetStep, 0, len(ops))
	projected := live.state
	projected.VLANs = maps.Clone(projected.VLANs)
	seen := make(map[int]bool, len(ops))
	for _, op := range ops {
		step, err := p.planVLANChangeSetStep(projected, live.bindings, seen, op)
		if err != nil {
			return plan, fmt.Errorf("step %d: %w", op.Step, err)
		}
		seen[step.write.id] = true
		step.write.project(projected.VLANs)
		plan = append(plan, step)
	}
	return plan, nil
}

func (p *profile) planVLANChangeSetStep(before State, bindings []int, seen map[int]bool, op changeset.Operation[VLANChange]) (vlanChangeSetStep, error) {
	var step vlanChangeSetStep
	if seen[op.Mutation.Intent.ID] {
		return step, fmt.Errorf("%w: TRENDnet change sets require distinct VLAN IDs", ErrUnsupportedProfile)
	}
	if err := op.Mutation.validate(); err != nil {
		return step, err
	}
	write, err := p.planVLANWrite(before, op.Mutation)
	if err != nil {
		return step, err
	}
	step.write = write
	step.result = changeset.Step{
		Step: op.Step, Status: "unchanged", Before: changeSetVLANValue(write.transition.Before),
	}
	if !write.transition.Changed {
		return step, nil
	}
	if after := write.transition.After; after != nil && !subset(after.Untagged, before.VLANs[write.id].Untagged) {
		// Adding a new untagged port can implicitly move its PVID and
		// membership in other VLANs. A unique projection is not qualified.
		return step, fmt.Errorf("%w: untagged additions are not qualified for TRENDnet change sets", ErrUnsupportedProfile)
	}
	if len(bindings) == 0 || slices.ContainsFunc(bindings, func(id int) bool { return !validVID(id) }) {
		return step, fmt.Errorf("%w: TRENDnet management VLAN bindings cannot be confirmed", ErrConflict)
	}
	if slices.Contains(bindings, write.id) {
		return step, fmt.Errorf("%w: cannot change a VLAN bound to an IP interface", ErrConflict)
	}
	options := switches.PortProtectionOptions{Force: op.Force, Warn: func(ports []string, forced bool) {
		message := "Adding tagged membership to protected port(s) "
		if forced {
			message = "Forcing change on protected port(s) "
		}
		step.result.Warnings = append(step.result.Warnings, message+strings.Join(ports, ", "))
	}}
	step.allowed, err = p.guardPorts(before, write.affected, write.taggedAdditions, options)
	step.result.Status = "planned"
	return step, err
}

func (s *session) applyVLANChangeSetStep(ctx context.Context, before vlanChangeSetState, step vlanChangeSetStep, result *changeset.Step) (vlanChangeSetState, error) {
	write := step.write
	result.Status = "failed_before_write"
	result.Before = step.result.Before
	checkBefore := func() error {
		current, err := s.readVLANChangeSet(ctx)
		if err != nil {
			return err
		}
		if err := before.check(current); err != nil {
			return err
		}
		return s.profile.checkPorts(current.state, write.affected, step.allowed)
	}
	if write.transition.Changed {
		if err := s.checkWritePrerequisites(ctx); err != nil {
			return vlanChangeSetState{}, err
		}
	}
	if err := checkBefore(); err != nil {
		return vlanChangeSetState{}, err
	}
	if !write.transition.Changed {
		result.Status = "unchanged"
		result.After = changeSetVLANValue(write.transition.After)
		return before, nil
	}
	err := s.sendVLANWrite(ctx, write, checkBefore)
	var attemptedWrite *AttemptedError
	if err != nil && !errors.As(err, &attemptedWrite) {
		return vlanChangeSetState{}, err
	}
	result.Status = "uncertain"
	// The matching stock firmware saves via a separate sysConfig operation.
	// The current-boot backup guard is not verified next-boot readback.
	result.Persistence = &changeset.Persistence{SaveMode: "separate_save"}
	if err != nil {
		return vlanChangeSetState{}, err
	}
	expected := before
	expected.state.VLANs = maps.Clone(before.state.VLANs)
	write.project(expected.state.VLANs)
	after, err := s.readVLANChangeSet(ctx)
	if err != nil {
		return vlanChangeSetState{}, attempted(err)
	}
	if err := expected.check(after); err != nil {
		return vlanChangeSetState{}, attempted(fmt.Errorf("VLAN readback diverged from the requested change: %w", err))
	}
	result.Status = "verified"
	if vlan, exists := after.state.VLANs[write.id]; exists {
		result.After = changeSetVLANValue(&vlan)
	}
	return after, nil
}

func (w vlanWrite) project(vlans map[int]VLAN) {
	if !w.transition.Changed {
		return
	}
	if w.transition.After == nil {
		delete(vlans, w.id)
		return
	}
	vlans[w.id] = *w.transition.After
}

func changeSetVLANValue(v *VLAN) any {
	if v == nil {
		return nil
	}
	return new(cloneVLAN(*v))
}

func cloneVLAN(v VLAN) VLAN {
	v.Tagged, v.Untagged = slices.Clone(v.Tagged), slices.Clone(v.Untagged)
	return v
}

func cloneVLANOperations(ops []changeset.Operation[VLANChange]) []changeset.Operation[VLANChange] {
	cloned := slices.Clone(ops)
	for i := range cloned {
		intent := &cloned[i].Mutation.Intent
		if intent.Expected != nil {
			intent.Expected = new(cloneVLAN(*intent.Expected))
		}
		if intent.Tagged != nil {
			intent.Tagged = new(slices.Clone(*intent.Tagged))
		}
		if intent.Untagged != nil {
			intent.Untagged = new(slices.Clone(*intent.Untagged))
		}
	}
	return cloned
}
