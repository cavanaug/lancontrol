package trendnetrest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/switchctl/internal/switches"
)

func (d *device) readWriteState(ctx context.Context) (writeState, error) {
	rows, err := d.nativeVLANs(ctx)
	if err != nil {
		return writeState{}, err
	}
	p := d.profile
	vlans, err := p.decodeVLANs(rows)
	if err != nil {
		return writeState{}, err
	}
	var advanced struct {
		VLANs []struct {
			ID     int    `json:"vlanID"`
			Status string `json:"vlanStatus"`
		} `json:"vlanAdvancedConfs"`
	}
	if err := d.get(ctx, "/api/vlans/advanced", &advanced); err != nil {
		return writeState{}, err
	}
	if len(advanced.VLANs) != len(rows) {
		return writeState{}, errors.New("TRENDnet VLAN views disagree")
	}
	status := make(map[int]string, len(rows))
	for _, row := range advanced.VLANs {
		if status[row.ID] != "" || row.Status == "" {
			return writeState{}, errors.New("TRENDnet advanced VLAN view is incomplete or ambiguous")
		}
		status[row.ID] = row.Status
	}
	state := writeState{profile: p, vlans: make(map[int]writeVLAN, len(vlans))}
	for _, row := range rows {
		if row.Advertise == nil || status[row.ID] == "" {
			return writeState{}, errors.New("TRENDnet VLAN write metadata is missing")
		}
		forbidden, err := p.vlanMembers(*row.Forbidden, p.portSet())
		if err != nil {
			return writeState{}, err
		}
		state.vlans[row.ID] = writeVLAN{advertise: *row.Advertise, forbidden: p.orderedPorts(forbidden), static: status[row.ID] == "Static"}
	}
	for _, row := range vlans {
		entry := state.vlans[row.ID]
		row.Tagged, row.Untagged = p.orderedPorts(row.Tagged), p.orderedPorts(row.Untagged)
		entry.VLAN = row
		state.vlans[row.ID] = entry
	}

	state.protected, state.blocked, err = d.readWriteProtection(ctx)
	if err != nil {
		return writeState{}, err
	}
	// Read link and port configuration last, after the slower protection probes.
	ports, err := d.nativePorts(ctx)
	if err != nil {
		return writeState{}, err
	}
	if _, err := p.decodePorts(ports); err != nil {
		return writeState{}, err
	}
	state.ports = make(map[string]nativePort, len(ports))
	for _, row := range ports {
		if p.portNumber(row.ID) <= p.physicalPorts {
			if _, ok := state.vlans[row.PVID]; !ok || row.Ingress == nil || row.Isolation == nil ||
				row.Priority == nil || *row.Priority < 0 || *row.Priority > 7 || row.MTU == nil ||
				row.SecurityMax == nil || row.Tagged == nil || row.Untagged == nil {
				return writeState{}, fmt.Errorf("TRENDnet port %s lacks verified configuration fields", row.ID)
			}
		}
		state.ports[row.ID] = row
	}
	if p.draft {
		for id := range state.ports {
			if p.portNumber(id) <= p.physicalPorts {
				if err := state.checkMembershipViews(id); err != nil {
					return writeState{}, err
				}
			}
		}
	}
	return state, nil
}

type vlanBinding struct {
	ID int `json:"vlanID"`
}

func (d *device) readWriteProtection(ctx context.Context) (map[int]bool, map[string]bool, error) {
	p := d.profile
	var mgmt struct {
		Interface struct {
			ID     int     `json:"vlanID"`
			Uplink *string `json:"uplinkPort"`
		} `json:"mgmtInterface"`
	}
	var ipv4 struct {
		Interfaces []vlanBinding `json:"networkConfs"`
	}
	var ipv6 struct {
		Interfaces []vlanBinding `json:"networkIntfIPv6"`
	}
	var mgmtIPv6 struct {
		Interface struct {
			Addresses []vlanBinding `json:"mgmtIPv6Addr"`
		} `json:"mgmtIntfIPv6"`
	}
	var voice struct {
		Settings struct {
			Mode string `json:"voiceVlanState"`
			ID   int    `json:"voiceVlanID"`
		} `json:"voiceVlanConfs"`
	}
	var lag struct {
		Settings struct {
			Groups []struct {
				ID      int     `json:"lagID"`
				Members *string `json:"memberPorts"`
				Active  *string `json:"activePorts"`
			} `json:"portTrunkings"`
		} `json:"lagConfs"`
	}
	for _, read := range []struct {
		path string
		out  any
	}{
		{managementIPv4Path, &mgmt},
		{"/api/system/settings/network", &ipv4},
		{"/api/system/settings/network/ipv6", &ipv6},
		{"/api/system/settings/mgmtinterface/ipv6/advanced", &mgmtIPv6},
		{"/api/voicevlan", &voice},
		{"/api/lag", &lag},
	} {
		if err := d.get(ctx, read.path, read.out); err != nil {
			return nil, nil, err
		}
	}
	if !validVLAN(mgmt.Interface.ID) || mgmt.Interface.Uplink == nil || ipv4.Interfaces == nil || ipv6.Interfaces == nil ||
		mgmtIPv6.Interface.Addresses == nil || voice.Settings.Mode == "" || len(lag.Settings.Groups) != p.trunkPorts {
		return nil, nil, errors.New("TRENDnet VLAN protection metadata is incomplete")
	}
	protected := map[int]bool{1: true, mgmt.Interface.ID: true}
	for _, group := range [][]vlanBinding{ipv4.Interfaces, ipv6.Interfaces, mgmtIPv6.Interface.Addresses} {
		for _, binding := range group {
			if !validVLAN(binding.ID) {
				return nil, nil, errors.New("TRENDnet returned an invalid routed VLAN")
			}
			protected[binding.ID] = true
		}
	}
	if voice.Settings.Mode != "Disabled" || voice.Settings.ID != 0 {
		if !validVLAN(voice.Settings.ID) {
			return nil, nil, errors.New("TRENDnet returned an invalid voice VLAN")
		}
		protected[voice.Settings.ID] = true
	}
	blocked := make(map[string]bool)
	if p.portNumber(*mgmt.Interface.Uplink) == 0 {
		return nil, nil, errors.New("TRENDnet returned an unknown management uplink")
	}
	blocked[*mgmt.Interface.Uplink] = true
	seen := make(map[int]bool)
	for _, group := range lag.Settings.Groups {
		if group.ID < 1 || group.ID > p.trunkPorts || seen[group.ID] || group.Members == nil || group.Active == nil {
			return nil, nil, errors.New("TRENDnet aggregation metadata is incomplete")
		}
		seen[group.ID] = true
		for _, members := range []string{*group.Members, *group.Active} {
			ports, err := p.vlanMembers(members, p.portSet())
			if err != nil {
				return nil, nil, err
			}
			for _, id := range ports {
				if p.portNumber(id) > p.physicalPorts {
					return nil, nil, errors.New("TRENDnet aggregation contains an invalid member")
				}
				blocked[id] = true
			}
		}
	}
	if p.draft {
		var reply struct {
			Config struct {
				Enabled *bool `json:"gvrpState"`
			} `json:"gvrpConfs"`
		}
		if err := d.get(ctx, "/api/gvrp", &reply); err != nil {
			return nil, nil, err
		}
		if reply.Config.Enabled == nil || *reply.Config.Enabled {
			return nil, nil, fmt.Errorf("%w: TRENDnet GVRP must be confirmed disabled", switches.ErrConflict)
		}
	}
	if p.vtp {
		var reply struct {
			Config struct {
				Enabled *bool `json:"vtpState"`
			} `json:"vtpConfs"`
		}
		if err := d.get(ctx, "/api/vlans/vtp", &reply); err != nil {
			return nil, nil, err
		}
		if reply.Config.Enabled == nil || *reply.Config.Enabled {
			return nil, nil, fmt.Errorf("%w: TRENDnet VLAN trunking protocol must be confirmed disabled", switches.ErrConflict)
		}
	}
	return protected, blocked, nil
}

func (p portLayout) orderedPorts(ports []string) []string {
	slices.SortFunc(ports, func(a, b string) int { return p.portNumber(a) - p.portNumber(b) })
	return ports
}

func (s writeState) checkPortMembership(ports []string) error {
	for _, id := range ports {
		if err := s.checkMembershipViews(id); err != nil {
			return err
		}
	}
	return nil
}

func (s writeState) checkMembershipViews(id string) error {
	row := s.ports[id]
	var tagged, untagged []int
	for vid, vlan := range s.vlans {
		if slices.Contains(vlan.Tagged, id) {
			tagged = append(tagged, vid)
		}
		if slices.Contains(vlan.Untagged, id) {
			untagged = append(untagged, vid)
		}
	}
	for _, want := range []struct {
		ids []int
		raw *string
	}{{tagged, row.Tagged}, {untagged, row.Untagged}} {
		if want.raw == nil {
			return errors.New("TRENDnet port VLAN membership is incomplete")
		}
		got, ok := portVLANIDs(*want.raw)
		slices.Sort(want.ids)
		if !ok || !slices.Equal(want.ids, got) {
			return fmt.Errorf("%w: TRENDnet port %s VLAN views disagree", switches.ErrConflict, id)
		}
	}
	return nil
}

func portVLANIDs(list string) ([]int, bool) {
	if list == "" {
		return nil, true
	}
	var vids []int
	var seen [4095]bool
	for _, part := range strings.Split(list, ",") {
		first, last, ranged := strings.Cut(part, "-")
		a, err := strconv.Atoi(first)
		if err != nil || !validVLAN(a) {
			return nil, false
		}
		b := a
		if ranged {
			b, err = strconv.Atoi(last)
			if err != nil || !validVLAN(b) || b < a {
				return nil, false
			}
		}
		for i := a; i <= b; i++ {
			if seen[i] {
				return nil, false
			}
			seen[i] = true
			vids = append(vids, i)
		}
	}
	slices.Sort(vids)
	return vids, true
}
