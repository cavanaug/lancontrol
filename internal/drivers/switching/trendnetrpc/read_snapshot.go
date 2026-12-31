package trendnetrpc

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

type physicalView struct {
	ports   map[int]Interface
	bpdu    []switches.BPDUPassthroughPort
	bpduErr error
}

type systemControlView struct {
	mac    string
	macErr error
	web    switches.ManagementWeb
	webErr error
}

type inventoryView struct {
	state   State
	bpdu    []switches.BPDUPassthroughPort
	bpduErr error
}

var (
	inventoryKey     = readsnapshot.NewKey[inventoryView]("rpc-inventory", "switch-state")
	systemControlKey = readsnapshot.NewKey[systemControlView]("rpc-system-control", "switch-state")
	physicalKey      = readsnapshot.NewKey[physicalView]("rpc-physical-ports", "switch-state")
	vlansKey         = readsnapshot.NewKey[map[int]VLAN]("rpc-static-vlans", "switch-state")
	pvidsKey         = readsnapshot.NewKey[map[int]Interface]("rpc-port-vlans", "switch-state")
)

// The RPC client logs out after every native session. Keep only projections on
// the client, never a session or a write guard. All cache requests take c.mu
// first, so a nested table load can reuse a qualified session without waiting
// on another caller that still needs the session lock.
type readSource struct {
	client  *Client
	session *session
}

func useReadSession[T any](ctx context.Context, source readSource, load func(*session) (T, error)) (T, error) {
	if source.session != nil {
		return load(source.session)
	}
	return readQualifiedLocked(ctx, source.client, load)
}

func readTable[T any](ctx context.Context, source readSource, key *readsnapshot.Key[T], load func(*session, context.Context) (T, error)) (T, error) {
	// Without a pinned profile, samples from different authenticated
	// sessions cannot be combined. Do not share draft data with a stricter
	// verification context, either.
	if p := source.client.profile; p == nil || (p.draft && webmgmt.VerifiedOnly(ctx)) {
		ctx = readsnapshot.Bypass(ctx)
	}
	return readsnapshot.Get(ctx, &source.client.reads, key, 0, func(ctx context.Context) (T, error) {
		return useReadSession(ctx, source, func(s *session) (T, error) { return load(s, ctx) })
	})
}

func (r readSource) inventory(ctx context.Context) (inventoryView, error) {
	return readTable(ctx, r, inventoryKey, func(s *session, ctx context.Context) (inventoryView, error) {
		source := readSource{r.client, s}
		vlans, err := readTable(ctx, source, vlansKey, (*session).vlans)
		if err != nil {
			return inventoryView{}, err
		}
		pvids, err := readTable(ctx, source, pvidsKey, (*session).portVLANs)
		if err != nil {
			return inventoryView{}, err
		}
		physical, err := source.physical(ctx)
		if err != nil {
			return inventoryView{}, err
		}
		ports := cloneInterfaces(physical.ports)
		if err := bindPortVLANs(ports, pvids, vlans); err != nil {
			return inventoryView{}, err
		}
		lags, err := s.lags(ctx, nil)
		if err != nil {
			return inventoryView{}, err
		}
		return inventoryView{
			state: State{Model: s.profile.model, Firmware: s.profile.firmware, VLANs: vlans, Interfaces: ports, LAGs: lags},
			bpdu:  physical.bpdu, bpduErr: physical.bpduErr,
		}, nil
	})
}

func (r readSource) physical(ctx context.Context) (physicalView, error) {
	return readTable(ctx, r, physicalKey, func(s *session, ctx context.Context) (physicalView, error) {
		var protection *topologyProtection
		if s.hasMultiGigLayer2() {
			protection = &topologyProtection{copper: s.profile.copper}
		}
		ports, err := s.physicalInterfaces(ctx, protection)
		if err != nil {
			return physicalView{}, err
		}
		view := physicalView{ports: ports}
		if s.stock3284 {
			view.bpdu, view.bpduErr = bpduPorts(State{Interfaces: ports, topology: protection})
		}
		return view, nil
	})
}

func (r readSource) systemControl(ctx context.Context) (systemControlView, error) {
	return readTable(ctx, r, systemControlKey, func(s *session, ctx context.Context) (systemControlView, error) {
		if !s.hasMultiGigLayer2() {
			return systemControlView{}, ErrUnsupportedProfile
		}
		var native struct {
			MAC     json.RawMessage `json:"systemSwitchBaseMacAddress"`
			Timeout json.RawMessage `json:"systemWebAutoTimeoutInterval"`
		}
		if err := s.get(ctx, "sysSystemCtrl", &native); err != nil {
			return systemControlView{}, err
		}
		// Validate each field separately, as the two readers used to do.
		var view systemControlView
		value, err := systemControlText(native.MAC)
		view.macErr = err
		if err == nil {
			view.mac, view.macErr = decodeBaseMAC(value)
		}
		value, err = systemControlText(native.Timeout)
		view.webErr = err
		if err == nil {
			view.web, view.webErr = decodeManagementWebTimeout(value)
		}
		return view, nil
	})
}

func systemControlText(data json.RawMessage) (string, error) {
	var value string
	if len(data) != 0 && json.Unmarshal(data, &value) != nil {
		return "", errors.New("read sysSystemCtrl: unrecognized TRENDnet result fields")
	}
	return value, nil
}

// Close releases the operation snapshots; every native session has already
// logged out on return from its individual request sequence.
func (c *Client) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reads.Invalidate()
	c.http.CloseIdleConnections()
}

func (c *Client) Read(ctx context.Context) (State, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	view, err := (readSource{client: c}).inventory(ctx)
	if err != nil {
		return State{}, err
	}
	state := view.state
	state.VLANs = cloneVLANs(state.VLANs)
	state.Interfaces = cloneInterfaces(state.Interfaces)
	state.LAGs = slices.Clone(state.LAGs)
	for i := range state.LAGs {
		state.LAGs[i].Members = slices.Clone(state.LAGs[i].Members)
		state.LAGs[i].ActiveMembers = slices.Clone(state.LAGs[i].ActiveMembers)
	}
	return state, nil
}

// PhysicalStatus reads the qualified physical interface table without VLAN policy.
func (c *Client) PhysicalStatus(ctx context.Context) (map[int]Interface, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	view, err := (readSource{client: c}).physical(ctx)
	return cloneInterfaces(view.ports), err
}

// StaticVLANs reads the configured membership from dot1qVlanStaticEntry.
func (c *Client) StaticVLANs(ctx context.Context) (map[int]VLAN, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	rows, err := readTable(ctx, readSource{client: c}, vlansKey, (*session).vlans)
	return cloneVLANs(rows), err
}

// PortVLANs reads the native port VLAN policy table independently of inventory.
func (c *Client) PortVLANs(ctx context.Context) (map[int]Interface, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	rows, err := readTable(ctx, readSource{client: c}, pvidsKey, (*session).portVLANs)
	return cloneInterfaces(rows), err
}

func cloneInterfaces(ports map[int]Interface) map[int]Interface { return maps.Clone(ports) }

func cloneVLANs(rows map[int]VLAN) map[int]VLAN {
	vlans := maps.Clone(rows)
	for id, row := range vlans {
		row.Tagged = slices.Clone(row.Tagged)
		row.Untagged = slices.Clone(row.Untagged)
		vlans[id] = row
	}
	return vlans
}
