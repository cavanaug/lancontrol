package firmware

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// FrontPanelLayout describes the physical jacks and nominal link rates for a
// model. It contains no firmware or hardware-revision requirements.
type FrontPanelLayout struct {
	Title             string           `json:"title"`
	IDPrefix          string           `json:"id_prefix"`
	RatesMbps         []int            `json:"rates_mbps"`
	SplitAfterColumns int              `json:"split_after_columns"`
	LeadingJack       *FrontPanelJack  `json:"leading_jack"`
	Banks             []FrontPanelBank `json:"banks"`
}

// FrontPanelJack is a single unnumbered jack next to the first bank.
type FrontPanelJack struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// FrontPanelBank is an inclusive, consecutively numbered range of jacks.
// Rows is empty for a single upper row, "lower" for a single lower row, or
// "stacked" for consecutive pairs with the lower number above the higher one.
type FrontPanelBank struct {
	First         int    `json:"first"`
	Last          int    `json:"last"`
	Rows          string `json:"rows"`
	SFP           bool   `json:"sfp"`
	LabelPrefix   string `json:"label_prefix"`
	LabelSuffix   string `json:"label_suffix"`
	LabelUnpadded bool   `json:"label_unpadded"`
}

type frontPanelEntry struct {
	Vendor string   `json:"vendor"`
	Models []string `json:"models"`
	FrontPanelLayout
}

type panelModel struct{ vendor, model string }

func panelModelKey(vendor, model string) panelModel {
	return panelModel{strings.ToUpper(vendor), strings.ToUpper(model)}
}

// FrontPanel returns the immutable catalog layout for a vendor and model.
// An unknown model returns an empty layout.
func FrontPanel(vendor, model string) FrontPanelLayout {
	return deviceCatalog.frontPanels[panelModelKey(vendor, model)]
}

func indexFrontPanels(entries []frontPanelEntry) (map[panelModel]FrontPanelLayout, error) {
	panels := make(map[panelModel]FrontPanelLayout, len(entries))
	for i, entry := range entries {
		if strings.TrimSpace(entry.Vendor) == "" || len(entry.Models) == 0 {
			return nil, fmt.Errorf("front panel %d requires a vendor and at least one model", i+1)
		}
		if err := entry.FrontPanelLayout.validate(); err != nil {
			return nil, fmt.Errorf("front panel %s %s: %w", entry.Vendor, entry.Models[0], err)
		}
		for _, model := range entry.Models {
			if strings.TrimSpace(model) == "" {
				return nil, fmt.Errorf("front panel %d has an empty model name", i+1)
			}
			key := panelModelKey(entry.Vendor, model)
			if _, exists := panels[key]; exists {
				return nil, fmt.Errorf("duplicate front panel for %s %s", entry.Vendor, model)
			}
			panels[key] = entry.FrontPanelLayout
		}
	}
	return panels, nil
}

func (p FrontPanelLayout) validate() error {
	if len(p.Banks) == 0 || len(p.RatesMbps) == 0 {
		return errors.New("a layout requires port banks and link rates")
	}
	previousRate := 0
	for _, rate := range p.RatesMbps {
		if rate <= previousRate {
			return errors.New("link rates must be positive and strictly increasing")
		}
		previousRate = rate
	}

	columns, leadingPort := 0, -1
	if jack := p.LeadingJack; jack != nil {
		if strings.TrimSpace(jack.ID) == "" || strings.TrimSpace(jack.Label) == "" {
			return errors.New("the leading jack requires an ID and label")
		}
		if number, err := strconv.Atoi(strings.TrimPrefix(jack.ID, p.IDPrefix)); err == nil &&
			jack.ID == p.IDPrefix+strconv.Itoa(number) {
			leadingPort = number
		}
		columns++
	}
	for i, bank := range p.Banks {
		if bank.First < 0 || bank.Last < bank.First || bank.Last > 65535 {
			return fmt.Errorf("invalid port range for bank %d", i+1)
		}
		count := bank.Last - bank.First + 1
		switch bank.Rows {
		case "", "lower":
			columns += count
		case "stacked":
			columns += (count + 1) / 2
		default:
			return fmt.Errorf("invalid rows for bank %d", i+1)
		}
		if leadingPort >= bank.First && leadingPort <= bank.Last {
			return fmt.Errorf("the leading jack overlaps bank %d", i+1)
		}
		for _, earlier := range p.Banks[:i] {
			if bank.First <= earlier.Last && earlier.First <= bank.Last {
				return fmt.Errorf("overlapping port ranges at bank %d", i+1)
			}
		}
	}
	if p.SplitAfterColumns < 0 || p.SplitAfterColumns >= columns {
		return errors.New("the split must fall inside the chassis")
	}
	return nil
}
