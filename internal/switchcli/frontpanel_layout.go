package switchcli

import (
	"cmp"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/switchctl/internal/firmware"
	"github.com/cavanaug/switchctl/internal/switches"
)

type panelJack struct {
	id, label string
	sfp       bool
	latchDown bool
	untagged  string
}

func panelLinkArrow(status switches.PortStatus, managementUplink bool) string {
	if status.Description != nil {
		description := strings.ToLower(*status.Description)
		uplink := strings.Contains(description, "uplink")
		downlink := strings.Contains(description, "downlink")
		switch {
		case uplink && downlink:
			return ""
		case uplink:
			return panelUplink
		case downlink:
			return panelDownlink
		}
	}
	if managementUplink {
		return panelUplink
	}
	return ""
}

type panelColumn struct {
	jacks [2]panelJack // Upper and lower sockets; an empty ID is a blank position.
	gap   bool
}

func panelTemplate(id switches.Identity) firmware.FrontPanelLayout {
	return firmware.FrontPanel(id.Brand, id.Model)
}

func panelColumns(id switches.Identity, ports map[string]switches.PortStatus, mayIncludeLogicalPorts bool) ([]panelColumn, firmware.FrontPanelLayout) {
	layout := panelTemplate(id)
	var columns []panelColumn
	matched := 0
	if leading := layout.LeadingJack; leading != nil {
		columns = append(columns, panelColumn{jacks: [2]panelJack{{id: leading.ID, label: leading.Label}}})
		if _, ok := ports[leading.ID]; ok {
			matched++
		}
	}
	for bankIndex, bank := range layout.Banks {
		firstRow, endRow := 0, 1
		switch bank.Rows {
		case "lower":
			firstRow, endRow = 1, 2
		case "stacked":
			endRow = 2
		}
		for i := bank.First; i <= bank.Last; {
			column := panelColumn{gap: bankIndex > 0 && i == bank.First}
			for row := firstRow; row < endRow && i <= bank.Last; row++ {
				n := strconv.Itoa(i)
				jack := panelJack{
					id:        layout.IDPrefix + n,
					label:     bank.LabelPrefix + panelPortLabel(n) + bank.LabelSuffix,
					sfp:       bank.SFP,
					latchDown: bank.Rows == "stacked" && row == 1 && !bank.SFP,
				}
				column.jacks[row] = jack
				if _, ok := ports[jack.id]; ok {
					matched++
				}
				i++
			}
			columns = append(columns, column)
		}
	}
	// VLAN inventory may list logical interfaces alongside physical jacks.
	if len(layout.Banks) != 0 && (len(ports) == 0 || matched > 0 && (matched == len(ports) || mayIncludeLogicalPorts)) {
		return columns, layout
	}

	keys := make([]string, 0, len(ports))
	for id := range ports {
		keys = append(keys, id)
	}
	slices.SortFunc(keys, func(a, b string) int {
		ap, an := panelPortNumber(a)
		bp, bn := panelPortNumber(b)
		return cmp.Or(cmp.Compare(ap, bp), cmp.Compare(an, bn), cmp.Compare(a, b))
	})
	columns = nil
	for _, id := range keys {
		jack := panelJack{id: id, label: panelPortLabel(id), sfp: ports[id].SFPModule != switches.SFPModuleUnknown}
		columns = append(columns, panelColumn{jacks: [2]panelJack{jack}})
	}
	return columns, firmware.FrontPanelLayout{}
}

func panelPortLabel(id string) string {
	prefix, number := panelPortNumber(id)
	if number > 0 && len(id)-len(prefix) == 1 {
		return prefix + "0" + id[len(prefix):]
	}
	return id
}

func panelPortNumber(id string) (string, int) {
	i := len(id)
	for i > 0 && id[i-1] >= '0' && id[i-1] <= '9' {
		i--
	}
	number, _ := strconv.Atoi(id[i:])
	return id[:i], number
}
