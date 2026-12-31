package switchcli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/shellio"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func parseLLDPCommand(words []string) (switches.LLDPIntent, bool, error) {
	enable := len(words) == 0 || !strings.EqualFold(words[0], "no")
	if !enable {
		words = words[1:]
	}
	if len(words) == 0 || !strings.EqualFold(words[0], "lldp") {
		return switches.LLDPIntent{}, false, nil
	}
	if len(words) == 2 && strings.EqualFold(words[1], "run") {
		return switches.LLDPIntent{Enabled: &enable}, true, nil
	}
	if enable && len(words) == 3 {
		n, err := strconv.Atoi(words[2])
		if err == nil && n > 0 {
			switch strings.ToLower(words[1]) {
			case "timer":
				return switches.LLDPIntent{AdvertisementIntervalSeconds: &n}, true, nil
			case "hold-multiplier":
				return switches.LLDPIntent{HoldMultiplier: &n}, true, nil
			}
		}
	}
	return switches.LLDPIntent{}, true, errors.New("usage: [no] lldp run | lldp timer SECONDS | lldp hold-multiplier COUNT")
}

func (c *console) configureLLDP(ctx context.Context, words []string) (bool, error) {
	intent, handled, err := parseLLDPCommand(words)
	if !handled || err != nil {
		return handled, err
	}
	if c.device.LLDPRead == nil || c.device.LLDPWrite == nil {
		return true, c.unsupported("Configure global LLDP settings")
	}
	if c.configMode != "" && c.configMode != "config" {
		return true, errors.New("LLDP settings require global configuration mode")
	}
	draft, exists := c.plan.(*lldpDraft)
	if !exists {
		if c.pending() {
			return true, errors.New("finish the pending change before editing LLDP")
		}
		var before switches.LLDPConfig
		if err := c.retryExpiredRead(ctx, func() error {
			var err error
			before, err = c.device.LLDPRead.LLDPConfig(ctx)
			return err
		}); err != nil {
			return true, err
		}
		draft = &lldpDraft{mutationDraft{
			connection: c.device,
			request: switches.Mutation{
				Resource: "lldp", Action: "update", LLDP: &switches.LLDPIntent{Expected: &before},
			},
		}}
		c.plan = draft
		c.stagedTarget = "lldp"
	}
	if intent.Enabled != nil {
		draft.request.LLDP.Enabled = intent.Enabled
	}
	if intent.AdvertisementIntervalSeconds != nil {
		draft.request.LLDP.AdvertisementIntervalSeconds = intent.AdvertisementIntervalSeconds
	}
	if intent.HoldMultiplier != nil {
		draft.request.LLDP.HoldMultiplier = intent.HoldMultiplier
	}
	return true, nil
}

type lldpDraft struct {
	mutationDraft
}

func (d *lldpDraft) Change() switches.Change {
	intent := d.request.LLDP
	before := intent.Expected
	after := intent.Overlay(*before)
	if *before == after {
		return switches.Change{}
	}
	return switches.Change{BeforeLLDP: before, AfterLLDP: &after}
}

func lldpConfigLines(config switches.LLDPConfig) []string {
	run := "no lldp run"
	if config.Enabled {
		run = "lldp run"
	}
	return []string{run, fmt.Sprintf("lldp timer %d", config.AdvertisementIntervalSeconds),
		fmt.Sprintf("lldp hold-multiplier %d", config.HoldMultiplier)}
}

func showLLDPConfig(out io.Writer, config switches.LLDPConfig) error {
	_, err := fmt.Fprintln(out, strings.Join(lldpConfigLines(config), "\n"))
	return err
}

func showLLDPLocal(out io.Writer, local switches.LLDPLocal) error {
	table := shellio.NewTable(out, "Chassis ID", "System", "Description", "Supported capabilities", "Enabled capabilities")
	table.Column(0, shellio.MACAddress)
	table.Row(local.ChassisID, local.SystemName, local.SystemDescription,
		strings.Join(local.SupportedCapabilities, ", "), strings.Join(local.EnabledCapabilities, ", "))
	return table.Flush()
}

func showNeighborDetails(out io.Writer, rows []switches.Neighbor) error {
	table := shellio.NewTable(out, "Local port", "Remote system", "Remote port", "Chassis ID",
		"Description", "Management addresses", "Supported capabilities", "Enabled capabilities")
	table.Column(2, shellio.MACAddress)
	table.Column(3, shellio.MACAddress)
	table.Column(5, shellio.IPAddress)
	for _, row := range rows {
		table.Row(row.LocalPort, row.SystemName, row.RemotePort, row.ChassisID, row.SystemDescription,
			strings.Join(row.ManagementAddresses, ", "), strings.Join(row.SupportedCapabilities, ", "),
			strings.Join(row.EnabledCapabilities, ", "))
	}
	return table.Flush()
}
