package netgear

import (
	"context"
	"errors"
	"slices"
	"strconv"

	"github.com/cavanaug/switchctl/internal/switches"
)

type lagMemberRow struct{ State *int }

func (d *device) lagMembers(ctx context.Context, slot int) ([]lagMemberRow, error) {
	var group struct {
		Index *int `json:"selLag"`
		Ports []lagMemberRow
	}
	if err := d.get(ctx, "lag_mbr&lagId="+strconv.Itoa(slot), &group); err != nil {
		return nil, err
	}
	if group.Index == nil || *group.Index != slot || len(group.Ports) != d.profile.ports {
		return nil, errors.New("incomplete NETGEAR LAG membership")
	}
	return group.Ports, nil
}

func (d *device) LinkAggregation(ctx context.Context) ([]switches.LAG, error) {
	var reply struct {
		Ports []struct {
			ID     string
			Admin  *int
			Type   *int    `json:"lagType"`
			Active *string `json:"actPort"`
		}
	}
	if err := d.get(ctx, "lag_cfg", &reply); err != nil {
		return nil, err
	}
	if len(reply.Ports) != d.profile.lags {
		return nil, errors.New("incomplete NETGEAR LAG configuration")
	}
	// lag_cfg carries native IDs and the active set. lag_mbr carries a
	// positional bitmap of the configured physical members of each slot.
	labels := d.portLabels[d.profile.ports:]
	slots := make([]switches.LAG, len(labels))
	configured := make(map[string]bool, d.profile.ports)
	for _, row := range reply.Ports {
		slot := slices.Index(labels, row.ID)
		if slot < 0 || slots[slot].ID != "" || !enumValue(row.Admin, 2) || !enumValue(row.Type, 2) || row.Active == nil {
			return nil, errors.New("invalid or duplicate NETGEAR LAG configuration")
		}
		group := switches.LAG{ID: row.ID, Mode: []string{"static", "lacp"}[*row.Type], ActiveMembers: []string{}}
		if *row.Admin == 0 {
			group.Mode = "disabled"
		}
		ports, err := d.lagMembers(ctx, slot)
		if err != nil {
			return nil, err
		}
		active, err := d.membersByName(*row.Active)
		if err != nil {
			return nil, err
		}
		for i, row := range ports {
			port := d.portLabels[i]
			if !enumValue(row.State, 2) || (*row.State == 1 && configured[port]) {
				return nil, errors.New("invalid or overlapping NETGEAR LAG membership")
			}
			if *row.State == 1 {
				configured[port] = true
				group.Members = append(group.Members, port)
			}
			if active[port] && *row.State == 1 {
				group.ActiveMembers = append(group.ActiveMembers, port)
			}
		}
		if len(active) != len(group.ActiveMembers) || (*row.Admin == 0 && len(active) != 0) {
			return nil, errors.New("NETGEAR active LAG members disagree with configured membership")
		}
		slots[slot] = group
	}
	out := make([]switches.LAG, 0, len(slots))
	for _, group := range slots {
		if len(group.Members) != 0 {
			out = append(out, group)
		}
	}
	return out, nil
}
