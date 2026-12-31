package tplink

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"

	"github.com/gofrs/flock"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
)

type writeState struct {
	vlanEnabled bool
	vlanLimit   int
	vlans       map[int]vlanRow
	pvids       []switches.PortVLAN
	ports       portSettings
}

func (d *device) readWriteState(ctx context.Context) (writeState, error) {
	ctx = readsnapshot.Bypass(ctx)
	table, err := d.readVLANTable(ctx)
	if err != nil {
		return writeState{}, err
	}
	pvids, mode, err := d.readPVIDs(ctx)
	if err != nil {
		return writeState{}, err
	}
	if mode == nil || (*mode != 0 && *mode != 1) || (*mode == 1) != table.enabled ||
		table.limit < 1 || table.limit > 32 || len(table.rows) > table.limit {
		return writeState{}, errors.New("TP-Link VLAN and PVID configuration is incomplete or inconsistent")
	}
	ports, err := d.ports(ctx)
	if err != nil {
		return writeState{}, err
	}
	state := writeState{
		vlanEnabled: table.enabled, vlanLimit: table.limit, vlans: make(map[int]vlanRow, len(table.rows)),
		pvids: pvids, ports: ports,
	}
	for _, row := range table.rows {
		state.vlans[row.id] = row
	}
	if _, hasDefault := state.vlans[1]; state.vlanEnabled && !hasDefault {
		return writeState{}, errors.New("TP-Link 802.1Q configuration is missing the default VLAN")
	}
	return state, nil
}

func (s writeState) equalConfig(other writeState) bool {
	return s.vlanEnabled == other.vlanEnabled && s.vlanLimit == other.vlanLimit &&
		maps.Equal(s.vlans, other.vlans) && slices.Equal(s.pvids, other.pvids) &&
		slices.Equal(s.ports.State, other.ports.State) && slices.Equal(s.ports.Speed, other.ports.Speed) &&
		slices.Equal(s.ports.Flow, other.ports.Flow) && slices.Equal(s.ports.LAG, other.ports.LAG)
}

type writeStep struct {
	path, view string
	query      url.Values
	after      writeState
	affected   uint
}

func (d *device) Mutate(ctx context.Context, request switches.Mutation, apply bool) (switches.Result, error) {
	if d.mac == "" {
		return switches.Result{}, switches.ErrUnsupported
	}
	if apply {
		lock, err := lockDevice("apply", d.mac)
		if err != nil {
			return switches.Result{}, err
		}
		defer lock.Close()
		mac, err := d.readIdentity(ctx)
		if err != nil {
			return switches.Result{}, err
		}
		if mac != d.mac {
			return switches.Result{}, fmt.Errorf("%w: TP-Link device identity changed", switches.ErrConflict)
		}
	}
	if request.Resource == "vlan_mode" {
		if err := request.VLANMode.Validate(request.Action); err != nil {
			return switches.Result{}, err
		}
		return d.setDot1Q(ctx, request.VLANMode.Mode == "802.1q", apply)
	}
	before, err := d.readWriteState(ctx)
	if err != nil {
		return switches.Result{}, err
	}

	steps, value, err := before.planWrite(request)
	if err != nil {
		return switches.Result{}, err
	}
	after, err := d.runWrites(ctx, before, steps, apply)
	if err != nil {
		return switches.Result{}, err
	}
	return switches.Result{Changed: len(steps) != 0, Before: value(before), After: value(after)}, nil
}

func (before writeState) planWrite(request switches.Mutation) ([]writeStep, func(writeState) any, error) {
	var steps []writeStep
	var result func(writeState) any
	var err error
	switch request.Resource {
	case "vlan":
		if request.VLAN == nil {
			return nil, nil, switches.ErrInvalidRequest
		}
		var current switches.VLAN
		if row, exists := before.vlans[request.VLAN.ID]; exists {
			current = row.value()
		}
		if err := request.VLAN.CheckBaseline(current); err != nil {
			return nil, nil, err
		}
		steps, err = before.planVLAN(request.Action, *request.VLAN)
		result = func(s writeState) any {
			row, exists := s.vlans[request.VLAN.ID]
			if !exists {
				return nil
			}
			return row.value()
		}
	case "interface":
		if request.Action != "update" || request.Interface == nil {
			return nil, nil, switches.ErrInvalidRequest
		}
		index, ok := portIndex(request.Interface.Port)
		if !ok {
			return nil, nil, switches.ErrInvalidRequest
		}
		if err := request.Interface.CheckBaseline(before.pvids[index]); err != nil {
			return nil, nil, err
		}
		steps, err = before.planInterface(index, *request.Interface)
		result = func(s writeState) any { return switches.InterfaceFromPort(s.pvids[index], s.ports.status(index)) }
	default:
		return nil, nil, switches.ErrUnsupported
	}
	return steps, result, err
}

func (d *device) runWrites(ctx context.Context, current writeState, steps []writeStep, apply bool) (writeState, error) {
	for i, step := range steps {
		if apply {
			fresh, err := d.readWriteState(ctx)
			if err != nil {
				return writeState{}, writeFailure(i, err)
			}
			if !current.equalConfig(fresh) {
				return writeState{}, writeFailure(i, fmt.Errorf("%w: TP-Link configuration changed during apply", switches.ErrConflict))
			}
			current = fresh
		}
		for port := range portCount {
			if step.affected&(1<<port) != 0 && current.ports.LAG[port] != 0 {
				return writeState{}, writeFailure(i, fmt.Errorf("%w: TP-Link port %d belongs to a LAG", switches.ErrConflict, port+1))
			}
		}
		if !apply {
			current = step.after
			continue
		}
		if err := ctx.Err(); err != nil {
			return writeState{}, writeFailure(i, err)
		}
		group := vlanGroup
		if step.path == "/port_setting.cgi" {
			group = portGroup
		}
		_, sendErr := d.applyForm(ctx, step.path, step.view, step.query, group)
		actual, readErr := d.readWriteState(ctx)
		if sendErr != nil || readErr != nil || !step.after.equalConfig(actual) {
			return writeState{}, fmt.Errorf("%w: could not verify TP-Link change through %s", switches.ErrApplyUncertain, step.view)
		}
		current = actual
	}
	return current, nil
}

func writeFailure(completed int, err error) error {
	if completed != 0 {
		return fmt.Errorf("%w: %v", switches.ErrApplyUncertain, err)
	}
	return err
}

func lockDevice(kind, key string) (*flock.Flock, error) {
	dir, err := switches.ApplyLockDir()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, fmt.Errorf("create TP-Link lock directory: %w", err)
	}
	name := fmt.Sprintf("tplink-%s-%x.lock", kind, sha256.Sum256([]byte(key)))
	lock := flock.New(filepath.Join(dir, name))
	locked, err := lock.TryLock()
	if err != nil {
		return nil, fmt.Errorf("take TP-Link %s lock: %w", kind, err)
	}
	if !locked {
		return nil, fmt.Errorf("%w: another local TP-Link %s is in progress", switches.ErrConflict, kind)
	}
	return lock, nil
}

var vlanName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,10}$`)

func (s writeState) planVLAN(action string, intent switches.VLANIntent) ([]writeStep, error) {
	if !validVLAN(intent.ID) {
		return nil, switches.ErrInvalidRequest
	}
	if !s.vlanEnabled {
		return nil, fmt.Errorf("%w: enable 802.1Q on the TP-Link switch before changing VLANs", switches.ErrConflict)
	}
	before, exists := s.vlans[intent.ID]
	after := before
	switch action {
	case "create":
		if exists || len(s.vlans) >= s.vlanLimit {
			return nil, fmt.Errorf("%w: TP-Link VLAN already exists or the table is full", switches.ErrConflict)
		}
		if intent.Name == nil {
			return nil, switches.ErrInvalidRequest
		}
		after.id = intent.ID
	case "update":
		if !exists {
			return nil, switches.ErrNotFound
		}
	case "delete":
		if !exists {
			return nil, nil
		}
		if intent.ID == 1 {
			return nil, fmt.Errorf("%w: cannot delete the TP-Link default VLAN", switches.ErrConflict)
		}
		after = vlanRow{}
	default:
		return nil, switches.ErrInvalidRequest
	}

	var query url.Values
	if action == "delete" {
		query = url.Values{"qvlan_del": {"Delete"}, "selVlans": {strconv.Itoa(intent.ID)}}
	} else {
		var err error
		after, err = vlanAfter(after, intent)
		if err != nil {
			return nil, err
		}
		if after == before {
			return nil, nil
		}
		if after.id != 1 && (after.tagged|after.untagged) == 0 {
			return nil, &switches.InvalidRequestError{
				Reason:  switches.InvalidVLANMemberRequired,
				Message: "TP-Link 802.1Q VLANs require at least one tagged or untagged member port.",
			}
		}
		if after.name != "" && !vlanName.MatchString(after.name) {
			return nil, fmt.Errorf("%w: existing TP-Link VLAN name cannot be preserved by the write form", switches.ErrConflict)
		}
		query = vlanForm(after)
	}
	affected := (before.tagged ^ after.tagged) | (before.untagged ^ after.untagged)
	covered := after.tagged | after.untagged
	for id, row := range s.vlans {
		if id != intent.ID {
			covered |= row.tagged | row.untagged
		}
	}
	if affected&^covered != 0 {
		return nil, fmt.Errorf("%w: a TP-Link port must remain in at least one VLAN", switches.ErrConflict)
	}
	removed := (before.tagged | before.untagged) &^ (after.tagged | after.untagged)
	removedUntagged := before.untagged &^ after.untagged
	for port, pvid := range s.pvids {
		bit := uint(1 << port)
		if pvid.PVID == intent.ID && (action == "delete" || (removed|removedUntagged)&bit != 0) {
			return nil, fmt.Errorf("%w: TP-Link VLAN is in use as a PVID on port %d", switches.ErrConflict, port+1)
		}
	}
	s.vlans = maps.Clone(s.vlans)
	if action == "delete" {
		delete(s.vlans, intent.ID)
	} else {
		s.vlans[intent.ID] = after
	}
	return []writeStep{{path: "/qvlanSet.cgi", view: vlanPath, query: query, after: s, affected: affected}}, nil
}

func vlanAfter(row vlanRow, intent switches.VLANIntent) (vlanRow, error) {
	if intent.Name != nil {
		if !vlanName.MatchString(*intent.Name) {
			return vlanRow{}, fmt.Errorf("%w: TP-Link VLAN names must contain 1–10 letters, digits, hyphens, or underscores", switches.ErrInvalidRequest)
		}
		row.name = *intent.Name
	}
	var err error
	if intent.Tagged != nil {
		row.tagged, err = memberMask(*intent.Tagged)
		if err != nil {
			return vlanRow{}, err
		}
	}
	if intent.Untagged != nil {
		row.untagged, err = memberMask(*intent.Untagged)
		if err != nil {
			return vlanRow{}, err
		}
	}
	if row.tagged&row.untagged != 0 {
		return vlanRow{}, fmt.Errorf("%w: a TP-Link port cannot be both tagged and untagged in one VLAN", switches.ErrInvalidRequest)
	}
	return row, nil
}

func vlanForm(row vlanRow) url.Values {
	form := url.Values{"qvlan_add": {"Add/Modify"}, "vid": {strconv.Itoa(row.id)}, "vname": {row.name}}
	for i := range portCount {
		mode := "2"
		switch {
		case row.untagged&(1<<i) != 0:
			mode = "0"
		case row.tagged&(1<<i) != 0:
			mode = "1"
		}
		form.Set("selType_"+strconv.Itoa(i+1), mode)
	}
	return form
}

func memberMask(ports []string) (uint, error) {
	var mask uint
	for _, port := range ports {
		i, ok := portIndex(port)
		if !ok || mask&(1<<i) != 0 {
			return 0, fmt.Errorf("%w: expected distinct TP-Link physical ports 1–8", switches.ErrInvalidRequest)
		}
		mask |= 1 << i
	}
	return mask, nil
}

func portIndex(port string) (int, bool) {
	number, err := strconv.Atoi(port)
	return number - 1, err == nil && number >= 1 && number <= portCount && strconv.Itoa(number) == port
}

func (s writeState) planInterface(index int, intent switches.InterfaceIntent) ([]writeStep, error) {
	if intent.Admission != nil || intent.Description != nil {
		return nil, switches.ErrUnsupported
	}
	var steps []writeStep
	bit := uint(1 << index)
	if intent.PVID != nil && *intent.PVID != s.pvids[index].PVID {
		if !validVLAN(*intent.PVID) {
			return nil, switches.ErrInvalidRequest
		}
		if !s.vlanEnabled || s.vlans[*intent.PVID].untagged&bit == 0 {
			return nil, fmt.Errorf("%w: TP-Link PVID requires 802.1Q and an untagged membership in that VLAN", switches.ErrConflict)
		}
		s.pvids = slices.Clone(s.pvids)
		s.pvids[index].PVID = *intent.PVID
		query := url.Values{"pbm": {strconv.FormatUint(uint64(bit), 10)}, "pvid": {strconv.Itoa(*intent.PVID)}}
		steps = append(steps, writeStep{path: "/vlanPvidSet.cgi", view: pvidPath, query: query, after: s, affected: bit})
	}
	if intent.Enabled != nil && *intent.Enabled != (s.ports.State[index] == 1) {
		speed := s.ports.Speed[index]
		if speed == 0 || speed == unreportedSpeed {
			return nil, fmt.Errorf("%w: current TP-Link port speed setting is unknown", switches.ErrConflict)
		}
		state := 0
		if *intent.Enabled {
			state = 1
		}
		s.ports.State = slices.Clone(s.ports.State)
		s.ports.State[index] = state
		query := url.Values{"portid": {intent.Port}, "state": {strconv.Itoa(state)}, "speed": {strconv.Itoa(speed)}, "apply": {"Apply"}}
		if speed == autoSpeed || speed == 6 {
			query.Set("flowcontrol", strconv.Itoa(s.ports.Flow[index]))
		}
		steps = append(steps, writeStep{path: "/port_setting.cgi", view: portPath, query: query, after: s, affected: bit})
	}
	return steps, nil
}
