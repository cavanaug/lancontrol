package netgearhtml

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/switches"
)

const changeSetPersistenceWarning = "Stock NETGEAR firmware enables autosave; save behavior for this write and startup configuration are unverified"

type changeSetBaseline struct {
	device *device
	serial string
	draft  string
	state  changeSetState
}

type changeSetState struct {
	hasLayer2 bool
	writeState
	logical        []lagSlot
	lags           []switches.LAG
	lagMemberAdmin bool
	httpConfig     *httpConfigState
}

type changeSetStep struct {
	preview       changeset.Step
	after         writeState
	afterHTTP     *httpConfigState
	membership    *switches.VLANIntent
	xui           *xuiStep
	managementWeb *switches.ManagementWebIntent
	port          int
}

func (d *device) PreviewChangeSet(ctx context.Context, ops []changeset.Operation[switches.Mutation]) (changeset.Preview, error) {
	access := changeSetIncludesLogicalAccess(ops)
	serial, err := d.changeSetWriteIdentity(ctx, access)
	if err != nil {
		return changeset.Preview{}, err
	}
	before, err := d.readChangeSetState(ctx, serial, ops, access)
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
	return d.CommitGuardedChangeSet(ctx, ops, preview, nil)
}

func (d *device) CommitGuardedChangeSet(ctx context.Context, ops []changeset.Operation[switches.Mutation], preview *changeset.Preview, guard func(context.Context) error) (changeset.Result, error) {
	result := changeset.Result{Steps: make([]changeset.Step, len(ops))}
	for i, op := range ops {
		result.Steps[i] = changeset.Step{Step: op.Step, Status: "not_attempted"}
	}
	if len(ops) == 0 && preview == nil && guard == nil {
		return result, nil
	}
	access := changeSetIncludesLogicalAccess(ops)
	serial, err := d.changeSetWriteIdentity(ctx, access)
	if err != nil {
		return result, err
	}
	lock, err := lockWrite(serial)
	if err != nil {
		return result, err
	}
	defer lock.Close()
	if err := d.checkChangeSetIdentity(ctx, serial, access); err != nil {
		return result, err
	}
	before, err := d.readChangeSetState(ctx, serial, ops, access)
	if err != nil {
		return result, err
	}
	if preview != nil {
		draft, err := json.Marshal(ops)
		if err != nil {
			return result, err
		}
		baseline, ok := preview.Baseline.(changeSetBaseline)
		if !ok || baseline.device != d || baseline.serial != serial || baseline.draft != string(draft) || !baseline.state.sameBaseline(before) {
			return result, fmt.Errorf("%w: NETGEAR change-set preview is stale", switches.ErrConflict)
		}
	}
	plan, err := d.planChangeSet(ctx, before, ops)
	if err != nil {
		result.Steps[len(plan)].Status = "failed_before_write"
		return result, err
	}
	if guard != nil {
		if err := guard(ctx); err != nil {
			return result, err
		}
	}

	exactIdentity := access || before.lagMemberAdmin
	// Verify an unchanged batch against one fresh native read rather than
	// rereading the same state for every exported line.
	if !slices.ContainsFunc(plan, func(step changeSetStep) bool {
		return step.membership != nil || step.xui != nil || step.managementWeb != nil
	}) {
		if err := d.checkChangeSetIdentity(ctx, serial, exactIdentity); err != nil {
			return result, err
		}
		current, err := d.readChangeSetState(ctx, serial, ops, access)
		if err != nil {
			return result, err
		}
		if !before.sameBaseline(current) {
			return result, fmt.Errorf("%w: NETGEAR configuration changed after preflight", switches.ErrConflict)
		}
		for i, change := range plan {
			result.Steps[i] = change.preview
		}
		return result, nil
	}
	expected := before
	for i, change := range plan {
		step := &result.Steps[i]
		err := d.applyChangeSetStep(ctx, serial, exactIdentity, expected, change, step)
		result.Attempted = result.Attempted || step.Persistence != nil
		if err != nil {
			if result.Attempted && !errors.Is(err, switches.ErrApplyUncertain) {
				err = fmt.Errorf("%w: %v", switches.ErrApplyUncertain, err)
			}
			return result, fmt.Errorf("step %d: %w", step.Step, err)
		}
		expected.writeState = change.after
		if change.afterHTTP != nil {
			expected.httpConfig = change.afterHTTP
		}
	}
	return result, nil
}

func (d *device) changeSetWriteIdentity(ctx context.Context, access bool) (string, error) {
	if !access {
		return d.writeIdentity(ctx)
	}
	if !d.supportsLogicalAccessVLAN(ctx) {
		return "", switches.MissingCapability("logical access VLAN")
	}
	// Pin the apply lock and guard to the chassis and exact firmware/boot
	// tuple that qualified the logical write at authentication.
	if err := d.checkQualifiedConfigurationIdentity(ctx); err != nil {
		return "", err
	}
	return d.serial, nil
}

func (d *device) checkChangeSetIdentity(ctx context.Context, serial string, exact bool) error {
	if exact {
		return d.checkQualifiedWriteIdentity(ctx, serial)
	}
	current, err := d.writeIdentity(ctx)
	if err != nil {
		return err
	}
	if current != serial {
		return fmt.Errorf("%w: NETGEAR authenticated device changed", switches.ErrConflict)
	}
	return nil
}

func changeSetNeedsLayer2(ops []changeset.Operation[switches.Mutation]) bool {
	return len(ops) == 0 || slices.ContainsFunc(ops, func(op changeset.Operation[switches.Mutation]) bool {
		return op.Mutation.Resource != "management_web"
	})
}

func changeSetIncludesManagementWeb(ops []changeset.Operation[switches.Mutation]) bool {
	return slices.ContainsFunc(ops, func(op changeset.Operation[switches.Mutation]) bool {
		return op.Mutation.Resource == "management_web"
	})
}

func changeSetIncludesLogicalAccess(ops []changeset.Operation[switches.Mutation]) bool {
	return slices.ContainsFunc(ops, func(op changeset.Operation[switches.Mutation]) bool {
		return op.Mutation.Resource == "access_vlan"
	})
}

func (d *device) readChangeSetState(ctx context.Context, serial string, ops []changeset.Operation[switches.Mutation], access bool) (changeSetState, error) {
	var state changeSetState
	if changeSetNeedsLayer2(ops) {
		before, err := d.readWriteState(ctx)
		if err != nil {
			return changeSetState{}, err
		}
		state.hasLayer2 = true
		state.writeState = before
		state.lagMemberAdmin = d.supportsLAGMemberAdmin(ctx) && slices.ContainsFunc(ops, func(op changeset.Operation[switches.Mutation]) bool {
			intent := op.Mutation.Interface
			if op.Mutation.Resource != "interface" || intent == nil {
				return false
			}
			port := interfaceNumber(intent.Port) - 1
			return port >= 0 && port < physicalPorts && before.isLAGMemberAdmin(port, *intent) &&
				before.status[port].Enabled != nil && *before.status[port].Enabled != *intent.Enabled
		})
		if state.lagMemberAdmin && !access {
			if err := d.checkQualifiedWriteIdentity(ctx, serial); err != nil {
				return changeSetState{}, err
			}
		}
		if access || d.lagDraft && slices.ContainsFunc(ops, func(op changeset.Operation[switches.Mutation]) bool {
			intent := op.Mutation.Interface
			return op.Mutation.Resource == "interface" && intent != nil &&
				interfaceNumber(intent.Port) > physicalPorts && (intent.Description != nil || intent.Enabled != nil)
		}) {
			state.logical, err = d.loadLAGSlots(ctx)
			if err != nil {
				return changeSetState{}, err
			}
		}
		if access || state.lagMemberAdmin {
			state.lags, err = d.liveLAGGroups(ctx)
			if err != nil {
				return changeSetState{}, err
			}
		}
	}
	if changeSetIncludesManagementWeb(ops) {
		if d.serial == "" {
			return changeSetState{}, switches.ErrUnsupported
		}
		httpCfg, err := d.readHTTPConfig(ctx)
		if err != nil {
			return changeSetState{}, err
		}
		state.httpConfig = &httpCfg
	}
	return state, nil
}

func (s changeSetState) sameBaseline(other changeSetState) bool {
	if s.hasLayer2 != other.hasLayer2 {
		return false
	}
	if s.hasLayer2 && !s.sameConfig(other.writeState) {
		return false
	}
	return sameChangeSetLogical(s.logical, other.logical) && s.lagMemberAdmin == other.lagMemberAdmin &&
		sameLAGConfiguration(s.lags, other.lags) &&
		sameChangeSetHTTPConfig(s.httpConfig, other.httpConfig)
}

func sameChangeSetHTTPConfig(before, after *httpConfigState) bool {
	if before == nil || after == nil {
		return before == after
	}
	return before.sameConfig(*after)
}

func sameChangeSetLogical(before, after []lagSlot) bool {
	return slices.EqualFunc(before, after, func(a, b lagSlot) bool {
		return a.status.Port == b.status.Port && a.status.Admin == b.status.Admin &&
			reflect.DeepEqual(a.status.Description, b.status.Description)
	})
}

func (d *device) checkChangeSetLogical(ctx context.Context, expected []lagSlot) error {
	if len(expected) == 0 {
		return nil
	}
	current, err := d.loadLAGSlots(ctx)
	if err != nil {
		return err
	}
	if !sameChangeSetLogical(expected, current) {
		return fmt.Errorf("%w: NETGEAR logical interface settings changed after preflight", switches.ErrConflict)
	}
	return nil
}

type changeSetPortFields uint8

const (
	changeSetPVID changeSetPortFields = 1 << iota
	changeSetDescription
	changeSetAdmin
)

func (d *device) planChangeSet(ctx context.Context, live changeSetState, ops []changeset.Operation[switches.Mutation]) ([]changeSetStep, error) {
	seenVLANs, seenPorts := map[int]bool{}, map[int]changeSetPortFields{}
	seenManagementWeb := false
	plan := make([]changeSetStep, 0, len(ops))
	projected := live
	for _, op := range ops {
		change, err := projected.planChangeSetStep(op, seenVLANs, seenPorts, &seenManagementWeb)
		if err == nil {
			err = d.preflightChangeSetStep(ctx, live.writeState, change)
		}
		if err != nil {
			return plan, fmt.Errorf("step %d: %w", op.Step, err)
		}
		plan = append(plan, change)
		projected.writeState = change.after
		if change.afterHTTP != nil {
			projected.httpConfig = change.afterHTTP
		}
	}
	return plan, nil
}

func (s changeSetState) planChangeSetStep(op changeset.Operation[switches.Mutation], vlanSeen map[int]bool, portSeen map[int]changeSetPortFields, managementWebSeen *bool) (changeSetStep, error) {
	change := changeSetStep{preview: changeset.Step{Step: op.Step, Status: "unchanged"}, after: s.writeState, afterHTTP: s.httpConfig}
	m := op.Mutation
	if op.Force || m.Action != "update" {
		return change, fmt.Errorf("%w: NETGEAR change sets support only membership additions, physical PVID updates, and management web updates", switches.ErrUnsupported)
	}
	switch m.Resource {
	case "access_vlan":
		return s.planLogicalAccessVLAN(change, m.AccessVLAN, portSeen)
	case "vlan":
		intent := m.VLAN
		if intent == nil || intent.ID < 1 || intent.ID > 4094 || intent.Name != nil && *intent.Name == "" {
			return change, switches.ErrInvalidRequest
		}
		if vlanSeen[intent.ID] {
			return change, fmt.Errorf("%w: NETGEAR change sets support one update per existing VLAN", switches.ErrUnsupported)
		}
		vlanSeen[intent.ID] = true
		return s.planChangeSetMembership(change, *intent)
	case "interface":
		intent := m.Interface
		if intent == nil || interfaceNumber(intent.Port) == 0 {
			return change, switches.ErrInvalidRequest
		}
		port := interfaceNumber(intent.Port) - 1
		return s.planChangeSetInterface(change, port, *intent, portSeen)
	case "management_web":
		intent := m.ManagementWeb
		if intent == nil {
			return change, switches.ErrInvalidRequest
		}
		if managementWebSeen != nil {
			if *managementWebSeen {
				return change, fmt.Errorf("%w: NETGEAR change sets support one management web update", switches.ErrUnsupported)
			}
			*managementWebSeen = true
		}
		return s.planChangeSetManagementWeb(change, *intent)
	default:
		return change, switches.ErrUnsupported
	}
}

func (s changeSetState) planChangeSetManagementWeb(change changeSetStep, intent switches.ManagementWebIntent) (changeSetStep, error) {
	if err := validateManagementWebIntent(intent); err != nil {
		return change, err
	}
	if s.httpConfig == nil {
		return change, switches.ErrUnsupported
	}
	beforeModel := s.httpConfig.toModel()
	if intent.Expected != nil && beforeModel != *intent.Expected {
		return change, fmt.Errorf("%w: NETGEAR HTTP configuration changed", switches.ErrConflict)
	}
	afterModel := intent.Overlay(beforeModel)
	change.preview.Before, change.preview.After = beforeModel, afterModel
	afterHTTP := *s.httpConfig
	afterHTTP.softTimeout = afterModel.IdleTimeoutMinutes
	change.afterHTTP = &afterHTTP
	if beforeModel == afterModel {
		return change, nil
	}
	planned := intent
	change.managementWeb = &planned
	change.preview.Status = "planned"
	change.preview.Warnings = []string{changeSetPersistenceWarning}
	return change, nil
}

func (s writeState) planChangeSetMembership(change changeSetStep, intent switches.VLANIntent) (changeSetStep, error) {
	index := s.vlanIndex(intent.ID)
	var old switches.VLAN
	if index >= 0 {
		old = s.vlans[index]
	}
	if err := intent.CheckBaseline(old); err != nil {
		return change, err
	}
	if index < 0 {
		return change, switches.ErrNotFound
	}
	if intent.Name != nil && *intent.Name != old.Name {
		return change, fmt.Errorf("%w: NETGEAR change sets cannot change VLAN names", switches.ErrUnsupported)
	}
	desired, affected, err := s.planMembership(old, intent, false)
	if err != nil {
		return change, err
	}
	change.preview.Before, change.preview.After = cloneChangeSetVLAN(old), cloneChangeSetVLAN(desired)
	if len(affected) == 0 {
		return change, nil
	}
	if intent.ID > 4093 {
		return change, switches.ErrInvalidRequest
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
	// The name was an assertion. Keep the native write membership-only.
	intent.Name = nil
	change.membership = &intent
	change.preview.Status = "planned"
	change.preview.Warnings = []string{changeSetPersistenceWarning}
	return change, nil
}

func (s changeSetState) planChangeSetInterface(change changeSetStep, port int, intent switches.InterfaceIntent, seen map[int]changeSetPortFields) (changeSetStep, error) {
	if intent.Force || intent.Admission != nil || intent.Isolated != nil || len(intent.ExpectedLAGMembers) != 0 {
		return change, switches.ErrUnsupported
	}
	if intent.Description != nil && !validInterfaceDescription(*intent.Description) {
		return change, switches.ErrInvalidRequest
	}
	var fields changeSetPortFields
	if intent.PVID != nil {
		fields |= changeSetPVID
	}
	if intent.Description != nil {
		fields |= changeSetDescription
	}
	if intent.Enabled != nil {
		fields |= changeSetAdmin
	}
	if fields == 0 {
		return change, switches.ErrInvalidRequest
	}
	if seen[port]&fields != 0 {
		return change, fmt.Errorf("%w: NETGEAR change set repeats an interface setting", switches.ErrUnsupported)
	}
	seen[port] |= fields
	if err := intent.CheckBaseline(s.ports[port].PortVLAN); err != nil {
		return change, err
	}
	var status switches.PortStatus
	if port < physicalPorts {
		status = s.status[port].PortStatus
	} else {
		if intent.PVID != nil || len(s.logical) == 0 {
			return change, switches.ErrUnsupported
		}
		status = s.logical[port-physicalPorts].status
		switch status.Admin {
		case "Enabled":
			status.Enabled = new(true)
		case "Disabled":
			status.Enabled = new(false)
		}
	}
	if want := intent.ExpectedDescription; want != nil && (status.Description == nil || *want != *status.Description) {
		return change, fmt.Errorf("%w: staged description of %s changed; abort and restage", switches.ErrConflict, intent.Port)
	}
	if want := intent.Description; want != nil && (status.Description == nil || *want != *status.Description) {
		return change, fmt.Errorf("%w: NETGEAR change sets require a matching interface description", switches.ErrUnsupported)
	}
	if want := intent.Enabled; want != nil && (status.Enabled == nil || *want != *status.Enabled) {
		if port < physicalPorts && s.isLAGMemberAdmin(port, intent) {
			return s.planLAGMemberAdminChange(change, port, intent)
		}
		return change, fmt.Errorf("%w: NETGEAR change sets require matching interface admin state", switches.ErrUnsupported)
	}
	change.preview.Before = changeSetInterface(s.ports[port].PortVLAN, status)
	change.preview.After = change.preview.Before
	if intent.PVID == nil {
		return change, nil
	}

	steps, err := s.planInterface(port, switches.InterfaceIntent{Port: intent.Port, PVID: intent.PVID})
	if err != nil {
		return change, err
	}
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

func (s changeSetState) planLAGMemberAdminChange(change changeSetStep, port int, intent switches.InterfaceIntent) (changeSetStep, error) {
	if !s.lagMemberAdmin {
		return change, switches.MissingCapability("LAG member administrative state")
	}
	steps, err := s.planInterface(port, intent)
	if err != nil {
		return change, err
	}
	step := &steps[0] // The admin-only intent differs from the current state.
	warning, err := s.qualifyLAGMemberAdmin(port, s.lags, step)
	if err != nil {
		return change, err
	}
	// A projected enable does not establish a working link, and a
	// projected shutdown must not count as an active management path.
	step.after.status[port].LinkUp = nil
	change.after, change.xui, change.port = step.after, step, port
	change.preview.Status = "planned"
	change.preview.Before = s.changeSetInterface(port)
	change.preview.After = change.after.changeSetInterface(port)
	change.preview.Warnings = []string{warning, changeSetPersistenceWarning}
	return change, nil
}

func cloneChangeSetVLAN(vlan switches.VLAN) switches.VLAN {
	vlan.Tagged, vlan.Untagged = slices.Clone(vlan.Tagged), slices.Clone(vlan.Untagged)
	return vlan
}

func (s writeState) changeSetInterface(port int) switches.Interface {
	return changeSetInterface(s.ports[port].PortVLAN, s.status[port].PortStatus)
}

func changeSetInterface(port switches.PortVLAN, status switches.PortStatus) switches.Interface {
	if status.Enabled != nil {
		status.Enabled = new(*status.Enabled)
	}
	if status.LinkUp != nil {
		status.LinkUp = new(*status.LinkUp)
	}
	if status.Description != nil {
		status.Description = new(*status.Description)
	}
	return switches.InterfaceFromPort(port, status)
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
		switch {
		case step.logicalAccess:
			step.form = logicalAccessVLANForm(live.ports[port], change.after.ports[port])
		case step.memberAdminLAG != "":
			step.form = portSettingsForm(live.status[port], change.after.status[port])
		default:
			step.form = portVLANForm(live.ports[port], change.after.ports[port], "")
		}
		_, err := d.runXUIStep(ctx, live, step, []int{port}, false)
		return err
	default:
		return nil
	}
}

func (d *device) applyChangeSetStep(ctx context.Context, serial string, exactIdentity bool, expected changeSetState, change changeSetStep, step *changeset.Step) error {
	step.Status = "failed_before_write"
	step.Before, step.Warnings = change.preview.Before, change.preview.Warnings
	if err := d.checkChangeSetIdentity(ctx, serial, exactIdentity); err != nil {
		return err
	}
	if err := d.checkChangeSetLogical(ctx, expected.logical); err != nil {
		return err
	}

	var err error
	var after any
	switch {
	case change.membership != nil:
		var result switches.Result
		result, err = d.mutateMembership(ctx, *change.membership, true, &lagMembershipBaseline{state: expected.writeState})
		if err == nil && !result.Changed {
			return fmt.Errorf("%w: NETGEAR VLAN membership changed before apply", switches.ErrConflict)
		}
		after = result.After
	case change.xui != nil:
		var actual writeState
		actual, err = d.runXUIStep(ctx, expected.writeState, *change.xui, []int{change.port}, true)
		if err == nil {
			if change.xui.logicalAccess {
				after = actual.accessVLAN(change.port)
			} else {
				after = actual.changeSetInterface(change.port)
			}
		}
	case change.managementWeb != nil:
		var result switches.Result
		result, err = d.applyManagementWebLocked(ctx, expected.httpConfig, *change.managementWeb)
		if err == nil {
			after = result.After
		}
	default:
		if expected.hasLayer2 {
			current, err := d.readWriteState(ctx)
			if err != nil {
				return err
			}
			if !expected.sameConfig(current) {
				return fmt.Errorf("%w: NETGEAR configuration changed after preflight", switches.ErrConflict)
			}
		}
		if expected.httpConfig != nil {
			currentHTTP, err := d.readHTTPConfig(ctx)
			if err != nil {
				return err
			}
			if !expected.httpConfig.sameConfig(currentHTTP) {
				return fmt.Errorf("%w: NETGEAR HTTP configuration changed after preflight", switches.ErrConflict)
			}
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
	if err := d.checkChangeSetIdentity(ctx, serial, exactIdentity); err != nil {
		return err
	}
	if err := d.checkChangeSetLogical(ctx, expected.logical); err != nil {
		return err
	}
	step.Status, step.After = "verified", after
	return nil
}
