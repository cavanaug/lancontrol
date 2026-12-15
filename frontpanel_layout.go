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
	fiber     bool
	tabUp     bool
	uplink    bool
}

func (j panelJack) isUplink(status switches.PortStatus) bool {
	return j.uplink || status.Description != nil && strings.EqualFold(strings.TrimSpace(*status.Description), "uplink")
}

type panelColumn struct {
	jacks [2]panelJack
	gap   bool
}

type panelBank struct {
	first, last int
	twoRows     bool
	bottomOnly  bool
	fiber       string // Printed suffix. "-" denotes a fiber cage without a suffix.
}

type panelLayout struct {
	idPrefix string
	banks    []panelBank
	rates    []int
}

func panelTemplate(id switches.Identity) panelLayout {
	const sfp = "-"
	gigabit := []int{10, 100, 1000}
	multiGig := []int{10, 100, 1000, 2500, 10000}
	single := func(first, last int) panelBank { return panelBank{first: first, last: last} }
	stack := func(first, last int) panelBank {
		return panelBank{first: first, last: last, twoRows: true}
	}
	if flintRearPanel(id) {
		return panelLayout{"lan", []panelBank{single(1, 1), single(2, 3), single(4, 5)}, []int{10, 100, 1000, 2500}}
	}
	// Match qualified identities. Sources and drawing references are in docs/front-panel.md.
	switch strings.ToUpper(id.Brand + " " + id.Model) {
	case "NETGEAR GS308T":
		if id.Firmware == "1.0.5.12" && id.Boot == "1.0.0.1" {
			return panelLayout{"g", []panelBank{single(1, 4), single(5, 8)}, gigabit}
		}
	case "NETGEAR GS324T":
		if id.Firmware == "1.0.0.43" && id.Boot == "B1.0.0.5" {
			return panelLayout{"g", []panelBank{stack(1, 12), stack(13, 24), {first: 25, last: 26, bottomOnly: true, fiber: "F"}}, gigabit}
		}
	case "TP-LINK TL-SG108E":
		if id.Hardware == "4.0" {
			return panelLayout{"", []panelBank{single(1, 8)}, gigabit}
		}
	case "SODOLA SL-SWTGW218AS":
		if strings.EqualFold(id.Hardware, "v1.1") {
			return panelLayout{"", []panelBank{single(1, 8), {first: 9, last: 9, fiber: sfp}}, multiGig}
		}
	case "TRENDNET TEG-3102WS", "TRENDNET TPE-3102WS":
		if strings.EqualFold(id.Hardware, "v1.0R") {
			return panelLayout{"", []panelBank{single(1, 4), single(5, 8), {first: 9, last: 10, fiber: sfp}}, []int{100, 1000, 2500, 10000}}
		}
	case "TRENDNET TEG-3284WS":
		if id.Firmware == "1.00.003" {
			return panelLayout{"", []panelBank{stack(1, 8), stack(9, 16), stack(17, 24), {first: 25, last: 28, twoRows: true, fiber: sfp}}, multiGig}
		}
	case "TRENDNET TEG-3182WS":
		if id.Firmware == "1.00.003" && strings.EqualFold(id.Hardware, "v1.0R") {
			return panelLayout{"", []panelBank{stack(1, 8), stack(9, 16), {first: 17, last: 18, twoRows: true, fiber: sfp}}, multiGig}
		}
	case "TRENDNET TEG-3524S", "TRENDNET TPE-3524S", "TRENDNET TPE-3524SF":
		if strings.EqualFold(id.Hardware, "v1.0R") {
			return panelLayout{"", []panelBank{stack(1, 12), stack(13, 24), stack(25, 36), stack(37, 48),
				{first: 49, last: 52, twoRows: true, fiber: sfp}}, []int{10, 100, 1000, 10000}}
		}
	case "TRENDNET TEG-7124WS":
		if strings.EqualFold(id.Hardware, "v2.0R") || (id.Hardware == "v2.00.04" && id.Firmware == "v2.00.05") {
			return panelLayout{"", []panelBank{single(1, 8), {first: 9, last: 12, fiber: sfp}}, []int{1000, 2500, 10000}}
		}
	case "TRENDNET TEG-S80ES":
		if strings.EqualFold(id.Hardware, "v1.0R") {
			return panelLayout{"", []panelBank{single(1, 4), single(5, 8)}, gigabit}
		}
	case "TRENDNET TEG-S50ES":
		if strings.EqualFold(id.Hardware, "v1.0R") {
			return panelLayout{"", []panelBank{single(1, 5)}, gigabit}
		}
	}
	return panelLayout{}
}

func flintRearPanel(id switches.Identity) bool {
	return id.Brand == "OpenWrt" && id.Hardware == "glinet,gl-mt6000"
}

func panelColumns(id switches.Identity, ports map[string]switches.PortStatus) ([]panelColumn, []int) {
	layout := panelTemplate(id)
	var columns []panelColumn
	matched := 0
	flint := flintRearPanel(id)
	if flint {
		// The dedicated WAN socket is directly attached to the CPU. The
		// DSA inventory may only cover LAN jacks; keep WAN as unreported.
		columns = append(columns, panelColumn{jacks: [2]panelJack{{id: "eth1", label: "WAN", tabUp: true}}})
		if _, ok := ports["eth1"]; ok {
			matched++
		}
	}
	for _, bank := range layout.banks {
		for i := bank.first; i <= bank.last; i++ {
			row := 0
			if bank.bottomOnly || bank.twoRows && (i-bank.first)%2 == 1 {
				row = 1
			}
			if !bank.twoRows || row == 0 {
				columns = append(columns, panelColumn{gap: i == bank.first && len(columns) != 0 && !(flint && i == 1)})
			}
			n := strconv.Itoa(i)
			jack := panelJack{id: layout.idPrefix + n, label: n, fiber: bank.fiber != "", tabUp: row == 0}
			if bank.fiber != "" && bank.fiber != "-" {
				jack.label += bank.fiber
			}
			if flint {
				jack.label = "LAN" + n
				if i == 1 {
					jack.label = "WAN/LAN1"
				}
			}
			columns[len(columns)-1].jacks[row] = jack
			if _, ok := ports[jack.id]; ok {
				matched++
			}
		}
	}
	if len(layout.banks) != 0 && (len(ports) == 0 || matched == len(ports) && matched > 0) {
		return columns, layout.rates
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
		columns = append(columns, panelColumn{jacks: [2]panelJack{{id: id, label: id, tabUp: true}}})
	}
	return columns, nil
}

func panelPortNumber(id string) (string, int) {
	i := len(id)
	for i > 0 && id[i-1] >= '0' && id[i-1] <= '9' {
		i--
	}
	number, _ := strconv.Atoi(id[i:])
	return id[:i], number
}
