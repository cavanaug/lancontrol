package trendnetrest

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"

	"github.com/gofrs/flock"

	"github.com/cavanaug/switchctl/internal/switches"
)

type writeVLAN struct {
	switches.VLAN
	advertise bool
	forbidden []string
	static    bool
}

type writeState struct {
	profile
	vlans     map[int]writeVLAN
	ports     map[string]nativePort
	protected map[int]bool
	blocked   map[string]bool
}

func (s writeState) equalConfig(other writeState) bool {
	return maps.Equal(s.protected, other.protected) && maps.Equal(s.blocked, other.blocked) &&
		reflect.DeepEqual(s.vlans, other.vlans) && maps.EqualFunc(s.ports, other.ports, func(a, b nativePort) bool {
		// Link speed is operational; the VLAN table verifies membership.
		a.LinkSpeed, b.LinkSpeed = "", ""
		a.Tagged, a.Untagged, b.Tagged, b.Untagged = nil, nil, nil, nil
		return reflect.DeepEqual(a, b)
	})
}

type writeStep struct {
	method, path string
	body         any
	affected     []string
	after        writeState
}

func (d *device) Mutate(ctx context.Context, req switches.Mutation, apply bool) (switches.Result, error) {
	if !d.writeUI || d.mac == "" {
		return switches.Result{}, switches.ErrUnsupported
	}
	if !d.layer2DraftWrites {
		switch req.Resource {
		case "lldp", "storm_control", "qos_ports":
			return switches.Result{}, switches.ErrUnsupported
		case "interface":
			if req.Interface != nil && req.Interface.Isolated != nil {
				return switches.Result{}, switches.ErrUnsupported
			}
		}
	}
	switch req.Resource {
	case "lldp":
		return d.mutateLLDP(ctx, req, apply)
	case "storm_control":
		return d.mutateStormControl(ctx, req, apply)
	case "qos_ports":
		return d.mutatePortQoS(ctx, req, apply)
	case "ssh_cli", "telnet_cli":
		return d.mutateCLIAccess(ctx, req, apply)
	}
	if apply {
		lock, err := lockApply(d.mac)
		if err != nil {
			return switches.Result{}, err
		}
		defer lock.Close()
		if err := d.checkWriteIdentity(ctx); err != nil {
			return switches.Result{}, err
		}
	}
	before, err := d.readWriteState(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	var steps []writeStep
	var value func(writeState) any
	switch {
	case req.Resource == "vlan" && req.VLAN != nil:
		if err := req.VLAN.CheckBaseline(before.vlans[req.VLAN.ID].VLAN); err != nil {
			return switches.Result{}, err
		}
		steps, err = before.planVLAN(req.Action, *req.VLAN)
		value = func(state writeState) any {
			row, ok := state.vlans[req.VLAN.ID]
			if !ok {
				return nil
			}
			return row.VLAN
		}
	case req.Resource == "interface" && req.Action == "update" && req.Interface != nil:
		row := before.ports[req.Interface.Port]
		if err := req.Interface.CheckBaseline(switches.PortVLAN{
			Port: row.ID, PVID: row.PVID, Admission: admissionModes[row.Admission], Isolated: row.Isolation,
		}); err != nil {
			return switches.Result{}, err
		}
		steps, err = before.planPort(*req.Interface)
		value = func(state writeState) any {
			row := state.ports[req.Interface.Port]
			pvid := row.PVID
			link := linkUp(row)
			return switches.Interface{
				Port: row.ID, PVID: &pvid, Enabled: row.Enabled, Description: row.Description, LinkUp: &link,
				Admission: switches.NormalizeAdmission(admissionModes[row.Admission]), Isolated: row.Isolation,
			}
		}
	default:
		return switches.Result{}, switches.ErrInvalidRequest
	}
	if err != nil {
		return switches.Result{}, err
	}
	after, err := d.applySteps(ctx, before, steps, apply)
	if err != nil {
		return switches.Result{}, err
	}
	return switches.Result{Changed: len(steps) != 0, Before: value(before), After: value(after)}, nil
}

func (d *device) checkWriteIdentity(ctx context.Context) error {
	info, err := d.systemInfo(ctx)
	if err != nil {
		return err
	}
	if !d.profile.matchesIdentity(info) || !d.profile.matchesProtocol(info) || info.deviceMAC() != d.mac {
		return fmt.Errorf("%w: TRENDnet device identity changed", switches.ErrConflict)
	}
	return d.checkLayout(ctx)
}

func (d *device) applySteps(ctx context.Context, current writeState, steps []writeStep, apply bool) (writeState, error) {
	for i, step := range steps {
		if apply {
			fresh, err := d.readWriteState(ctx)
			if err != nil {
				return writeState{}, applyError(i, err)
			}
			if !current.equalConfig(fresh) {
				return writeState{}, applyError(i, fmt.Errorf("%w: TRENDnet configuration changed during apply", switches.ErrConflict))
			}
			current = fresh
		}
		if err := current.checkPhysicalPorts(step.affected, false); err != nil {
			return writeState{}, applyError(i, err)
		}
		if err := current.checkPortMembership(step.affected); err != nil {
			return writeState{}, applyError(i, err)
		}
		if !apply {
			current = step.after
			continue
		}
		payload := step.body
		if rows, ok := payload.([]nativePort); ok {
			row := rows[0]
			fresh := current.ports[row.ID]
			row.Tagged, row.Untagged = fresh.Tagged, fresh.Untagged
			payload = []nativePort{row}
		}
		body, err := json.Marshal(payload)
		if err != nil {
			return writeState{}, applyError(i, err)
		}
		if err := ctx.Err(); err != nil {
			return writeState{}, applyError(i, err)
		}
		d.mu.RLock()
		if d.token == "" {
			d.mu.RUnlock()
			return writeState{}, applyError(i, errors.New("TRENDnet session is closed"))
		}
		sendErr := d.rest(ctx, step.method, step.path, d.token, body, nil)
		d.mu.RUnlock()
		actual, readErr := d.readWriteState(ctx)
		if readErr == nil {
			readErr = actual.checkPortMembership(step.affected)
		}
		if sendErr != nil || readErr != nil || !step.after.equalConfig(actual) {
			return writeState{}, fmt.Errorf("%w: could not verify TRENDnet change through %s", switches.ErrApplyUncertain, step.path)
		}
		current = actual
	}
	return current, nil
}

func applyError(completed int, err error) error {
	if completed != 0 {
		return fmt.Errorf("%w: %v", switches.ErrApplyUncertain, err)
	}
	return err
}

func lockApply(mac string) (*flock.Flock, error) {
	dir, err := switches.ApplyLockDir()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	name := fmt.Sprintf("trendnetrest-%x.lock", sha256.Sum256([]byte(mac)))
	lock := flock.New(filepath.Join(dir, name))
	locked, err := lock.TryLock()
	if err != nil {
		return nil, err
	}
	if !locked {
		return nil, fmt.Errorf("%w: another local TRENDnet apply is in progress", switches.ErrConflict)
	}
	return lock, nil
}

func linkUp(port nativePort) bool {
	return port.LinkSpeed != "Disabled" && port.LinkSpeed != "Disconnected"
}
