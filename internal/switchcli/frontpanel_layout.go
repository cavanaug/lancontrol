package switchcli

import (
	"cmp"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/firmware"
	"github.com/cavanaug/lancontrol/internal/switches"
)

type panelJack struct {
	id, label string
	poe       panelPoEBand
	poeGlyph  string
	poeValue  *string // Non-nil in the PoE view, including for non-PoE jacks.
	sfp       bool
	latchDown bool // Lower-row orientation for the latch and VLAN tail.
	untagged  string
	tagged    []int
	lagID     *string // Non-nil even for blank jacks in the LAG view.
}

func (jack panelJack) faceWidth() int {
	if jack.poeValue != nil {
		return max(panelJackWidth, len(*jack.poeValue)+2)
	}
	if jack.lagID != nil {
		return max(panelJackWidth, len(*jack.lagID)+2)
	}
	return panelJackWidth
}

func panelLinkArrow(status switches.PortStatus, fallback string) string {
	if status.Description != nil {
		label, _ := switches.SplitLAGMemberDescription(*status.Description)
		description := strings.ToLower(label)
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
	return fallback
}

func panelSFPModule(status switches.PortStatus) switches.SFPModule {
	if status.SFPModule != switches.SFPModuleUnknown || status.Description == nil {
		return status.SFPModule
	}
	module := switches.SFPModuleUnknown
	label, _ := switches.SplitLAGMemberDescription(*status.Description)
	for _, word := range strings.Fields(strings.ToLower(label)) {
		var hint switches.SFPModule
		switch word {
		case "sfp-rj45":
			hint = switches.SFPModuleRJ45
		case "sfp-lc":
			hint = switches.SFPModuleFiber
		case "sfp-dac":
			hint = switches.SFPModuleDAC
		default:
			continue
		}
		if module != switches.SFPModuleUnknown && module != hint {
			return switches.SFPModuleUnknown
		}
		module = hint
	}
	return module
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
				label := n
				if !bank.LabelUnpadded {
					label = panelPortLabel(n)
				}
				jack := panelJack{
					id:        layout.IDPrefix + n,
					label:     bank.LabelPrefix + label + bank.LabelSuffix,
					sfp:       bank.SFP,
					latchDown: row == 1,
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
	slices.SortFunc(keys, comparePanelIDs)
	columns = nil
	for _, id := range keys {
		jack := panelJack{id: id, label: panelPortLabel(id), sfp: ports[id].SFPModule != switches.SFPModuleUnknown}
		columns = append(columns, panelColumn{jacks: [2]panelJack{jack}})
	}
	return columns, firmware.FrontPanelLayout{}
}

func comparePanelIDs(a, b string) int {
	ap, an := panelPortNumber(a)
	bp, bn := panelPortNumber(b)
	return cmp.Or(cmp.Compare(ap, bp), cmp.Compare(an, bn), cmp.Compare(a, b))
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
