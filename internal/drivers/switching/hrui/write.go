package hrui

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/gofrs/flock"

	"github.com/cavanaug/switchctl/internal/switches"
)

const (
	vlanForm       = "/vlan.cgi?page=static"
	portForm       = "/vlan.cgi?page=port_based"
	vlanDeleteForm = "/vlan.cgi?page=getRmvVlanEntry"
)

type switchState struct {
	vlans map[int]VLAN
	ports map[string]PortVLAN
}

func (d *Device) snapshot(ctx context.Context) (switchState, error) {
	ports, err := d.PortVLANs(ctx)
	if err != nil {
		return switchState{}, err
	}
	vlans, err := d.VLANs(ctx)
	if err != nil {
		return switchState{}, err
	}
	state := switchState{make(map[int]VLAN, len(vlans)), make(map[string]PortVLAN, len(ports))}
	for _, vlan := range vlans {
		state.vlans[vlan.ID] = vlan
	}
	for _, port := range ports {
		state.ports[port.Port] = port
	}
	return state, nil
}

func sameMembers(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for _, port := range a {
		if !slices.Contains(b, port) {
			return false
		}
	}
	return true
}

func sameVLAN(a, b VLAN) bool {
	return a.ID == b.ID && a.Name == b.Name &&
		sameMembers(a.Tagged, b.Tagged) && sameMembers(a.Untagged, b.Untagged)
}

func (s switchState) equal(other switchState) bool {
	return maps.EqualFunc(s.vlans, other.vlans, sameVLAN) && maps.Equal(s.ports, other.ports)
}

// A plan changes one VLAN or one physical port with one native request.
type Plan struct {
	device         *Device
	before         switchState
	vlanID         int
	vlan           *VLAN
	port           *PortVLAN
	verifiedStatus switches.PortStatus
	attempted      bool
}

func (d *Device) StageVLAN(ctx context.Context, id int, remove bool) (switches.VLANPlan, error) {
	return d.EditVLAN(ctx, id, remove)
}

func (d *Device) StagePort(ctx context.Context, port int) (switches.PortPlan, error) {
	return d.EditPort(ctx, port)
}

func (d *Device) EditVLAN(ctx context.Context, id int, remove bool) (*Plan, error) {
	if !validVID(id) || (remove && id == 1) {
		return nil, errors.New("invalid VLAN ID or attempt to delete default VLAN 1")
	}
	before, err := d.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	plan := &Plan{device: d, before: before, vlanID: id}
	if !remove {
		vlan := before.vlans[id]
		vlan.ID = id
		plan.vlan = &vlan
	}
	return plan, nil
}

func (d *Device) EditPort(ctx context.Context, port int) (*Plan, error) {
	if port < 1 || port > d.profile.ports {
		return nil, fmt.Errorf("expected a physical port from 1 to %d", d.profile.ports)
	}
	before, err := d.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	value := before.ports[strconv.Itoa(port)]
	return &Plan{device: d, before: before, port: &value}, nil
}

func (p *Plan) SetName(name string) error {
	if p.vlan == nil {
		return errors.New("select a VLAN before setting its name")
	}
	if len(name) == 0 || len(name) > 16 || strings.TrimSpace(name) != name ||
		strings.ContainsFunc(name, func(r rune) bool { return r < ' ' || r > '~' }) {
		return errors.New("VLAN name must be 1–16 printable ASCII characters without surrounding spaces")
	}
	p.vlan.Name = name
	return nil
}

func (p *Plan) SetMembers(tagged bool, ports []string) error {
	if p.vlan == nil {
		return errors.New("select a VLAN before setting membership")
	}
	other := p.vlan.Tagged
	if tagged {
		other = p.vlan.Untagged
	}
	var members []string
	seen := make(map[string]bool, len(ports))
	for _, value := range ports {
		port, ok := p.device.portLabel(value)
		if !ok || strings.HasPrefix(port, "Trunk") || seen[port] || slices.Contains(other, port) {
			return errors.New("use unique physical ports with no tagged/untagged overlap")
		}
		seen[port] = true
		members = append(members, port)
	}
	if tagged {
		p.vlan.Tagged = members
	} else {
		p.vlan.Untagged = members
	}
	return nil
}

func (p *Plan) SetPVID(id int) error {
	if p.port == nil || !validVID(id) {
		return errors.New("select a physical port and specify a PVID from 1 to 4094")
	}
	p.port.PVID = id
	return nil
}

func (p *Plan) SetAdmission(admission string) error {
	if p.port == nil {
		return errors.New("select a physical port before setting frame admission")
	}
	switch strings.ToLower(admission) {
	case "all":
		p.port.Admission = "All"
	case "tagged-only":
		p.port.Admission = "Tag-only"
	case "untagged-only":
		p.port.Admission = "Untag-only"
	default:
		return errors.New("expected all, tagged-only or untagged-only")
	}
	return nil
}

func (p *Plan) desired() switchState {
	after := p.before
	if p.port != nil {
		after.ports = maps.Clone(after.ports)
		after.ports[p.port.Port] = *p.port
	} else {
		after.vlans = maps.Clone(after.vlans)
		if p.vlan == nil {
			delete(after.vlans, p.vlanID)
		} else {
			after.vlans[p.vlanID] = *p.vlan
		}
	}
	return after
}

func (p *Plan) Change() switches.Change {
	if p.before.equal(p.desired()) {
		return switches.Change{}
	}
	if p.port != nil {
		old := p.before.ports[p.port.Port]
		port := *p.port
		return switches.Change{BeforePort: &old, AfterPort: &port}
	}
	var change switches.Change
	if old, existed := p.before.vlans[p.vlanID]; existed {
		old.Tagged, old.Untagged = slices.Clone(old.Tagged), slices.Clone(old.Untagged)
		change.BeforeVLAN = &old
	}
	if p.vlan != nil {
		vlan := *p.vlan
		vlan.Tagged, vlan.Untagged = slices.Clone(vlan.Tagged), slices.Clone(vlan.Untagged)
		change.AfterVLAN = &vlan
	}
	return change
}

func vlanMember(vlan VLAN, port string) string {
	if slices.Contains(vlan.Untagged, port) {
		return "0"
	}
	if slices.Contains(vlan.Tagged, port) {
		return "1"
	}
	return "2"
}

func (p *Plan) writeForm() (string, url.Values, []string, error) {
	if p.port != nil {
		old := p.before.ports[p.port.Port]
		requiresUntagged := p.port.PVID != old.PVID || p.port.Admission != "Tag-only"
		if requiresUntagged && !slices.Contains(p.before.vlans[p.port.PVID].Untagged, p.port.Port) {
			return "", nil, nil, fmt.Errorf("%w: PVID VLAN must have the port as an untagged member", switches.ErrConflict)
		}
		port, _ := strconv.Atoi(p.port.Port)
		admission, ok := map[string]string{"All": "0", "Tag-only": "1", "Untag-only": "2"}[p.port.Admission]
		if !ok {
			return "", nil, nil, errors.New("unrecognized frame admission setting")
		}
		return portForm, url.Values{
			"ports":                  {strconv.Itoa(port - 1)},
			"pvid":                   {strconv.Itoa(p.port.PVID)},
			"vlan_accept_frame_type": {admission},
		}, []string{p.port.Port}, nil
	}
	old := p.before.vlans[p.vlanID]
	for _, membership := range [][]string{old.Tagged, old.Untagged} {
		for _, port := range membership {
			if strings.HasPrefix(port, "Trunk") {
				return "", nil, nil, fmt.Errorf("%w: cannot rewrite a VLAN with aggregated members", switches.ErrConflict)
			}
		}
	}
	if p.vlan == nil {
		for _, port := range p.before.ports {
			if port.PVID == p.vlanID {
				return "", nil, nil, fmt.Errorf("%w: cannot delete a VLAN in use as a PVID", switches.ErrConflict)
			}
		}
		affected := slices.Concat(old.Tagged, old.Untagged)
		return vlanDeleteForm, url.Values{fmt.Sprintf("remove_%d", p.vlanID): {"on"}}, affected, nil
	}
	form := url.Values{"vid": {strconv.Itoa(p.vlanID)}, "name": {p.vlan.Name}}
	var affected []string
	for port := 1; port <= p.device.profile.ports; port++ {
		label := strconv.Itoa(port)
		before := vlanMember(old, label)
		after := vlanMember(*p.vlan, label)
		form.Set(fmt.Sprintf("vlanPort_%d", port-1), after)
		if before != after {
			if before == "0" && p.before.ports[label].PVID == p.vlanID {
				return "", nil, nil, fmt.Errorf("%w: move port %s's PVID before changing its untagged membership", switches.ErrConflict, label)
			}
			affected = append(affected, label)
		}
	}
	return vlanForm, form, affected, nil
}

func (p *Plan) Check(ctx context.Context) error {
	_, _, err := p.prepare(ctx)
	return err
}

func (p *Plan) prepare(ctx context.Context) (string, url.Values, error) {
	if p.attempted {
		return "", nil, errors.New("write already attempted; read running state and stage a fresh plan")
	}
	if p.before.equal(p.desired()) {
		return "", nil, nil
	}
	path, form, affected, err := p.writeForm()
	if err != nil {
		return "", nil, err
	}
	identity, mac, err := p.device.readSystemInfo(ctx)
	if err != nil {
		return "", nil, err
	}
	profile, err := matchProfile(profiles, p.device.profile.title, identity)
	if err != nil || profile != p.device.profile || p.device.mac == "" || mac != p.device.mac {
		return "", nil, fmt.Errorf("%w: could not verify the original %s identity", switches.ErrConflict, p.device.identity.Model)
	}
	if len(affected) != 0 {
		if err := p.device.checkWritePorts(ctx, affected); err != nil {
			return "", nil, err
		}
	}
	// Read VLAN settings last so changes during the link checks cannot be
	// overwritten by a full-row VLAN form.
	current, err := p.device.snapshot(ctx)
	if err != nil {
		return "", nil, err
	}
	if !p.before.equal(current) {
		return "", nil, fmt.Errorf("%w: stale plan: running VLANs or PVIDs changed; stage a fresh plan", switches.ErrConflict)
	}
	return path, form, nil
}

// Apply sends at most one write, then verifies the entire modeled VLAN/PVID state.
// attempted is true once the request has been attempted, even if readback failed.
func (p *Plan) Apply(ctx context.Context) (attempted bool, err error) {
	if p.before.equal(p.desired()) && !p.attempted {
		return false, nil
	}
	lockDir, err := switches.ApplyLockDir()
	if err != nil {
		return false, err
	}
	return p.apply(ctx, lockDir)
}

func (p *Plan) apply(ctx context.Context, lockDir string) (bool, error) {
	if err := os.MkdirAll(lockDir, 0700); err != nil {
		return false, fmt.Errorf("create apply lock directory: %w", err)
	}
	lockName := "hrui-" + strings.ReplaceAll(p.device.mac, ":", "") + ".lock"
	if p.device.identity.Model == "SL-SWTGW218AS" {
		// Keep coordinating with older switchctl builds on this controller.
		lockName = "sodola-apply.lock"
	}
	lock := flock.New(filepath.Join(lockDir, lockName))
	locked, err := lock.TryLock()
	if err != nil {
		return false, fmt.Errorf("take apply lock: %w", err)
	}
	if !locked {
		return false, fmt.Errorf("%w: another commit is in progress for this switch", switches.ErrConflict)
	}
	defer lock.Unlock()
	path, form, err := p.prepare(ctx)
	if err != nil || path == "" {
		return false, err
	}
	p.attempted = true
	_, postErr := p.device.request(ctx, path, form.Encode())
	actual, readErr := p.device.snapshot(ctx)
	if readErr == nil && actual.equal(p.desired()) {
		if p.port != nil {
			p.verifiedStatus, readErr = p.device.interfaceStatus(ctx, p.port.Port)
			if readErr != nil {
				return true, fmt.Errorf("write unverified: port status readback failed: %w", readErr)
			}
		}
		return true, nil
	}
	if readErr != nil {
		return true, fmt.Errorf("write unverified: readback failed: %w; inspect running state before retrying", readErr)
	}
	if postErr != nil && actual.equal(p.before) {
		return true, fmt.Errorf("write outcome unverified: %w; readback currently matches the baseline; inspect running state before retrying", postErr)
	}
	return true, errors.New("readback did not match the candidate; inspect running state before retrying")
}
