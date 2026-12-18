package netgearhtml

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/cavanaug/switchctl/internal/switches"
)

const (
	lagConfigurationPath = "/lagConfiguration.html"
	lagMembersPath       = "/switching/lag/trunk_cfg.html"
)

func (d *device) LinkAggregation(ctx context.Context) ([]switches.LAG, error) {
	page, err := d.page(ctx, lagConfigurationPath, loginPath, nil)
	if err != nil {
		return nil, err
	}
	// The stock XUI has a second, read-only table with the same HTML ID
	// under aid 3_1. Only the 1_1 table supplies the selectable LAG IDs.
	table := page.Find(`table#tbl1[aid="1_1"]`)
	rows := table.ChildrenFiltered("tbody, thead").ChildrenFiltered("tr")
	if table.Length() != 1 || strings.TrimSpace(rows.First().ChildrenFiltered(`[id="1_1_3"]`).Text()) != "LAG ID" {
		return nil, errors.New("NETGEAR LAG configuration table is missing")
	}
	slots := make([]switches.LAG, logicalPorts)
	for i, row := range rows.Slice(1, rows.Length()).EachIter() {
		if i == 0 && row.Is(`tr[id="g_1_1"]`) {
			continue
		}
		fields, err := tableFields(row, "1_1_", "3", "9", "10")
		if err != nil {
			return nil, err
		}
		id := interfaceNumber(fields[0])
		if id <= physicalPorts || slots[id-physicalPorts-1].ID != "" {
			return nil, errors.New("NETGEAR returned an invalid or duplicate LAG ID")
		}
		var mode string
		switch fields[1] {
		case "Static", "Enable":
			mode = "static"
		case "LACP", "Disable":
			mode = "lacp"
		default:
			return nil, errors.New("NETGEAR returned an unrecognized LAG mode")
		}
		active, err := lagPortList(fields[2])
		if err != nil {
			return nil, err
		}
		slots[id-physicalPorts-1] = switches.LAG{ID: fields[0], Mode: mode, ActiveMembers: active}
	}

	groups := make([]switches.LAG, 0, logicalPorts)
	assigned := make(map[string]bool)
	for i, group := range slots {
		if group.ID == "" {
			return nil, errors.New("NETGEAR LAG configuration table is incomplete")
		}
		members, err := d.lagMembers(ctx, i+1, group.ID)
		if err != nil {
			return nil, err
		}
		for _, member := range members {
			if assigned[member] {
				return nil, fmt.Errorf("NETGEAR port %s belongs to multiple LAGs", member)
			}
			assigned[member] = true
		}
		for _, active := range group.ActiveMembers {
			if !slices.Contains(members, active) {
				return nil, fmt.Errorf("NETGEAR LAG %s reports an active port outside its membership", group.ID)
			}
		}
		if len(members) != 0 {
			group.Members = members
			groups = append(groups, group)
		}
	}
	return groups, nil
}

func (d *device) lagMembers(ctx context.Context, number int, id string) ([]string, error) {
	// The LAG Name link in /scripts/NetGearAppJS.js opens this view with
	// the numeric part of the authenticated LAG ID as the p selector.
	slot := strconv.Itoa(number)
	page, err := d.page(ctx, lagMembersPath+"?p="+slot, lagConfigurationPath, nil)
	if err != nil {
		return nil, err
	}
	form := page.Find(`form`)
	selected := form.Find(`select[aid="lag"][name="lag"] > option[selected]`)
	label := strings.TrimSpace(selected.Text())
	field := form.Find(`input[type=hidden][id="hiddenPortMem"][name="hiddenPortMem"]`)
	value, ok := field.Attr("value")
	if form.Length() != 1 || selected.Length() != 1 || label != "LAG "+slot && label != id ||
		field.Length() != 1 || !ok {
		return nil, fmt.Errorf("NETGEAR did not return the requested LAG membership view for %s", id)
	}
	return lagPortList(value)
}

func lagPortList(value string) ([]string, error) {
	value = strings.TrimSpace(value)
	if value == "None" {
		value = ""
	}
	ports := strings.FieldsFunc(value, func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
	slices.SortFunc(ports, func(a, b string) int { return interfaceNumber(a) - interfaceNumber(b) })
	if len(ports) > 8 {
		return nil, errors.New("NETGEAR LAG has too many members")
	}
	for i, port := range ports {
		number := interfaceNumber(port)
		if number == 0 || number > physicalPorts || i > 0 && port == ports[i-1] {
			return nil, errors.New("NETGEAR LAG contains an invalid or duplicate physical port")
		}
	}
	if len(ports) == 0 {
		return []string{}, nil
	}
	return ports, nil
}
