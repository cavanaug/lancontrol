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

	"github.com/cavanaug/lancontrol/internal/switches"
)

type writeVLAN struct {
	switches.VLAN
	advertise bool
	forbidden []string
	static    bool
}

type writeState struct {
	profile
	writeProtection
	vlans map[int]writeVLAN
	ports map[string]nativePort
	lldp  *switches.LLDPConfig
}

func (s writeState) equalConfig(other writeState) bool {
	return s.managementUplink == other.managementUplink && s.uplinkInLAG == other.uplinkInLAG &&
		maps.Equal(s.protected, other.protected) && maps.Equal(s.blocked, other.blocked) &&
		reflect.DeepEqual(s.lldp, other.lldp) && reflect.DeepEqual(s.vlans, other.vlans) &&
		maps.EqualFunc(s.ports, other.ports, func(a, b nativePort) bool {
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
	logicalPort  string
}

func (s writeStep) matches(before, after writeState) bool {
	return before.equalConfig(after) && (s.logicalPort == "" || maps.Equal(before.lagSlots, after.lagSlots))
}

func (d *device) canEditLogicalDescriptions() bool {
	return d.writeUI && d.profile.logicalDescriptions && d.layer2DraftWrites && d.serial != ""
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
	case "syslog":
		return d.mutateSyslog(ctx, req, apply)
	case "lldp":
		return d.mutateLLDP(ctx, req, apply)
	case "storm_control":
		return d.mutateStormControl(ctx, req, apply)
	case "qos_ports":
		return d.mutatePortQoS(ctx, req, apply)
	case "ssh_cli", "telnet_cli":
		return d.mutateCLIAccess(ctx, req, apply)
	}
	serial := ""
	if req.Resource == "interface" && req.Action == "update" && req.Interface != nil &&
		d.profile.portNumber(req.Interface.Port) > d.profile.physicalPorts {
		if !d.canEditLogicalDescriptions() {
			return switches.Result{}, switches.ErrUnsupported
		}
		if !req.Interface.DescriptionOnly() {
			return switches.Result{}, switches.ErrInvalidRequest
		}
		if req.Interface.Force {
			return switches.Result{}, fmt.Errorf("%w: force is not supported for TRENDnet logical ports", switches.ErrConflict)
		}
		serial = d.serial
	}
	if apply {
		lock, err := lockApply(d.mac)
		if err != nil {
			return switches.Result{}, err
		}
		defer lock.Close()
		if err := d.checkWriteIdentityWithSerial(ctx, serial); err != nil {
			return switches.Result{}, err
		}
	}
	before, err := d.readWriteState(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	steps, value, forceUplink, err := d.planConfigWrite(before, req)
	if err != nil {
		return switches.Result{}, err
	}
	after, err := d.applySteps(ctx, before, steps, apply, forceUplink)
	if err != nil {
		return switches.Result{}, err
	}
	return switches.Result{Changed: len(steps) != 0, Before: value(before), After: value(after)}, nil
}

func (d *device) planConfigWrite(before writeState, req switches.Mutation) ([]writeStep, func(writeState) any, bool, error) {
	var steps []writeStep
	var value func(writeState) any
	var err error
	forceUplink := false
	switch {
	case req.Resource == "vlan" && req.VLAN != nil:
		if err := req.VLAN.CheckBaseline(before.vlans[req.VLAN.ID].VLAN); err != nil {
			return nil, nil, false, err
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
		forceSupported := d.profile.is3102Stock() && d.layer2DraftWrites
		standaloneUplink := req.Interface.Port == before.managementUplink && !before.uplinkInLAG
		if req.Interface.Force {
			if !req.Interface.DescriptionOnly() {
				return nil, nil, false, switches.ErrInvalidRequest
			}
			if !forceSupported {
				return nil, nil, false, switches.ErrUnsupported
			}
			if !standaloneUplink {
				return nil, nil, false, fmt.Errorf("%w: force requires a standalone management uplink", switches.ErrConflict)
			}
			forceUplink = true
		}
		row := before.ports[req.Interface.Port]
		if expected := req.Interface.ExpectedDescription; expected != nil && (row.Description == nil || *row.Description != *expected) {
			return nil, nil, false, fmt.Errorf("%w: staged port description changed; abort and restage", switches.ErrConflict)
		}
		if err := req.Interface.CheckBaseline(switches.PortVLAN{
			Port: row.ID, PVID: row.PVID, Admission: admissionModes[row.Admission], Isolated: row.Isolation,
		}); err != nil {
			return nil, nil, false, err
		}
		steps, err = before.planPort(*req.Interface)
		if err == nil && len(steps) != 0 && !forceUplink && req.Interface.DescriptionOnly() && standaloneUplink && forceSupported {
			return nil, nil, false, &switches.ConflictError{
				Reason: switches.ConflictProtectedPort, Port: req.Interface.Port,
				Message: fmt.Sprintf("a description change on management uplink %s requires force", req.Interface.Port),
			}
		}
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
		return nil, nil, false, switches.ErrInvalidRequest
	}
	return steps, value, forceUplink, err
}

func (d *device) checkWriteIdentity(ctx context.Context) error {
	return d.checkWriteIdentityWithSerial(ctx, "")
}

func (d *device) checkWriteIdentityWithSerial(ctx context.Context, serial string) error {
	info, err := d.systemInfo(ctx)
	if err != nil {
		return err
	}
	if !d.profile.matchesIdentity(info) || !d.profile.matchesProtocol(info) || info.deviceMAC() != d.mac ||
		serial != "" && info.Serial != serial {
		return fmt.Errorf("%w: TRENDnet device identity changed", switches.ErrConflict)
	}
	return d.checkLayout(ctx)
}

func (d *device) applySteps(ctx context.Context, current writeState, steps []writeStep, apply, forceUplink bool) (writeState, error) {
	includeLLDP := current.lldp != nil
	for i, step := range steps {
		if apply {
			fresh, err := d.readChangeSetState(ctx, includeLLDP)
			if err != nil {
				return writeState{}, applyError(i, err)
			}
			if !step.matches(current, fresh) {
				return writeState{}, applyError(i, fmt.Errorf("%w: TRENDnet configuration changed during apply", switches.ErrConflict))
			}
			current = fresh
		}
		if step.logicalPort != "" {
			if err := current.checkUnusedLogicalPort(step.logicalPort); err != nil {
				return writeState{}, applyError(i, err)
			}
		} else {
			if err := current.checkPhysicalPorts(step.affected, forceUplink); err != nil {
				return writeState{}, applyError(i, err)
			}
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
		actual, readErr := d.readChangeSetState(ctx, includeLLDP)
		if readErr == nil {
			readErr = actual.checkPortMembership(step.affected)
		}
		if readErr == nil && step.logicalPort != "" {
			readErr = actual.checkUnusedLogicalPort(step.logicalPort)
		}
		if sendErr != nil || readErr != nil || !step.matches(step.after, actual) {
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
