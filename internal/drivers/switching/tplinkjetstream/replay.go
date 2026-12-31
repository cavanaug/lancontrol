package tplinkjetstream

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/cavanaug/lancontrol/internal/switches"
)

// Replay requests model the demo browser's JSON store operations. The demo
// index bypasses login and its data files do not establish a real device
// session or firmware-side behavior. Requests go only to the local simulator.
type replayRequest struct {
	path string
	body []byte
}

type replayMutator struct {
	mu   sync.Mutex
	read func(context.Context) (Responses, error)
	send func(context.Context, replayRequest) error
}

type replayStep struct {
	request replayRequest
	want    snapshotState
}

func (r *replayMutator) Mutate(ctx context.Context, req switches.Mutation, apply bool) (switches.Result, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	before, err := r.snapshot(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	result, steps, err := before.planReplayMutation(req)
	if err != nil || !apply || len(steps) == 0 {
		return result, err
	}
	current, err := r.revalidateReplayState(ctx, before)
	if err != nil {
		return switches.Result{}, err
	}

	attempted := false
	for _, step := range steps {
		next, sent, err := r.applyReplayStep(ctx, step)
		attempted = attempted || sent
		if err != nil {
			if attempted {
				err = fmt.Errorf("%w: %v", switches.ErrApplyUncertain, err)
			}
			return switches.Result{}, err
		}
		current = next
	}
	if req.Interface != nil && req.Resource == "interface" {
		port := req.Interface.Port
		result.After = current.ports[port].iface(port)
	}
	return result, nil
}

func (s snapshotState) planReplayMutation(req switches.Mutation) (switches.Result, []replayStep, error) {
	switch req.Resource {
	case "vlan":
		return s.planVLAN(req.Action, req.VLAN)
	case "interface":
		return s.planInterface(req.Action, req.Interface)
	case "trunk_vlan":
		return s.planTrunkVLAN(req.Action, req.TrunkVLAN)
	default:
		return switches.Result{}, nil, switches.ErrUnsupported
	}
}

func (r *replayMutator) revalidateReplayState(ctx context.Context, expected snapshotState) (snapshotState, error) {
	current, err := r.snapshot(ctx)
	if err != nil {
		return snapshotState{}, err
	}
	if !sameSnapshotState(expected, current) {
		return snapshotState{}, fmt.Errorf("%w: TP-Link replay changed before apply", switches.ErrConflict)
	}
	return current, nil
}

func (r *replayMutator) applyReplayStep(ctx context.Context, step replayStep) (snapshotState, bool, error) {
	if err := ctx.Err(); err != nil {
		return snapshotState{}, false, err
	}
	if err := r.send(ctx, step.request); err != nil {
		return snapshotState{}, true, err
	}
	current, err := r.snapshot(ctx)
	if err == nil && !sameSnapshotState(step.want, current) {
		err = fmt.Errorf("TP-Link replay readback differed from expected configuration")
	}
	return current, true, err
}

func (r *replayMutator) snapshot(ctx context.Context) (snapshotState, error) {
	if err := ctx.Err(); err != nil {
		return snapshotState{}, err
	}
	data, err := r.read(ctx)
	if err != nil {
		return snapshotState{}, err
	}
	return decodeState(data)
}

func sameSnapshotState(a, b snapshotState) bool {
	return a.profile == b.profile && slices.Equal(a.ipv4, b.ipv4) &&
		maps.EqualFunc(a.vlans, b.vlans, sameVLAN) &&
		maps.EqualFunc(a.ports, b.ports, func(left, right portState) bool {
			left.linkUp, right.linkUp = false, false
			return left == right
		})
}

func sameVLAN(a, b switches.VLAN) bool {
	return a.ID == b.ID && a.Name == b.Name && slices.Equal(a.Tagged, b.Tagged) && slices.Equal(a.Untagged, b.Untagged)
}

func (s snapshotState) planVLAN(action string, intent *switches.VLANIntent) (switches.Result, []replayStep, error) {
	if intent == nil || !validVID(intent.ID) {
		return switches.Result{}, nil, switches.ErrInvalidRequest
	}
	before, exists := s.vlans[intent.ID]
	if err := intent.CheckBaseline(before); err != nil {
		return switches.Result{}, nil, err
	}
	next := before
	result := switches.Result{}
	if exists {
		result.Before = before
	}
	operation := "update"
	switch action {
	case "create":
		if exists {
			return switches.Result{}, nil, switches.ErrConflict
		}
		if intent.Name == nil {
			return switches.Result{}, nil, switches.ErrInvalidRequest
		}
		operation = "insert"
		next = switches.VLAN{ID: intent.ID, Tagged: []string{}, Untagged: []string{}}
	case "update":
		if !exists {
			return switches.Result{}, nil, switches.ErrNotFound
		}
	case "delete":
		if intent.Name != nil || intent.Tagged != nil || intent.Untagged != nil {
			return switches.Result{}, nil, switches.ErrInvalidRequest
		}
		if !exists {
			return result, nil, nil
		}
		operation = "remove"
		next = switches.VLAN{}
	default:
		return switches.Result{}, nil, switches.ErrInvalidRequest
	}
	if operation != "remove" {
		if intent.Name != nil {
			if !printable(*intent.Name, 16) {
				return switches.Result{}, nil, fmt.Errorf("%w: invalid TP-Link VLAN name", switches.ErrInvalidRequest)
			}
			next.Name = *intent.Name
		}
		var err error
		if next.Tagged, err = s.profile.intentMembers(next.Tagged, intent.Tagged); err != nil {
			return switches.Result{}, nil, err
		}
		if next.Untagged, err = s.profile.intentMembers(next.Untagged, intent.Untagged); err != nil {
			return switches.Result{}, nil, err
		}
		for _, port := range next.Untagged {
			if slices.Contains(next.Tagged, port) {
				return switches.Result{}, nil, fmt.Errorf("%w: TP-Link VLAN membership overlaps on port %s", switches.ErrInvalidRequest, port)
			}
		}
		result.After = next
	}
	if sameVLAN(before, next) {
		return result, nil, nil
	}
	if err := s.guardVLAN(intent.ID, before, next); err != nil {
		return switches.Result{}, nil, err
	}
	result.Changed = true
	desired := s
	desired.vlans = maps.Clone(s.vlans)
	payload := map[string]any{"operation": operation}
	if operation == "remove" {
		delete(desired.vlans, intent.ID)
		payload["key"] = []int{intent.ID}
	} else {
		desired.vlans[intent.ID] = next
		row := map[string]any{"vlanid": next.ID, "name": next.Name, "member1": strings.Join(next.Untagged, ","), "member2": strings.Join(next.Tagged, ",")}
		if exists {
			row["key"] = before.ID
		} else {
			// The browser assigns a temporary key-<GUID> to a new row.
			// Keep that format deterministic for replay. The fixture returns
			// the numeric VLAN key shown in the published snapshots.
			row["key"] = fmt.Sprintf("key-00000000-0000-0000-0000-%012x", next.ID)
		}
		payload["new"] = []map[string]any{row}
	}
	step, err := makeStep(replayVLANPath, payload, desired)
	if err != nil {
		return switches.Result{}, nil, err
	}
	return result, []replayStep{step}, nil
}

func (p profile) intentMembers(current []string, request *[]string) ([]string, error) {
	if request == nil {
		return current, nil
	}
	// Validate each input label before using the demo table's comma syntax.
	for _, port := range *request {
		if _, ok := p.portNumber(port); !ok {
			return nil, fmt.Errorf("%w: unknown TP-Link port %q", switches.ErrInvalidRequest, port)
		}
	}
	members, err := p.members(strings.Join(*request, ","))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", switches.ErrInvalidRequest, err)
	}
	return members, nil
}

func (s snapshotState) guardVLAN(id int, before, next switches.VLAN) error {
	if s.protectedVLAN(id) {
		return &switches.ConflictError{Reason: switches.ConflictProtectedVLAN, Message: fmt.Sprintf("VLAN %d is System VLAN 1 or has an IPv4 interface", id)}
	}
	for label, port := range s.ports {
		wasUntagged, willBeUntagged := slices.Contains(before.Untagged, label), slices.Contains(next.Untagged, label)
		wasTagged, willBeTagged := slices.Contains(before.Tagged, label), slices.Contains(next.Tagged, label)
		if port.pvid == id && (next.ID == 0 || wasUntagged && !willBeUntagged || wasTagged && !willBeTagged && !willBeUntagged) {
			return &switches.ConflictError{Reason: switches.ConflictVLANInUseAsPVID, Port: label, Message: fmt.Sprintf("VLAN %d is the PVID of port %s", id, label)}
		}
	}
	return nil
}

func (s snapshotState) protectedVLAN(id int) bool {
	return id == 1 || slices.ContainsFunc(s.ipv4, func(i VLANIPv4) bool { return i.VLAN == id })
}

func (s snapshotState) protectedPort(label string, port portState) bool {
	if s.protectedVLAN(port.pvid) {
		return true
	}
	for id, vlan := range s.vlans {
		if s.protectedVLAN(id) && (slices.Contains(vlan.Tagged, label) || slices.Contains(vlan.Untagged, label)) {
			return true
		}
	}
	return false
}

func (s snapshotState) planInterface(action string, intent *switches.InterfaceIntent) (switches.Result, []replayStep, error) {
	if action != "update" || intent == nil {
		return switches.Result{}, nil, switches.ErrInvalidRequest
	}
	before, ok := s.ports[intent.Port]
	if !ok {
		return switches.Result{}, nil, switches.ErrNotFound
	}
	if err := intent.CheckBaseline(before.portVLAN(intent.Port)); err != nil {
		return switches.Result{}, nil, err
	}
	vlanChanges, configChanges := map[string]any{"key": intent.Port}, map[string]any{"key": intent.Port}
	middle := before
	if intent.PVID != nil && before.pvid != *intent.PVID {
		id := *intent.PVID
		if !validVID(id) {
			return switches.Result{}, nil, switches.ErrInvalidRequest
		}
		vlan, exists := s.vlans[id]
		if !exists || s.protectedVLAN(id) || !slices.Contains(vlan.Untagged, intent.Port) {
			return switches.Result{}, nil, &switches.ConflictError{Reason: switches.ConflictPVIDMembership, VLAN: id, Message: "new PVID requires a qualified untagged VLAN membership"}
		}
		vlanChanges["pvid"], middle.pvid = id, id
	}
	if intent.Admission != nil {
		var value int
		switch switches.NormalizeAdmission(*intent.Admission) {
		case "all":
			value = 0
		case "tagged-only":
			value = 1
		default:
			return switches.Result{}, nil, switches.ErrUnsupported
		}
		if before.frameType != value {
			vlanChanges["frame_type"], middle.frameType = value, value
		}
	}
	next := middle
	if intent.Description != nil && before.description != *intent.Description {
		// The grid tool selects only columns with nonempty values. The
		// published handler does not establish how to clear a description.
		if *intent.Description == "" {
			return switches.Result{}, nil, switches.ErrUnsupported
		}
		if !printable(*intent.Description, 150) {
			return switches.Result{}, nil, fmt.Errorf("%w: invalid TP-Link port description", switches.ErrInvalidRequest)
		}
		configChanges["description"], next.description = *intent.Description, *intent.Description
	}
	if intent.Enabled != nil && before.enabled != *intent.Enabled {
		status := 0
		if *intent.Enabled {
			status = 1
		}
		configChanges["status"], next.enabled = status, *intent.Enabled
	}
	disruptive := len(vlanChanges) > 1 || before.enabled != next.enabled
	if disruptive && s.protectedPort(intent.Port, before) {
		return switches.Result{}, nil, &switches.ConflictError{Reason: switches.ConflictProtectedPort, Message: fmt.Sprintf("port %s carries a protected VLAN", intent.Port)}
	}
	result := switches.Result{Before: before.iface(intent.Port), After: next.iface(intent.Port), Changed: before != next}
	var steps []replayStep
	if len(vlanChanges) > 1 {
		step, err := s.interfaceStep(replayPortVLANPath, intent.Port, vlanChanges, middle)
		if err != nil {
			return switches.Result{}, nil, err
		}
		steps = append(steps, step)
	}
	if len(configChanges) > 1 {
		step, err := s.interfaceStep(replayPortConfigPath, intent.Port, configChanges, next)
		if err != nil {
			return switches.Result{}, nil, err
		}
		steps = append(steps, step)
	}
	return result, steps, nil
}

func printable(value string, limit int) bool {
	return len(value) > 0 && len(value) <= limit && strings.TrimSpace(value) == value &&
		!strings.ContainsFunc(value, func(r rune) bool { return r < ' ' || r > '~' })
}

func (s snapshotState) interfaceStep(path, port string, fields map[string]any, want portState) (replayStep, error) {
	s.ports = maps.Clone(s.ports)
	s.ports[port] = want
	return makeStep(path, map[string]any{"operation": "update", "new": []map[string]any{fields}}, s)
}

func makeStep(path string, payload map[string]any, want snapshotState) (replayStep, error) {
	body, err := json.Marshal(payload)
	return replayStep{request: replayRequest{path, body}, want: want}, err
}
