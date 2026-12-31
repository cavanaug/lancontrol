package tplinkeasymanaged

import (
	"context"
	"fmt"
	"maps"
	"math/bits"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"

	"github.com/gofrs/flock"

	"github.com/cavanaug/lancontrol/internal/switches"
)

type writeStep struct {
	path, view string
	query      url.Values
	affected   uint64 // bit N identifies physical port N
	after      state
}

func (d *device) bindWrites(conn *switches.Connection) {
	if d.mac != "" {
		conn.VLANWrite, conn.InterfaceWrite = d, d
		conn.IGMPConfigWrite = d
		conn.LoopConfigWrite = d
		conn.MirroringWrite = d
		conn.ChangeSet = d
		conn.ConfigCopyWrites = switches.CopyVLAN | switches.CopyPortPVID | switches.CopyPortAdmin
		conn.BindStagedEdits()
	}
}

func (d *device) lockApply() (*flock.Flock, error) {
	// Serialize local applies even when the same device has multiple
	// addresses or cookie sessions. The native MAC is already normalized.
	dir, err := switches.ApplyLockDir()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	lock := flock.New(filepath.Join(dir, "tplink-easy-managed-"+d.mac+".lock"))
	ok, err := lock.TryLock()
	if ok && err == nil {
		return lock, nil
	}
	lock.Close()
	if err != nil {
		return nil, err
	}
	return nil, fmt.Errorf("%w: another local TP-Link Easy Managed apply is in progress", switches.ErrConflict)
}

func (d *device) Mutate(ctx context.Context, request switches.Mutation, apply bool) (switches.Result, error) {
	if d.mac == "" {
		return switches.Result{}, switches.ErrUnsupported
	}
	if apply {
		lock, err := d.lockApply()
		if err != nil {
			return switches.Result{}, err
		}
		defer lock.Close()
	}
	before, err := d.writeState(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	steps, value, err := d.planWrite(before, request)
	if err != nil {
		return switches.Result{}, err
	}
	after, err := d.runSteps(ctx, before, steps, apply)
	if err != nil {
		return switches.Result{}, err
	}
	return switches.Result{Changed: len(steps) != 0, Before: value(before), After: value(after)}, nil
}

func (d *device) planWrite(before state, request switches.Mutation) ([]writeStep, func(state) any, error) {
	var steps []writeStep
	var value func(state) any
	var err error
	switch request.Resource {
	case "vlan":
		if request.VLAN == nil || !validVLAN(request.VLAN.ID) {
			return nil, nil, switches.ErrInvalidRequest
		}
		id := request.VLAN.ID
		steps, err = before.planVLAN(request.Action, *request.VLAN)
		value = func(s state) any {
			if row, exists := s.vlans[id]; exists {
				return row.value(len(s.ports))
			}
			return nil
		}
	case "interface":
		if request.Action != "update" || request.Interface == nil {
			return nil, nil, switches.ErrInvalidRequest
		}
		index, indexErr := portIndex(request.Interface.Port, len(before.ports))
		if indexErr != nil {
			return nil, nil, indexErr
		}
		steps, err = before.planInterface(index, *request.Interface)
		value = func(s state) any {
			port := s.ports[index]
			return switches.InterfaceFromPort(port.portVLAN(index), port.status(index, d.profile.omadaV2))
		}
	default:
		return nil, nil, switches.ErrUnsupported
	}
	return steps, value, err
}

func (d *device) writeState(ctx context.Context) (state, error) {
	profile, mac, err := readIdentity(ctx, d.read)
	if err != nil {
		return state{}, err
	}
	if profile != d.profile || mac != d.mac {
		return state{}, fmt.Errorf("%w: TP-Link Easy Managed identity changed", switches.ErrConflict)
	}
	return d.profile.readState(ctx, d.read)
}

func (d *device) runSteps(ctx context.Context, current state, steps []writeStep, apply bool) (state, error) {
	for i, step := range steps {
		if apply {
			fresh, err := d.writeState(ctx)
			if err != nil {
				return state{}, incompleteApply(i, err)
			}
			if !current.equalConfig(fresh) {
				return state{}, incompleteApply(i, fmt.Errorf("%w: TP-Link Easy Managed configuration changed during apply", switches.ErrConflict))
			}
			current = fresh
		}
		for index, port := range current.ports {
			if step.affected&(1<<(index+1)) != 0 && (port.lag != 0 || port.loopState != 0) {
				return state{}, incompleteApply(i, fmt.Errorf("%w: TP-Link Easy Managed port %d belongs to a LAG or is loop-protected", switches.ErrConflict, index+1))
			}
		}
		if !apply {
			current = step.after
			continue
		}
		if err := ctx.Err(); err != nil {
			return state{}, incompleteApply(i, err)
		}
		_, sendErr := d.exchange(ctx, step.path, step.view, step.query, nil)
		actual, readErr := d.writeState(ctx)
		if sendErr != nil || readErr != nil || !step.after.equalConfig(actual) {
			return state{}, fmt.Errorf("%w: could not verify TP-Link Easy Managed write through %s", switches.ErrApplyUncertain, step.view)
		}
		current = actual
	}
	return current, nil
}

func incompleteApply(completed int, err error) error {
	if completed != 0 {
		return fmt.Errorf("%w: %v", switches.ErrApplyUncertain, err)
	}
	return err
}

func (s state) equalConfig(other state) bool {
	return s.management == other.management && s.limit == other.limit &&
		s.ip.SameConfiguration(other.ip) && maps.Equal(s.vlans, other.vlans) &&
		slices.EqualFunc(s.ports, other.ports, func(a, b port) bool {
			a.link, a.linkSpeed, a.linkDuplex, a.linkFlow = b.link, b.linkSpeed, b.linkDuplex, b.linkFlow
			a.loopState = b.loopState
			return a == b
		})
}

var vlanName = regexp.MustCompile(`^[A-Za-z0-9_-]{0,10}$`)

func (s state) planVLAN(action string, intent switches.VLANIntent) ([]writeStep, error) {
	before, exists := s.vlans[intent.ID]
	if err := intent.CheckBaseline(before.value(len(s.ports))); err != nil {
		return nil, err
	}
	after := before
	var nativeAction string
	switch action {
	case "create":
		if exists || len(s.vlans) >= s.limit {
			return nil, fmt.Errorf("%w: TP-Link Easy Managed VLAN already exists or the table is full", switches.ErrConflict)
		}
		if intent.Name == nil || *intent.Name == "" {
			return nil, switches.ErrInvalidRequest
		}
		nativeAction = "add"
		after.id, after.slot = intent.ID, s.firstFreeSlot()
	case "update":
		if !exists {
			return nil, switches.ErrNotFound
		}
		nativeAction = "mod"
	case "delete":
		if !exists {
			return nil, nil
		}
		nativeAction = "del"
	default:
		return nil, switches.ErrInvalidRequest
	}
	if nativeAction == "del" {
		after = vlan{}
	} else {
		var err error
		after, err = vlanCandidate(after, intent, len(s.ports))
		if err != nil {
			return nil, err
		}
		if after == before {
			return nil, nil
		}
		if after.tagged|after.untagged == 0 {
			return nil, fmt.Errorf("%w: a TP-Link Easy Managed VLAN must have at least one member", switches.ErrInvalidRequest)
		}
	}
	if intent.ID == s.management || (intent.ID == 1 && nativeAction == "del") {
		return nil, fmt.Errorf("%w: cannot modify the management VLAN or delete the default VLAN", switches.ErrConflict)
	}

	beforeMembers, afterMembers := before.tagged|before.untagged, after.tagged|after.untagged
	affected := (before.tagged ^ after.tagged) | (before.untagged ^ after.untagged)
	covered := afterMembers
	for id, row := range s.vlans {
		if id != intent.ID {
			covered |= row.tagged | row.untagged
		}
	}
	if affected&^covered != 0 {
		return nil, fmt.Errorf("%w: affected ports must retain VLAN membership", switches.ErrConflict)
	}
	removed := beforeMembers &^ afterMembers
	removedUntagged := before.untagged &^ after.untagged
	for index, port := range s.ports {
		if port.pvid == intent.ID && (nativeAction == "del" || (removed|removedUntagged)&(1<<(index+1)) != 0) {
			return nil, fmt.Errorf("%w: TP-Link Easy Managed VLAN is in use as a PVID on port %d", switches.ErrConflict, index+1)
		}
	}
	row := after
	s.vlans = maps.Clone(s.vlans)
	if nativeAction == "del" {
		row = before
		delete(s.vlans, intent.ID)
	} else {
		s.vlans[intent.ID] = after
	}
	query := url.Values{
		"action": {nativeAction}, "vid": {strconv.Itoa(row.id)}, "vidx": {strconv.Itoa(row.slot)},
		"tagMbrs": {strconv.FormatUint(row.tagged, 10)}, "untagMbrs": {strconv.FormatUint(row.untagged, 10)},
	}
	if nativeAction == "mod" {
		added := afterMembers &^ beforeMembers
		query.Set("addPbmp", strconv.FormatUint(added, 10))
		query.Set("delPbmp", strconv.FormatUint(removed, 10))
		query.Set("changePcnt", strconv.Itoa(bits.OnesCount64(added|removed)))
	}
	if nativeAction != "del" && before.name != row.name {
		query.Set("name", row.name)
	}
	return []writeStep{{path: "/qvlanSet.cgi", view: "/" + vlanPage, query: query, affected: affected, after: s}}, nil
}

func (s state) firstFreeSlot() int {
	var used uint64
	for _, row := range s.vlans {
		used |= 1 << (row.slot - 1)
	}
	return bits.TrailingZeros64(^used) + 1
}

func vlanCandidate(row vlan, intent switches.VLANIntent, ports int) (vlan, error) {
	if intent.Name != nil {
		if !vlanName.MatchString(*intent.Name) {
			return vlan{}, fmt.Errorf("%w: TP-Link VLAN names allow up to 10 letters, digits, hyphens, or underscores", switches.ErrInvalidRequest)
		}
		row.name = *intent.Name
	}
	var err error
	if intent.Tagged != nil {
		row.tagged, err = memberMask(*intent.Tagged, ports)
		if err != nil {
			return vlan{}, err
		}
	}
	if intent.Untagged != nil {
		row.untagged, err = memberMask(*intent.Untagged, ports)
		if err != nil {
			return vlan{}, err
		}
	}
	if row.tagged&row.untagged != 0 {
		return vlan{}, fmt.Errorf("%w: a VLAN port cannot be both tagged and untagged", switches.ErrInvalidRequest)
	}
	return row, nil
}

func memberMask(members []string, ports int) (uint64, error) {
	var mask uint64
	for _, member := range members {
		index, err := portIndex(member, ports)
		if err != nil {
			return 0, err
		}
		bit := uint64(1) << (index + 1)
		if mask&bit != 0 {
			return 0, fmt.Errorf("%w: duplicate VLAN member", switches.ErrInvalidRequest)
		}
		mask |= bit
	}
	return mask, nil
}

func portIndex(port string, ports int) (int, error) {
	number, err := strconv.Atoi(port)
	if err != nil || number < 1 || number > ports || strconv.Itoa(number) != port {
		return 0, fmt.Errorf("%w: expected a physical port from 1 through %d", switches.ErrInvalidRequest, ports)
	}
	return number - 1, nil
}

func (s state) planInterface(index int, intent switches.InterfaceIntent) ([]writeStep, error) {
	if intent.Admission != nil || intent.Description != nil {
		return nil, switches.ErrUnsupported
	}
	port := s.ports[index]
	if err := intent.CheckBaseline(port.portVLAN(index)); err != nil {
		return nil, err
	}
	var steps []writeStep
	bit := uint64(1) << (index + 1)
	if intent.PVID != nil && *intent.PVID != port.pvid {
		if !validVLAN(*intent.PVID) {
			return nil, switches.ErrInvalidRequest
		}
		if s.vlans[*intent.PVID].untagged&bit == 0 {
			return nil, fmt.Errorf("%w: the PVID requires an untagged membership in the target VLAN", switches.ErrConflict)
		}
		s.ports = slices.Clone(s.ports)
		s.ports[index].pvid = *intent.PVID
		query := url.Values{
			"vid": {strconv.Itoa(*intent.PVID)}, "ingressCheck": {strconv.Itoa(port.ingress)},
			"changePbmp": {strconv.FormatUint(bit, 10)}, "changePcnt": {"1"},
		}
		steps = append(steps, writeStep{path: "/qvlanPvidSet.cgi", view: "/" + vlanPage, query: query, affected: bit, after: s})
	}
	if intent.Enabled != nil && *intent.Enabled != (port.admin == 1) {
		admin := 0
		if *intent.Enabled {
			admin = 1
		}
		s.ports = slices.Clone(s.ports)
		s.ports[index].admin = admin
		// The port-settings form includes only changed options and uses a
		// zero-based physical bitmap, unlike the VLAN and PVID forms.
		query := url.Values{"port_bit": {strconv.FormatUint(bit>>1, 10)}, "state": {strconv.Itoa(admin)}}
		steps = append(steps, writeStep{path: "/port_setting.cgi", view: "/" + portPage, query: query, affected: bit, after: s})
	}
	return steps, nil
}
