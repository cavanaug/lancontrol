package trendnetrest

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
)

type nativeLAGSlot struct {
	ID      int     `json:"lagID"`
	Mode    *int    `json:"mode"`
	Members *string `json:"memberPorts"`
	Active  *string `json:"activePorts"`
}

func (d *device) readLAGResponse(ctx context.Context) (json.RawMessage, error) {
	var reply struct {
		Config json.RawMessage `json:"lagConfs"`
	}
	err := d.get(ctx, topologyLAGPath, &reply)
	return reply.Config, err
}

func decodeLAGResponse(data json.RawMessage, target any) error {
	if len(data) != 0 && json.Unmarshal(data, target) != nil {
		return errors.New("TRENDnet /api/lag returned an invalid response payload")
	}
	return nil
}

type lagView struct {
	groups    []switches.LAG
	groupsErr error
	config    switches.LinkAggregationConfig
	configErr error
}

var lagViewKey = readsnapshot.NewKey[lagView]("rest-lag-table", "switch-state")

func (d *device) readLAGView(ctx context.Context) (lagView, error) {
	return readsnapshot.Get(ctx, &d.reads, lagViewKey, 0, func(ctx context.Context) (lagView, error) {
		native, err := d.readLAGResponse(ctx)
		if err != nil {
			return lagView{}, err
		}
		var view lagView
		var membership struct {
			Slots []nativeLAGSlot `json:"portTrunkings"`
		}
		// Validate the independent projections against the same response;
		// optional LACP metadata must not gate ordinary membership reads.
		view.groupsErr = decodeLAGResponse(native, &membership)
		if view.groupsErr == nil {
			view.groups, view.groupsErr = d.decodeLAGs(membership.Slots)
		}
		if d.hasStockLayer2Reads() {
			state, err := d.decodeLAGTopology(native)
			view.config, view.configErr = state.config, err
		}
		return view, nil
	})
}

func (d *device) LinkAggregation(ctx context.Context) ([]switches.LAG, error) {
	view, err := d.readLAGView(ctx)
	if err != nil {
		return nil, err
	}
	if view.groupsErr != nil {
		return nil, view.groupsErr
	}
	groups := slices.Clone(view.groups)
	for i := range groups {
		groups[i].Members = slices.Clone(groups[i].Members)
		groups[i].ActiveMembers = slices.Clone(groups[i].ActiveMembers)
	}
	return groups, nil
}

// Mutation guards must not reuse or populate a display snapshot.
func (d *device) readLiveLAGMembership(ctx context.Context) ([]switches.LAG, error) {
	return d.LinkAggregation(readsnapshot.Bypass(ctx))
}

func (d *device) decodeLAGs(slots []nativeLAGSlot) ([]switches.LAG, error) {
	p := d.profile
	if len(slots) != p.trunkPorts {
		return nil, errors.New("TRENDnet LAG table is incomplete")
	}
	var groups []switches.LAG
	seen := make([]bool, p.trunkPorts+1)
	configured := p.portSet()
	for _, row := range slots {
		if row.ID < 1 || row.ID > p.trunkPorts || seen[row.ID] || row.Mode == nil || row.Members == nil ||
			row.Active == nil || *row.Mode < 0 || *row.Mode > 2 {
			return nil, errors.New("TRENDnet LAG table contains an invalid or duplicate slot")
		}
		seen[row.ID] = true
		if *row.Mode == 0 {
			if *row.Members != "" || *row.Active != "" {
				return nil, errors.New("TRENDnet disabled LAG unexpectedly reports members")
			}
			continue
		}
		members, err := p.vlanMembers(*row.Members, p.portSet())
		if err != nil || len(members) < 2 || len(members) > 8 {
			return nil, errors.New("TRENDnet LAG has invalid configured membership")
		}
		for _, member := range members {
			number := p.portNumber(member)
			if number > p.physicalPorts || configured[number] {
				return nil, errors.New("TRENDnet LAG has a nonphysical or overlapping member")
			}
			configured[number] = true
		}
		active, err := p.vlanMembers(*row.Active, p.portSet())
		if err != nil {
			return nil, errors.New("TRENDnet LAG has invalid active membership")
		}
		for _, member := range active {
			if !slices.Contains(members, member) {
				return nil, errors.New("TRENDnet LAG has an active port outside its membership")
			}
		}
		group := switches.LAG{
			ID: "t" + strconv.Itoa(row.ID), Mode: string(switches.LAGModeStatic),
			Members: p.orderedPorts(members), ActiveMembers: p.orderedPorts(active),
		}
		if *row.Mode == 2 {
			group.Mode = string(switches.LAGModeLACP)
			if d.hasStockLayer2Reads() {
				// The stock UI's single LACP mode initiates negotiation.
				group.ChannelGroup = row.ID
				group.LACPRole = switches.LACPRoleActive
			}
		}
		groups = append(groups, group)
	}
	slices.SortFunc(groups, func(a, b switches.LAG) int { return p.portNumber(a.ID) - p.portNumber(b.ID) })
	return groups, nil
}
