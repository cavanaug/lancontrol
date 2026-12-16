package main

import (
	"cmp"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/switchctl/internal/switches"
)

type panelJack struct {
	id, label string
	sfp       bool
	uplink    bool
	latchDown bool
	untagged  string
}

func (j panelJack) linkArrows(status switches.PortStatus) string {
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
	if j.uplink {
		return panelUplink
	}
	return ""
}

type panelColumn struct {
	jacks [2]panelJack // Upper and lower sockets; an empty ID is a blank position.
	gap   bool
}

type panelBank struct {
	first, last int
	sfpSuffix   string // "-" denotes an SFP cage without a printed suffix.
	stacked     bool   // Consecutive ports occupy the upper and lower sockets.
	lower       bool   // A single-row bank aligned with the lower sockets.
}

type panelLayout struct {
	idPrefix string
	banks    []panelBank
	rates    []int
	splitAt  int // Physical column boundary for a narrow 48-port panel.
}

func panelTemplate(id switches.Identity) panelLayout {
	const sfp = "-"
	gigabit := []int{10, 100, 1000}
	multiGig := []int{10, 100, 1000, 2500, 10000}
	copper := func(first, last int) panelBank { return panelBank{first: first, last: last} }
	stacked := func(first, last int) panelBank { return panelBank{first: first, last: last, stacked: true} }
	if flintRearPanel(id) {
		return panelLayout{idPrefix: "lan", banks: []panelBank{copper(1, 1), copper(2, 3), copper(4, 5)}, rates: []int{10, 100, 1000, 2500}}
	}
	// Match qualified identities. Sources and drawing references are in docs/front-panel.md.
	switch strings.ToUpper(id.Brand + " " + id.Model) {
	case "NETGEAR GS308T":
		if id.Firmware == "1.0.5.12" && id.Boot == "1.0.0.1" {
			return panelLayout{idPrefix: "g", banks: []panelBank{copper(1, 4), copper(5, 8)}, rates: gigabit}
		}
	case "NETGEAR GS324T":
		if id.Firmware == "1.0.0.43" && id.Boot == "B1.0.0.5" {
			return panelLayout{idPrefix: "g", banks: []panelBank{stacked(1, 12), stacked(13, 24),
				{first: 25, last: 26, sfpSuffix: "F", lower: true}}, rates: gigabit}
		}
	case "TP-LINK TL-SG108E":
		if id.Hardware == "4.0" {
			return panelLayout{banks: []panelBank{copper(1, 8)}, rates: gigabit}
		}
	case "SODOLA SL-SWTGW218AS":
		if strings.EqualFold(id.Hardware, "v1.1") {
			return panelLayout{banks: []panelBank{copper(1, 8), {first: 9, last: 9, sfpSuffix: sfp}}, rates: multiGig}
		}
	case "TRENDNET TEG-3102WS", "TRENDNET TPE-3102WS":
		if strings.EqualFold(id.Hardware, "v1.0R") {
			return panelLayout{banks: []panelBank{copper(1, 4), copper(5, 8), {first: 9, last: 10, sfpSuffix: sfp}}, rates: []int{100, 1000, 2500, 10000}}
		}
	case "TRENDNET TEG-3284WS":
		if id.Firmware == "1.00.003" {
			return panelLayout{banks: []panelBank{stacked(1, 8), stacked(9, 16), stacked(17, 24),
				{first: 25, last: 28, sfpSuffix: sfp, stacked: true}}, rates: multiGig}
		}
	case "TRENDNET TEG-3182WS":
		if id.Firmware == "1.00.003" && strings.EqualFold(id.Hardware, "v1.0R") {
			return panelLayout{banks: []panelBank{stacked(1, 8), stacked(9, 16),
				{first: 17, last: 18, sfpSuffix: sfp, stacked: true}}, rates: multiGig}
		}
	case "TRENDNET TEG-3524S", "TRENDNET TPE-3524S", "TRENDNET TPE-3524SF":
		if strings.EqualFold(id.Hardware, "v1.0R") {
			return panelLayout{banks: []panelBank{stacked(1, 12), stacked(13, 24), stacked(25, 36), stacked(37, 48),
				{first: 49, last: 52, sfpSuffix: sfp, stacked: true}}, rates: []int{10, 100, 1000, 10000}, splitAt: 12}
		}
	case "TRENDNET TEG-7124WS":
		if strings.EqualFold(id.Hardware, "v2.0R") || (id.Hardware == "v2.00.04" && id.Firmware == "v2.00.05") {
			return panelLayout{banks: []panelBank{copper(1, 8), {first: 9, last: 12, sfpSuffix: sfp}}, rates: []int{1000, 2500, 10000}}
		}
	case "TRENDNET TEG-S80ES":
		if strings.EqualFold(id.Hardware, "v1.0R") {
			return panelLayout{banks: []panelBank{copper(1, 4), copper(5, 8)}, rates: gigabit}
		}
	case "TRENDNET TEG-S50ES":
		if strings.EqualFold(id.Hardware, "v1.0R") {
			return panelLayout{banks: []panelBank{copper(1, 5)}, rates: gigabit}
		}
	}
	return panelLayout{}
}

func flintRearPanel(id switches.Identity) bool {
	return id.Brand == "OpenWrt" && id.Hardware == "glinet,gl-mt6000"
}

func panelColumns(id switches.Identity, ports map[string]switches.PortStatus, mayIncludeLogicalPorts bool) ([]panelColumn, panelLayout) {
	layout := panelTemplate(id)
	var columns []panelColumn
	matched := 0
	flint := flintRearPanel(id)
	if flint {
		// The dedicated WAN socket is directly attached to the CPU. The
		// DSA inventory may only cover LAN jacks; keep WAN as unreported.
		columns = append(columns, panelColumn{jacks: [2]panelJack{{id: "eth1", label: "WAN"}}})
		if _, ok := ports["eth1"]; ok {
			matched++
		}
	}
	for _, bank := range layout.banks {
		firstRow, endRow := 0, 1
		if bank.lower {
			firstRow, endRow = 1, 2
		} else if bank.stacked {
			endRow = 2
		}
		for i := bank.first; i <= bank.last; {
			column := panelColumn{gap: i == bank.first && len(columns) != 0 && !(flint && i == 1)}
			for row := firstRow; row < endRow && i <= bank.last; row++ {
				n := strconv.Itoa(i)
				jack := panelJack{
					id: layout.idPrefix + n, label: panelPortLabel(n), sfp: bank.sfpSuffix != "",
					latchDown: bank.stacked && row == 1 && bank.sfpSuffix == "",
				}
				if bank.sfpSuffix != "-" {
					jack.label += bank.sfpSuffix
				}
				if flint {
					jack.label = "LAN" + jack.label
					if i == 1 {
						jack.label = "WAN/" + jack.label
					}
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
	if len(layout.banks) != 0 && (len(ports) == 0 || matched > 0 && (matched == len(ports) || mayIncludeLogicalPorts)) {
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
	return columns, panelLayout{}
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
