package netgearhtml

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/cavanaug/switchctl/internal/changeset"
	"github.com/cavanaug/switchctl/internal/switches"
)

const changeSetPersistenceWarning = "Stock NETGEAR firmware enables autosave; save behavior for this write and startup configuration are unverified"

type changeSetBaseline struct {
	device *device
	serial string
	draft  string
	state  writeState
}

type changeSetStep struct {
	preview    changeset.Step
	after      writeState
	membership *switches.VLANIntent
	xui        *xuiStep
	port       int
}

func (d *device) PreviewChangeSet(ctx context.Context, ops []changeset.Operation[switches.Mutation]) (changeset.Preview, error) {
	serial, err := d.writeIdentity(ctx)
	if err != nil {
		return changeset.Preview{}, err
	}
	before, err := d.readWriteState(ctx)
	if err != nil {
		return changeset.Preview{}, err
	}
	plan, err := d.planChangeSet(ctx, before, ops)
	if err != nil {
		return changeset.Preview{}, err
	}
	draft, err := json.Marshal(ops)
	if err != nil {
		return changeset.Preview{}, err
	}
	preview := changeset.Preview{
		Steps:    make([]changeset.Step, len(plan)),
		Baseline: changeSetBaseline{device: d, serial: serial, draft: string(draft), state: before},
	}
	for i, change := range plan {
		preview.Steps[i] = change.preview
	}
	return preview, nil
}

func (d *device) CommitChangeSet(ctx context.Context, ops []changeset.Operation[switches.Mutation], preview *changeset.Preview) (changeset.Result, error) {
	result := changeset.Result{Steps: make([]changeset.Step, len(ops))}
	for i, op := range ops {
		result.Steps[i] = changeset.Step{Step: op.Step, Status: "not_attempted"}
	}
	if len(ops) == 0 && preview == nil {
		return result, nil
	}
	serial, err := d.writeIdentity(ctx)
	if err != nil {
		return result, err
	}
	lock, err := lockWrite(serial)
	if err != nil {
		return result, err
	}
	defer lock.Close()
	before, err := d.readChangeSetState(ctx, serial)
	if err != nil {
		return result, err
	}
	if preview != nil {
		draft, err := json.Marshal(ops)
		if err != nil {
			return result, err
		}
		baseline, ok := preview.Baseline.(changeSetBaseline)
		if !ok || baseline.device != d || baseline.serial != serial || baseline.draft != string(draft) || !baseline.state.sameConfig(before) {
			return result, fmt.Errorf("%w: NETGEAR change-set preview is stale", switches.ErrConflict)
		}
	}
	plan, err := d.planChangeSet(ctx, before, ops)
	if err != nil {
		result.Steps[len(plan)].Status = "failed_before_write"
		return result, err
	}

	expected := before
	for i, change := range plan {
		step := &result.Steps[i]
		err := d.applyChangeSetStep(ctx, serial, expected, change, step)
		result.Attempted = result.Attempted || step.Persistence != nil
		if err != nil {
			if result.Attempted && !errors.Is(err, switches.ErrApplyUncertain) {
				err = fmt.Errorf("%w: %v", switches.ErrApplyUncertain, err)
			}
			return result, fmt.Errorf("step %d: %w", step.Step, err)
		}
		expected = change.after
	}
	return result, nil
}

func (d *device) checkChangeSetIdentity(ctx context.Context, serial string) error {
	current, err := d.writeIdentity(ctx)
	if err != nil {
		return err
	}
	if current != serial {
		return fmt.Errorf("%w: NETGEAR authenticated device changed", switches.ErrConflict)
	}
	return nil
}

func (d *device) readChangeSetState(ctx context.Context, serial string) (writeState, error) {
	if err := d.checkChangeSetIdentity(ctx, serial); err != nil {
		return writeState{}, err
	}
	return d.readWriteState(ctx)
}

func (d *device) planChangeSet(ctx context.Context, live writeState, ops []changeset.Operation[switches.Mutation]) ([]changeSetStep, error) {
	seenVLANs, seenPorts := map[int]bool{}, map[string]bool{}
	plan := make([]changeSetStep, 0, len(ops))
	projected := live
	for _, op := range ops {
		change, err := projected.planChangeSetStep(op, seenVLANs, seenPorts)
		if err == nil {
			err = d.preflightChangeSetStep(ctx, live, change)
		}
		if err != nil {
			return plan, fmt.Errorf("step %d: %w", op.Step, err)
		}
		plan = append(plan, change)
		projected = change.after
	}
	return plan, nil
}

func (s writeState) planChangeSetStep(op changeset.Operation[switches.Mutation], vlanSeen map[int]bool, portSeen map[string]bool) (changeSetStep, error) {
	change := changeSetStep{preview: changeset.Step{Step: op.Step, Status: "unchanged"}, after: s}
	m := op.Mutation
	if op.Force || m.Action != "update" {
		return change, fmt.Errorf("%w: NETGEAR change sets support only membership additions and physical PVID updates", switches.ErrUnsupported)
	}
	switch m.Resource {
	case "vlan":
		intent := m.VLAN
		if intent == nil || intent.ID < 1 || intent.ID > 4093 {
			return change, switches.ErrInvalidRequest
		}
		if intent.Name != nil || vlanSeen[intent.ID] {
			return change, fmt.Errorf("%w: NETGEAR change sets support one membership-only update per existing VLAN", switches.ErrUnsupported)
		}
		if intent.Tagged == nil && intent.Untagged == nil {
			return change, switches.ErrInvalidRequest
		}
		vlanSeen[intent.ID] = true
		return s.planChangeSetMembership(change, *intent)
	case "interface":
		intent := m.Interface
		if intent == nil || interfaceNumber(intent.Port) == 0 {
			return change, switches.ErrInvalidRequest
		}
		port := interfaceNumber(intent.Port) - 1
		if port >= physicalPorts || portSeen[intent.Port] || intent.PVID == nil || intent.Force ||
			intent.Description != nil || intent.Enabled != nil || intent.Admission != nil || intent.Isolated != nil {
			return change, fmt.Errorf("%w: NETGEAR change sets support one PVID-only update per physical port", switches.ErrUnsupported)
		}
		portSeen[intent.Port] = true
		return s.planChangeSetPVID(change, port, *intent)
	default:
		return change, switches.ErrUnsupported
	}
}

func (s writeState) planChangeSetMembership(change changeSetStep, intent switches.VLANIntent) (changeSetStep, error) {
	index := s.vlanIndex(intent.ID)
	if index < 0 {
		return change, switches.ErrNotFound
	}
	old := s.vlans[index]
	if err := intent.CheckBaseline(old); err != nil {
		return change, err
	}
	desired, affected, err := s.planMembership(old, intent, false)
	if err != nil {
		return change, err
	}
	change.preview.Before, change.preview.After = cloneChangeSetVLAN(old), cloneChangeSetVLAN(desired)
	if len(affected) == 0 {
		return change, nil
	}

	after := s
	after.vlans, after.ports = slices.Clone(s.vlans), slices.Clone(s.ports)
	after.vlans[index] = desired
	for _, i := range affected {
		port := &after.ports[i]
		if membershipSlot(old, port.Port) != "0" {
			return change, fmt.Errorf("%w: NETGEAR change sets cannot remove or reclassify VLAN membership", switches.ErrUnsupported)
		}
		if membershipSlot(desired, port.Port) == "1" {
			port.tagged = append(slices.Clone(port.tagged), intent.ID)
		} else {
			port.untagged = append(slices.Clone(port.untagged), intent.ID)
		}
	}
	change.after = after
	change.membership = &intent
	change.preview.Status = "planned"
	change.preview.Warnings = []string{changeSetPersistenceWarning}
	return change, nil
}

func (s writeState) planChangeSetPVID(change changeSetStep, port int, intent switches.InterfaceIntent) (changeSetStep, error) {
	if err := intent.CheckBaseline(s.ports[port].PortVLAN); err != nil {
		return change, err
	}
	steps, err := s.planInterface(port, intent)
	if err != nil {
		return change, err
	}
	change.preview.Before = s.changeSetInterface(port)
	change.preview.After = change.preview.Before
	if len(steps) == 0 {
		return change, nil
	}
	if err := s.checkPort(port); err != nil {
		return change, err
	}
	if *intent.PVID == s.management || s.ports[port].PVID == s.management ||
		membershipSlot(s.vlans[s.vlanIndex(s.management)], intent.Port) != "0" {
		return change, fmt.Errorf("%w: NETGEAR change set would change a management VLAN port's PVID", switches.ErrConflict)
	}
	change.after, change.xui, change.port = steps[0].after, &steps[0], port
	change.preview.After = change.after.changeSetInterface(port)
	change.preview.Status = "planned"
	change.preview.Warnings = []string{changeSetPersistenceWarning}
	return change, nil
}

func cloneChangeSetVLAN(vlan switches.VLAN) switches.VLAN {
	vlan.Tagged, vlan.Untagged = slices.Clone(vlan.Tagged), slices.Clone(vlan.Untagged)
	return vlan
}

func (s writeState) changeSetInterface(port int) switches.Interface {
	status := s.status[port].PortStatus
	enabled, linkUp, description := *status.Enabled, *status.LinkUp, *status.Description
	status.Enabled, status.LinkUp, status.Description = &enabled, &linkUp, &description
	return switches.InterfaceFromPort(s.ports[port].PortVLAN, status)
}

func (d *device) preflightChangeSetStep(ctx context.Context, live writeState, change changeSetStep) error {
	switch {
	case change.membership != nil:
		// Each VLAN is edited once. The membership form exists and can be
		// validated now, even when other resources are projected to change.
		result, err := d.mutateMembership(ctx, *change.membership, false, &lagMembershipBaseline{state: live})
		if err == nil && !result.Changed {
			err = fmt.Errorf("%w: NETGEAR VLAN membership changed before preflight", switches.ErrConflict)
		}
		return err
	case change.xui != nil:
		// Check the form shape and fields against live inventory. The apply
		// builder will use the projected row to require its new membership.
		port := change.port
		step := *change.xui
		step.form = portVLANForm(live.ports[port], change.after.ports[port], "")
		_, err := d.runXUIStep(ctx, live, step, []int{port}, false)
		return err
	default:
		return nil
	}
}

func (d *device) applyChangeSetStep(ctx context.Context, serial string, expected writeState, change changeSetStep, step *changeset.Step) error {
	step.Status = "failed_before_write"
	step.Before, step.Warnings = change.preview.Before, change.preview.Warnings
	if err := d.checkChangeSetIdentity(ctx, serial); err != nil {
		return err
	}

	var err error
	var after any
	switch {
	case change.membership != nil:
		var result switches.Result
		result, err = d.mutateMembership(ctx, *change.membership, true, &lagMembershipBaseline{state: expected})
		if err == nil && !result.Changed {
			return fmt.Errorf("%w: NETGEAR VLAN membership changed before apply", switches.ErrConflict)
		}
		after = result.After
	case change.xui != nil:
		var actual writeState
		actual, err = d.runXUIStep(ctx, expected, *change.xui, []int{change.port}, true)
		if err == nil {
			after = actual.changeSetInterface(change.port)
		}
	default:
		current, err := d.readWriteState(ctx)
		if err != nil {
			return err
		}
		if !expected.sameConfig(current) {
			return fmt.Errorf("%w: NETGEAR configuration changed after preflight", switches.ErrConflict)
		}
		step.Status, step.After = "unchanged", change.preview.After
		return nil
	}

	if err == nil || errors.Is(err, switches.ErrApplyUncertain) {
		step.Persistence = &changeset.Persistence{SaveMode: "unknown"}
		step.Status = "uncertain"
	}
	if err != nil {
		return err
	}
	if err := d.checkChangeSetIdentity(ctx, serial); err != nil {
		return err
	}
	step.Status, step.After = "verified", after
	return nil
}
