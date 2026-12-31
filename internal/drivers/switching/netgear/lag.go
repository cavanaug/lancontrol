package netgear

import (
	"context"
	"errors"
	"slices"
	"strconv"

	"github.com/cavanaug/lancontrol/internal/switches"
)

type lagMemberRow struct{ State *int }

type lagConfigRow struct {
	ID          string
	Name        string
	Description *string `json:"descp"`
	Admin       *int
	Type        *int    `json:"lagType"`
	Active      *string `json:"actPort"`
	Link        *int    `json:"lagState"`
}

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

func (d *device) lagConfig(ctx context.Context) ([]lagConfigRow, error) {
	var reply struct{ Ports []lagConfigRow }
	if err := d.get(ctx, "lag_cfg", &reply); err != nil {
		return nil, err
	}
	if len(reply.Ports) != d.profile.lags {
		return nil, errors.New("incomplete NETGEAR LAG configuration")
	}
	labels := d.portLabels[d.profile.ports:]
	slots := make([]lagConfigRow, len(labels))
	for _, row := range reply.Ports {
		slot := slices.Index(labels, row.ID)
		if slot < 0 || slots[slot].ID != "" || !enumValue(row.Admin, 2) || !enumValue(row.Type, 2) || row.Active == nil {
			return nil, errors.New("invalid or duplicate NETGEAR LAG configuration")
		}
		slots[slot] = row
	}
	return slots, nil
}

func (d *device) InterfaceDescriptions(ctx context.Context) ([]switches.PortStatus, error) {
	ports, err := d.PortStatus(ctx)
	if err != nil {
		return nil, err
	}
	slots, err := d.lagConfig(ctx)
	if err != nil {
		return nil, err
	}
	for _, row := range slots {
		status := switches.PortStatus{
			Port: row.ID, Description: row.Description, Admin: []string{"Disabled", "Enabled"}[*row.Admin],
		}
		if enumValue(row.Link, 2) {
			status.LinkUp = new(*row.Link == 1)
		}
		ports = append(ports, status)
	}
	return ports, nil
}

func (d *device) LinkAggregation(ctx context.Context) ([]switches.LAG, error) {
	slots, err := d.lagConfig(ctx)
	if err != nil {
		return nil, err
	}
	// lag_mbr carries a positional bitmap of the configured members per slot.
	out := make([]switches.LAG, 0, len(slots))
	configured := make(map[string]bool, d.profile.ports)
	for slot, row := range slots {
		group := switches.LAG{ID: row.ID, Name: row.Name, Mode: []string{"static", "lacp"}[*row.Type], ActiveMembers: []string{}}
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
		if len(group.Members) != 0 {
			out = append(out, group)
		}
	}
	return out, nil
}
