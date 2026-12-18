package trendnetrest

import (
	"context"
	"errors"
	"slices"
	"strconv"

	"github.com/cavanaug/switchctl/internal/switches"
)

func (d *device) LinkAggregation(ctx context.Context) ([]switches.LAG, error) {
	var reply struct {
		Config struct {
			Groups []struct {
				ID      int     `json:"lagID"`
				Mode    *int    `json:"mode"`
				Members *string `json:"memberPorts"`
				Active  *string `json:"activePorts"`
			} `json:"portTrunkings"`
		} `json:"lagConfs"`
	}
	if err := d.get(ctx, "/api/lag", &reply); err != nil {
		return nil, err
	}
	p := d.profile
	if len(reply.Config.Groups) != p.trunkPorts {
		return nil, errors.New("TRENDnet LAG table is incomplete")
	}
	var groups []switches.LAG
	seen := make([]bool, p.trunkPorts+1)
	configured := p.portSet()
	for _, row := range reply.Config.Groups {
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
		mode := "static"
		if *row.Mode == 2 {
			mode = "lacp"
		}
		groups = append(groups, switches.LAG{
			ID: "t" + strconv.Itoa(row.ID), Mode: mode, Members: p.orderedPorts(members),
			ActiveMembers: p.orderedPorts(active),
		})
	}
	slices.SortFunc(groups, func(a, b switches.LAG) int { return p.portNumber(a.ID) - p.portNumber(b.ID) })
	return groups, nil
}
