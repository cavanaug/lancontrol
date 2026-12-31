package grandstream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/switches"
)

var (
	_ changeset.Service[switches.Mutation]        = (*device)(nil)
	_ changeset.GuardedService[switches.Mutation] = (*device)(nil)
)

type changeSetBaseline struct {
	device *device
	draft  string
	state  writeState
}

type changeSetStepKind uint8

const (
	stepCreateVLAN changeSetStepKind = iota + 1
	stepEditVLAN
	stepDeleteVLAN
	stepSetPort
	stepSetPVID
)

type changeSetStep struct {
	kind     changeSetStepKind
	vlan     switches.VLAN
	tagHex   string
	untagHex string
	vlanID   int
	pid      int
	descr    *string
	enable   *int
	pvid     int
}

func (s changeSetStep) describe() string {
	switch s.kind {
	case stepCreateVLAN:
		return fmt.Sprintf("VLAN %d creation", s.vlan.ID)
	case stepEditVLAN:
		return fmt.Sprintf("VLAN %d update", s.vlan.ID)
	case stepDeleteVLAN:
		return fmt.Sprintf("VLAN %d deletion", s.vlanID)
	case stepSetPort:
		return fmt.Sprintf("port %d configuration", s.pid)
	case stepSetPVID:
		return fmt.Sprintf("port %d PVID", s.pid)
	default:
		return "configuration"
	}
}

func (d *device) PreviewChangeSet(ctx context.Context, ops []changeset.Operation[switches.Mutation]) (changeset.Preview, error) {
	if d.mac == "" {
		return changeset.Preview{}, switches.ErrUnsupported
	}
	if err := d.checkWriteIdentity(ctx); err != nil {
		return changeset.Preview{}, err
	}
	before, err := d.readWriteState(ctx)
	if err != nil {
		return changeset.Preview{}, err
	}
	draft, err := json.Marshal(ops)
	if err != nil {
		return changeset.Preview{}, err
	}
	return d.changeSet().Preview(ctx, before, ops, changeSetBaseline{
		device: d,
		draft:  string(draft),
		state:  before,
	})
}

func (d *device) CommitChangeSet(ctx context.Context, ops []changeset.Operation[switches.Mutation], preview *changeset.Preview) (changeset.Result, error) {
	return d.CommitGuardedChangeSet(ctx, ops, preview, nil)
}

func (d *device) CommitGuardedChangeSet(ctx context.Context, ops []changeset.Operation[switches.Mutation], preview *changeset.Preview, guard func(context.Context) error) (changeset.Result, error) {
	result := notAttemptedChangeSetResult(ops)
	if d.mac == "" {
		return result, switches.ErrUnsupported
	}
	if len(ops) == 0 && preview == nil && guard == nil {
		return result, nil
	}
	lock, err := lockDevice("apply", d.mac)
	if err != nil {
		return result, err
	}
	defer lock.Close()
	if err := d.checkWriteIdentity(ctx); err != nil {
		return result, err
	}
	before, err := d.readWriteState(ctx)
	if err != nil {
		return result, err
	}
	if preview != nil {
		draft, err := json.Marshal(ops)
		if err != nil {
			return result, err
		}
		baseline, ok := preview.Baseline.(changeSetBaseline)
		if !ok || baseline.device != d || baseline.draft != string(draft) || !d.equalWriteState(baseline.state, before) {
			return result, fmt.Errorf("%w: Grandstream change-set preview is stale", switches.ErrConflict)
		}
	}
	if guard != nil {
		if err := guard(ctx); err != nil {
			return result, err
		}
	}
	return d.changeSet().Commit(ctx, before, ops)
}

func notAttemptedChangeSetResult(ops []changeset.Operation[switches.Mutation]) changeset.Result {
	result := changeset.Result{Steps: make([]changeset.Step, len(ops))}
	for i, op := range ops {
		result.Steps[i] = changeset.Step{Step: op.Step, Status: "not_attempted"}
	}
	return result
}

func (d *device) changeSet() changeset.Projected[switches.Mutation, writeState, changeSetStep] {
	return changeset.Projected[switches.Mutation, writeState, changeSetStep]{
		Plan: d.planChangeSetStep,
		Run:  d.runChangeSetSteps,
		Verify: func(ctx context.Context, wanted writeState, _ []changeSetStep) error {
			if err := d.checkWriteIdentity(ctx); err != nil {
				return err
			}
			actual, err := d.readWriteState(ctx)
			if err != nil {
				return err
			}
			if !d.equalWriteState(wanted, actual) {
				return errors.New("Grandstream running configuration differs from the final draft")
			}
			return nil
		},
		Uncertain: switches.ErrApplyUncertain,
	}
}

func (d *device) planChangeSetStep(before writeState, op changeset.Operation[switches.Mutation]) ([]changeSetStep, func(writeState) any, error) {
	req := op.Mutation
	if op.Force || (req.Interface != nil && req.Interface.Force) {
		return nil, nil, switches.ErrUnsupported
	}
	switch req.Resource {
	case "vlan":
		return d.planChangeSetVLAN(before, req.Action, req.VLAN)
	case "interface":
		return d.planChangeSetInterface(before, req.Action, req.Interface)
	default:
		return nil, nil, switches.ErrUnsupported
	}
}

func (d *device) planChangeSetVLAN(before writeState, action string, intent *switches.VLANIntent) ([]changeSetStep, func(writeState) any, error) {
	if intent == nil || !validVLAN(intent.ID) {
		return nil, nil, switches.ErrInvalidRequest
	}
	if !before.dot1Q {
		return nil, nil, fmt.Errorf("%w: enable 802.1Q on the Grandstream switch before changing VLANs", switches.ErrConflict)
	}
	existingRow, exists := before.vlans[intent.ID]
	var current switches.VLAN
	if exists {
		var err error
		current, err = d.rowToVLAN(existingRow)
		if err != nil {
			return nil, nil, err
		}
	}
	if err := intent.CheckBaseline(current); err != nil {
		return nil, nil, err
	}
	value := func(state writeState) any {
		row, ok := state.vlans[intent.ID]
		if !ok {
			return nil
		}
		vlan, err := d.rowToVLAN(row)
		if err != nil {
			return nil
		}
		return vlan
	}

	switch action {
	case "delete":
		if !exists {
			return nil, value, nil
		}
		if intent.ID == 1 || intent.ID == before.adminVID {
			return nil, nil, &switches.ConflictError{
				Reason:  switches.ConflictProtectedVLAN,
				Message: fmt.Sprintf("cannot delete protected VLAN %d", intent.ID),
				VLAN:    intent.ID,
			}
		}
		for _, p := range before.pvids {
			if p.PVID == intent.ID {
				return nil, nil, &switches.ConflictError{
					Reason:  switches.ConflictVLANInUseAsPVID,
					Message: fmt.Sprintf("VLAN %d is in use as PVID on port %d", intent.ID, p.ID),
					Port:    strconv.Itoa(p.ID),
					VLAN:    intent.ID,
				}
			}
		}
		return []changeSetStep{{kind: stepDeleteVLAN, vlanID: intent.ID}}, value, nil

	case "create", "update":
		if action == "create" {
			if exists || len(before.vlans) >= maxVLANs {
				return nil, nil, fmt.Errorf("%w: Grandstream VLAN %d already exists or table is full", switches.ErrConflict, intent.ID)
			}
			if intent.Name == nil {
				return nil, nil, switches.ErrInvalidRequest
			}
		} else if !exists {
			return nil, nil, switches.ErrNotFound
		}

		desired := current
		desired.ID = intent.ID
		if desired.Tagged == nil {
			desired.Tagged = []string{}
		}
		if desired.Untagged == nil {
			desired.Untagged = []string{}
		}
		if intent.Name != nil {
			name := strings.TrimSpace(*intent.Name)
			if len(name) > 32 || strings.IndexFunc(name, unicode.IsControl) >= 0 {
				return nil, nil, fmt.Errorf("%w: Grandstream VLAN description must be 0-32 printable characters", switches.ErrInvalidRequest)
			}
			desired.Name = name
		}
		if intent.Tagged != nil {
			desired.Tagged = slices.Clone(*intent.Tagged)
		}
		if intent.Untagged != nil {
			desired.Untagged = slices.Clone(*intent.Untagged)
		}
		tagHex, err := d.profile.encodePortMap(desired.Tagged)
		if err != nil {
			return nil, nil, err
		}
		untagHex, err := d.profile.encodePortMap(desired.Untagged)
		if err != nil {
			return nil, nil, err
		}
		desired.Tagged, _ = d.profile.decodePortMap(tagHex)
		desired.Untagged, _ = d.profile.decodePortMap(untagHex)
		for _, port := range desired.Tagged {
			if slices.Contains(desired.Untagged, port) {
				return nil, nil, fmt.Errorf("%w: port %s cannot be both tagged and untagged in VLAN %d", switches.ErrInvalidRequest, port, intent.ID)
			}
		}
		if len(desired.Tagged) == 0 && len(desired.Untagged) == 0 {
			return nil, nil, &switches.InvalidRequestError{
				Reason:  switches.InvalidVLANMemberRequired,
				Message: "Grandstream 802.1Q VLANs require at least one tagged or untagged member port.",
			}
		}
		if exists && desired.Name == current.Name && slices.Equal(desired.Tagged, current.Tagged) && slices.Equal(desired.Untagged, current.Untagged) {
			return nil, value, nil
		}
		if intent.ID == 1 && len(desired.Tagged) == d.profile.portCount {
			return nil, nil, fmt.Errorf("%w: Grandstream VLAN 1 cannot tag all ports", switches.ErrConflict)
		}
		for _, p := range before.pvids {
			port := strconv.Itoa(p.ID)
			if p.PVID == intent.ID && !slices.Contains(desired.Untagged, port) && slices.Contains(current.Untagged, port) {
				return nil, nil, &switches.ConflictError{
					Reason:  switches.ConflictPVIDMembership,
					Message: fmt.Sprintf("port %s uses VLAN %d as PVID and must remain untagged", port, intent.ID),
					Port:    port,
					VLAN:    intent.ID,
				}
			}
		}
		if intent.ID == before.adminVID {
			for _, p := range before.ports {
				port := strconv.Itoa(p.PID)
				if before.soleActiveLink(p.PID) &&
					(slices.Contains(current.Tagged, port) || slices.Contains(current.Untagged, port)) &&
					!slices.Contains(desired.Tagged, port) && !slices.Contains(desired.Untagged, port) {
					return nil, nil, &switches.ConflictError{
						Reason:  switches.ConflictProtectedPort,
						Message: fmt.Sprintf("refusing to remove sole active link port %s from management VLAN %d", port, before.adminVID),
						Port:    port,
						VLAN:    before.adminVID,
					}
				}
			}
		}
		for _, port := range changedPorts(current.Tagged, desired.Tagged, current.Untagged, desired.Untagged) {
			if before.portInLAG(port) {
				return nil, nil, &switches.ConflictError{
					Reason:  switches.ConflictProtectedPort,
					Message: fmt.Sprintf("port %s belongs to a LAG", port),
					Port:    port,
				}
			}
		}

		kind := stepEditVLAN
		if action == "create" {
			kind = stepCreateVLAN
		}
		return []changeSetStep{{
			kind:     kind,
			vlan:     desired,
			tagHex:   tagHex,
			untagHex: untagHex,
		}}, value, nil

	default:
		return nil, nil, switches.ErrInvalidRequest
	}
}

func (d *device) planChangeSetInterface(before writeState, action string, intent *switches.InterfaceIntent) ([]changeSetStep, func(writeState) any, error) {
	if action != "update" || intent == nil {
		return nil, nil, switches.ErrInvalidRequest
	}
	if intent.Force || intent.Admission != nil || intent.Isolated != nil || len(intent.ExpectedLAGMembers) != 0 {
		return nil, nil, switches.ErrUnsupported
	}
	if intent.PVID == nil && intent.Description == nil && intent.Enabled == nil {
		return nil, nil, switches.ErrInvalidRequest
	}
	pid, ok := d.profile.parsePortID(intent.Port)
	if !ok {
		return nil, nil, switches.ErrNotFound
	}
	currentPortVLAN := switches.PortVLAN{Port: intent.Port, PVID: before.pvids[pid-1].PVID}
	if err := intent.CheckBaseline(currentPortVLAN); err != nil {
		return nil, nil, err
	}
	portRow := before.ports[pid-1]
	pvidRow := before.pvids[pid-1]
	if intent.ExpectedDescription != nil && portRow.Descr != *intent.ExpectedDescription {
		return nil, nil, fmt.Errorf("%w: staged port %s description changed", switches.ErrConflict, intent.Port)
	}

	var descrStep *string
	var enableStep *int
	var pvidChanged bool
	var wantPVID int

	if intent.Description != nil {
		descr := strings.TrimSpace(*intent.Description)
		if len(descr) > 32 || strings.IndexFunc(descr, unicode.IsControl) >= 0 {
			return nil, nil, fmt.Errorf("%w: Grandstream port description must be 0-32 printable characters", switches.ErrInvalidRequest)
		}
		if descr != portRow.Descr {
			descrStep = &descr
		}
	}
	if intent.Enabled != nil {
		curEn := portRow.Enable != nil && *portRow.Enable == 1
		if *intent.Enabled != curEn {
			en := 0
			if *intent.Enabled {
				en = 1
			}
			enableStep = &en
		}
	}
	if intent.PVID != nil {
		if !validVLAN(*intent.PVID) {
			return nil, nil, switches.ErrInvalidRequest
		}
		if *intent.PVID != pvidRow.PVID {
			wantPVID = *intent.PVID
			pvidChanged = true
		}
	}

	value := func(state writeState) any {
		return d.interfaceValue(state, pid)
	}
	if descrStep == nil && enableStep == nil && !pvidChanged {
		return nil, value, nil
	}
	if before.portInLAG(intent.Port) {
		return nil, nil, &switches.ConflictError{
			Reason:  switches.ConflictProtectedPort,
			Message: fmt.Sprintf("port %s belongs to a LAG", intent.Port),
			Port:    intent.Port,
		}
	}
	if enableStep != nil && *enableStep == 0 && before.soleActiveLink(pid) {
		return nil, nil, &switches.ConflictError{
			Reason:  switches.ConflictProtectedPort,
			Message: fmt.Sprintf("refusing to disable port %s because it is the sole active link", intent.Port),
			Port:    intent.Port,
		}
	}
	if pvidChanged {
		if !before.dot1Q {
			return nil, nil, fmt.Errorf("%w: enable 802.1Q on the Grandstream switch before changing PVID", switches.ErrConflict)
		}
		row, exists := before.vlans[wantPVID]
		if !exists {
			return nil, nil, &switches.ConflictError{
				Reason:  switches.ConflictPVIDMembership,
				Message: fmt.Sprintf("VLAN %d does not exist", wantPVID),
				Port:    intent.Port,
				VLAN:    wantPVID,
			}
		}
		untagged, err := d.profile.decodePortMap(row.UntagMap)
		if err != nil || !slices.Contains(untagged, intent.Port) {
			return nil, nil, &switches.ConflictError{
				Reason:  switches.ConflictPVIDMembership,
				Message: fmt.Sprintf("port %s must be an untagged member of VLAN %d before setting PVID", intent.Port, wantPVID),
				Port:    intent.Port,
				VLAN:    wantPVID,
			}
		}
	}

	steps := make([]changeSetStep, 0, 2)
	if descrStep != nil || enableStep != nil {
		steps = append(steps, changeSetStep{
			kind:   stepSetPort,
			pid:    pid,
			descr:  descrStep,
			enable: enableStep,
		})
	}
	if pvidChanged {
		steps = append(steps, changeSetStep{
			kind: stepSetPVID,
			pid:  pid,
			pvid: wantPVID,
		})
	}
	return steps, value, nil
}

func (d *device) runChangeSetSteps(ctx context.Context, current writeState, steps []changeSetStep, apply bool) (writeState, error) {
	if !apply {
		for _, step := range steps {
			current = d.projectChangeSetStep(current, step)
		}
		return current, nil
	}

	attempted := false
	for _, step := range steps {
		if !attempted {
			if err := d.checkWriteIdentity(ctx); err != nil {
				return writeState{}, err
			}
		}
		cmd, payload, err := d.buildChangeSetPayload(current, step)
		if err != nil {
			if attempted {
				return writeState{}, fmt.Errorf("%w: %v", switches.ErrApplyUncertain, err)
			}
			return writeState{}, err
		}
		expectedAfter := d.projectChangeSetStep(current, step)
		attempted = true
		sendErr := d.postJSON(ctx, cmd, payload, nil, true)
		actual, readErr := d.readWriteState(ctx)
		if sendErr != nil || readErr != nil || !d.equalWriteState(expectedAfter, actual) {
			return writeState{}, fmt.Errorf("%w: could not verify Grandstream %s change", switches.ErrApplyUncertain, step.describe())
		}
		current = actual
	}
	return current, nil
}

func (d *device) buildChangeSetPayload(current writeState, step changeSetStep) (string, any, error) {
	switch step.kind {
	case stepCreateVLAN:
		slotID := nextVLANSlotID(current.vlans)
		return "add_8021q_vlan", map[string]any{
			"id":       slotID,
			"vid":      step.vlan.ID,
			"descr":    step.vlan.Name,
			"tagMap":   step.tagHex,
			"untagMap": step.untagHex,
		}, nil

	case stepEditVLAN:
		existing, ok := current.vlans[step.vlan.ID]
		if !ok {
			return "", nil, fmt.Errorf("%w: Grandstream VLAN %d missing before write", switches.ErrConflict, step.vlan.ID)
		}
		return "edit_8021q_vlan", map[string]any{
			"id":       existing.ID,
			"vid":      step.vlan.ID,
			"descr":    step.vlan.Name,
			"tagMap":   step.tagHex,
			"untagMap": step.untagHex,
		}, nil

	case stepDeleteVLAN:
		existing, ok := current.vlans[step.vlanID]
		if !ok {
			return "", nil, fmt.Errorf("%w: Grandstream VLAN %d missing before delete", switches.ErrConflict, step.vlanID)
		}
		return "del_8021q_vlan", map[string]any{
			"list": []map[string]any{{
				"id":       existing.ID,
				"vid":      existing.VID,
				"tagMap":   existing.TagMap,
				"untagMap": existing.UntagMap,
			}},
		}, nil

	case stepSetPort:
		portHex, err := d.profile.encodePortMap([]string{strconv.Itoa(step.pid)})
		if err != nil {
			return "", nil, err
		}
		row := d.projectChangeSetStep(current, step).ports[step.pid-1]
		return "set_port", map[string]any{
			"portMap": portHex,
			"descr":   row.Descr,
			"enable":  *row.Enable,
			"ANEn":    *row.ANEn,
			"speed":   row.Speed,
			"duplex":  row.Duplex,
			"flowCtl": row.FlowCtl,
		}, nil

	case stepSetPVID:
		portHex, err := d.profile.encodePortMap([]string{strconv.Itoa(step.pid)})
		if err != nil {
			return "", nil, err
		}
		row := current.pvids[step.pid-1]
		return "edit_8021q_pvid", map[string]any{
			"portMap":      portHex,
			"pvid":         step.pvid,
			"ingressCheck": row.IngressCheck,
		}, nil

	default:
		return "", nil, switches.ErrUnsupported
	}
}

func (d *device) projectChangeSetStep(before writeState, step changeSetStep) writeState {
	after := cloneWriteState(before)
	switch step.kind {
	case stepCreateVLAN:
		after.vlans[step.vlan.ID] = nativeVLANRow{
			ID:       nextVLANSlotID(after.vlans),
			VID:      step.vlan.ID,
			Descr:    step.vlan.Name,
			TagMap:   step.tagHex,
			UntagMap: step.untagHex,
		}
	case stepEditVLAN:
		existing := after.vlans[step.vlan.ID]
		after.vlans[step.vlan.ID] = nativeVLANRow{
			ID:       existing.ID,
			VID:      step.vlan.ID,
			Descr:    step.vlan.Name,
			TagMap:   step.tagHex,
			UntagMap: step.untagHex,
		}
	case stepDeleteVLAN:
		delete(after.vlans, step.vlanID)
	case stepSetPort:
		row := &after.ports[step.pid-1]
		if step.descr != nil {
			row.Descr = *step.descr
		}
		if step.enable != nil {
			en := *step.enable
			row.Enable = &en
			if en == 0 {
				down := 0
				row.Link = &down
			}
		}
	case stepSetPVID:
		after.pvids[step.pid-1].PVID = step.pvid
	}
	return after
}

func nextVLANSlotID(vlans map[int]nativeVLANRow) int {
	used := make(map[int]bool, len(vlans))
	for _, r := range vlans {
		used[r.ID] = true
	}
	slotID := 2
	for used[slotID] {
		slotID++
	}
	return slotID
}

func cloneWriteState(s writeState) writeState {
	out := writeState{
		dot1Q:    s.dot1Q,
		adminVID: s.adminVID,
		vlans:    maps.Clone(s.vlans),
		pvids:    slices.Clone(s.pvids),
		ports:    slices.Clone(s.ports),
		lags:     make([]switches.LAG, len(s.lags)),
	}
	for i := range out.ports {
		if out.ports[i].Enable != nil {
			v := *out.ports[i].Enable
			out.ports[i].Enable = &v
		}
		if out.ports[i].Link != nil {
			v := *out.ports[i].Link
			out.ports[i].Link = &v
		}
		if out.ports[i].ANEn != nil {
			v := *out.ports[i].ANEn
			out.ports[i].ANEn = &v
		}
	}
	for i, lag := range s.lags {
		lag.Members = slices.Clone(lag.Members)
		lag.ActiveMembers = slices.Clone(lag.ActiveMembers)
		out.lags[i] = lag
	}
	return out
}

func (d *device) equalWriteState(a, b writeState) bool {
	if a.dot1Q != b.dot1Q || a.adminVID != b.adminVID ||
		len(a.vlans) != len(b.vlans) || !slices.Equal(a.pvids, b.pvids) ||
		len(a.ports) != len(b.ports) || len(a.lags) != len(b.lags) {
		return false
	}
	for vid, rowA := range a.vlans {
		rowB, ok := b.vlans[vid]
		if !ok || rowA.VID != rowB.VID || rowA.Descr != rowB.Descr {
			return false
		}
		tagA, err1 := d.profile.decodePortMap(rowA.TagMap)
		tagB, err2 := d.profile.decodePortMap(rowB.TagMap)
		untagA, err3 := d.profile.decodePortMap(rowA.UntagMap)
		untagB, err4 := d.profile.decodePortMap(rowB.UntagMap)
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil ||
			!slices.Equal(tagA, tagB) || !slices.Equal(untagA, untagB) {
			return false
		}
	}
	for i := range a.ports {
		pa, pb := a.ports[i], b.ports[i]
		// Link and negotiated speed/duplex/flow are operational, not configuration.
		if pa.PID != pb.PID || pa.Type != pb.Type || pa.TID != pb.TID || pa.Descr != pb.Descr ||
			!intPtrEqual(pa.Enable, pb.Enable) || !intPtrEqual(pa.ANEn, pb.ANEn) ||
			pa.Speed != pb.Speed || pa.Duplex != pb.Duplex || pa.FlowCtl != pb.FlowCtl {
			return false
		}
	}
	for i := range a.lags {
		la, lb := a.lags[i], b.lags[i]
		if la.ID != lb.ID || la.Name != lb.Name || la.Mode != lb.Mode ||
			!slices.Equal(la.Members, lb.Members) || !slices.Equal(la.ActiveMembers, lb.ActiveMembers) {
			return false
		}
	}
	return true
}

func intPtrEqual(a, b *int) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}
