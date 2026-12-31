package trendnetrest

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"

	"github.com/cavanaug/lancontrol/internal/switches"
)

type lagGuard struct {
	state   writeState
	uplink  string
	mirrors []nativeLAGMirror
}

func (g lagGuard) equal(other lagGuard) bool {
	return g.uplink == other.uplink && g.state.equalConfig(other.state) && reflect.DeepEqual(g.mirrors, other.mirrors)
}

func (d *device) readLAGGuard(ctx context.Context, lag lagTopology, index int, affected []string) (lagGuard, error) {
	slot := lag.config.Slots[index]
	for i, active := range lag.active {
		if len(active) != 0 {
			return lagGuard{}, fmt.Errorf("%w: TRENDnet LAG %s has active members; the write would resend its slot", switches.ErrConflict, lag.config.Slots[i].ID)
		}
	}
	uplink, err := d.ManagementUplink(ctx)
	if err != nil {
		return lagGuard{}, err
	}
	if uplink == "" || slices.Contains(affected, uplink) {
		return lagGuard{}, fmt.Errorf("%w: TRENDnet management uplink is unknown or affected by the LAG change", switches.ErrConflict)
	}
	mirrors, err := d.checkLAGMirrors(ctx, slot.ID, affected)
	if err != nil {
		return lagGuard{}, err
	}
	state, err := d.readWriteState(ctx)
	if err != nil {
		return lagGuard{}, err
	}
	expectedBlocked := map[string]bool{uplink: true}
	for _, group := range lag.config.Slots {
		for _, id := range group.Members {
			if id == uplink || linkUp(state.ports[id]) {
				return lagGuard{}, fmt.Errorf("%w: TRENDnet port %s belongs to a LAG slot and is up or protected", switches.ErrConflict, id)
			}
			expectedBlocked[id] = true
		}
	}
	if !maps.Equal(expectedBlocked, state.blocked) {
		return lagGuard{}, fmt.Errorf("%w: TRENDnet management and LAG protection views disagree", switches.ErrConflict)
	}
	// Remove the target's own configured members from the blocked set only
	// after every block has been reconciled. The uplink and other groups
	// remain protected; even target members must have down physical links.
	for _, id := range slot.Members {
		delete(state.blocked, id)
	}
	if err := state.checkPorts(affected); err != nil {
		return lagGuard{}, err
	}
	logical, ok := state.ports[slot.ID]
	if !ok || linkUp(logical) || logical.PVID != 1 || !state.vlans[1].static {
		return lagGuard{}, fmt.Errorf("%w: TRENDnet LAG %s lacks a quiescent default-VLAN baseline", switches.ErrConflict, slot.ID)
	}
	if err := state.checkPortMembership(append(slices.Clone(affected), slot.ID)); err != nil {
		return lagGuard{}, err
	}
	for _, id := range affected {
		if state.ports[id].PVID != 1 || !slices.Contains(state.vlans[1].Untagged, id) {
			return lagGuard{}, fmt.Errorf("%w: TRENDnet LAG member %s has a non-default PVID or membership", switches.ErrConflict, id)
		}
	}
	for vid, vlan := range state.vlans {
		for _, id := range affected {
			if slices.Contains(vlan.Tagged, id) || slices.Contains(vlan.forbidden, id) ||
				(vid != 1 && slices.Contains(vlan.Untagged, id)) {
				return lagGuard{}, fmt.Errorf("%w: TRENDnet LAG member %s has a dependency on VLAN %d", switches.ErrConflict, id, vid)
			}
		}
		if slices.Contains(vlan.Tagged, slot.ID) || slices.Contains(vlan.Untagged, slot.ID) || slices.Contains(vlan.forbidden, slot.ID) {
			return lagGuard{}, fmt.Errorf("%w: TRENDnet LAG %s has a dependency on VLAN %d", switches.ErrConflict, slot.ID, vid)
		}
	}
	return lagGuard{state: state, uplink: uplink, mirrors: mirrors}, nil
}

type nativeLAGMirror struct {
	ID          int     `json:"id"`
	Destination *int    `json:"destPort"`
	Enabled     *bool   `json:"sessionState"`
	RX          *string `json:"srcRxPorts"`
	TX          *string `json:"srcTxPorts"`
}

func (d *device) checkLAGMirrors(ctx context.Context, logical string, affected []string) ([]nativeLAGMirror, error) {
	var reply struct {
		Sessions []nativeLAGMirror `json:"mirrorConfs"`
	}
	if err := d.get(ctx, "/api/mirroring", &reply); err != nil {
		return nil, err
	}
	const sessions = 3
	if len(reply.Sessions) != sessions {
		return nil, errors.New("TRENDnet mirror protection table is incomplete")
	}
	rows := make([]nativeLAGMirror, sessions)
	for _, row := range reply.Sessions {
		if row.ID < 1 || row.ID > sessions || rows[row.ID-1].ID != 0 || row.Enabled == nil || row.Destination == nil ||
			row.RX == nil || row.TX == nil || *row.Destination < 0 || *row.Destination > d.profile.physicalPorts ||
			(*row.Enabled && *row.Destination == 0) {
			return nil, errors.New("TRENDnet mirror protection table contains an invalid or duplicate row")
		}
		if slices.Contains(affected, strconv.Itoa(*row.Destination)) {
			return nil, fmt.Errorf("%w: TRENDnet mirror session %d uses an affected LAG member", switches.ErrConflict, row.ID)
		}
		for _, direction := range []string{*row.RX, *row.TX} {
			ids, err := d.profile.vlanMembers(direction, d.profile.portSet())
			if err != nil {
				return nil, err
			}
			for _, id := range ids {
				if id == logical || slices.Contains(affected, id) {
					return nil, fmt.Errorf("%w: TRENDnet mirror session %d uses an affected LAG or member", switches.ErrConflict, row.ID)
				}
			}
		}
		rows[row.ID-1] = row
	}
	return rows, nil
}
