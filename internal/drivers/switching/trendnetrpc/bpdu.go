package trendnetrpc

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

func hasPhysicalInterfaceUI(page []byte) bool {
	return bytes.Contains(page, []byte(`"chunk-28d6a172":"a41f2fa6"`))
}

func (s *session) qualifyBPDUUI(ctx context.Context, write bool) error {
	if !s.stock3284 {
		return ErrUnsupportedProfile
	}
	page, err := s.webUIPage(ctx)
	if err != nil {
		return err
	}
	if !hasPhysicalInterfaceUI(page) || write && !hasRSTPProtocolUI(page) {
		return fmt.Errorf("%w: unqualified TRENDnet BPDU passthrough UI", ErrUnsupportedProfile)
	}
	return nil
}

func (c *Client) BPDUPassthrough(ctx context.Context) ([]switches.BPDUPassthroughPort, error) {
	return readQualified(ctx, c, func(s *session) ([]switches.BPDUPassthroughPort, error) {
		if err := s.qualifyBPDUUI(ctx, false); err != nil {
			return nil, err
		}
		view, err := (readSource{c, s}).inventory(ctx)
		if err != nil {
			return nil, err
		}
		return slices.Clone(view.bpdu), view.bpduErr
	})
}

func bpduPorts(inventory State) ([]switches.BPDUPassthroughPort, error) {
	if err := checkPhysicalLayout(inventory); err != nil {
		return nil, err
	}
	ports := make([]switches.BPDUPassthroughPort, PortCount)
	for index, port := range inventory.topology.ports {
		id := strconv.Itoa(index + 1)
		if port.bpduPassthrough != 1 && port.bpduPassthrough != 2 {
			return nil, fmt.Errorf("%w: BPDU passthrough is unknown on port %s", ErrConflict, id)
		}
		ports[index] = switches.BPDUPassthroughPort{Port: id, Enabled: port.bpduPassthrough == 1}
	}
	return ports, nil
}

func (c *Client) MutateBPDUPassthrough(ctx context.Context, intent switches.BPDUPassthroughIntent, apply bool) (switches.Result, error) {
	if c.verifiedOnly || webmgmt.VerifiedOnly(ctx) {
		return switches.Result{}, ErrUnsupportedProfile
	}
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	var result switches.Result
	err := c.change(ctx, apply, func(s *session, inventory State) error {
		if err := s.qualifyBPDUUI(ctx, true); err != nil {
			return err
		}
		if err := checkTopologyProtection(inventory, intent.ExpectedLivePorts); err != nil {
			return err
		}
		before, err := bpduPorts(inventory)
		if err != nil {
			return err
		}
		if intent.Expected != nil && !slices.Equal(before, intent.Expected) {
			return fmt.Errorf("%w: BPDU passthrough changed after staging", ErrConflict)
		}
		if intent.Port != nil && !slices.ContainsFunc(before, func(port switches.BPDUPassthroughPort) bool {
			return port.Port == *intent.Port
		}) {
			return switches.ErrNotFound
		}
		bridge, err := s.rstpBridge(ctx)
		if err != nil {
			return err
		}
		if bridge.StpStatus != "2" {
			return fmt.Errorf("%w: TRENDnet spanning tree must be confirmed disabled", ErrConflict)
		}
		after := intent.Overlay(before)
		result.Changed = !slices.Equal(before, after)
		result.Before, result.After = before, after
		if !result.Changed {
			return nil
		}
		for i, port := range inventory.topology.ports {
			for _, raw := range []string{port.mode, port.speed, port.duplex, port.flow, port.eap, port.jumbo} {
				var value number
				if json.Unmarshal([]byte(raw), &value) != nil || value < 0 {
					return fmt.Errorf("%w: cannot verify settings that BPDU passthrough must preserve on port %d", ErrConflict, i+1)
				}
			}
		}
		stpPorts, err := s.rstpPorts(ctx)
		if err != nil {
			return err
		}
		management, err := s.readManagementBinding(ctx, inventory)
		if err != nil {
			return err
		}
		if _, err := s.startupBackup(ctx); err != nil || !apply {
			return err
		}
		if err := s.checkBPDUState(ctx, bridge, stpPorts, management, inventory, intent.ExpectedLivePorts); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}

		// Use the stock bulk form's sparse row shape so unrelated settings
		// are omitted. The first row carries the RPC function name.
		desiredTopology := *inventory.topology
		rows := make([]bpduWriteRow, 0, PortCount)
		value := number(2)
		if *intent.Enabled {
			value = 1
		}
		for i, port := range inventory.topology.ports {
			if before[i] == after[i] {
				continue
			}
			rows = append(rows, bpduWriteRow{
				Index: json.RawMessage(port.indexWire), Media: json.RawMessage(port.mediaWire), BPDU: strconv.Itoa(int(value)),
			})
			desiredTopology.ports[i].bpduPassthrough = value
		}
		rows[0].Function = "Port_Set"
		if err := s.rpc(ctx, "Apply BPDU passthrough", "BatchPost", rows, nil, 20*time.Second); err != nil {
			return attempted(fmt.Errorf("Port_Set: %w", err))
		}

		inventory.topology = &desiredTopology
		if err := s.checkBPDUState(ctx, bridge, stpPorts, management, inventory, intent.ExpectedLivePorts); err != nil {
			return attempted(err)
		}
		return nil
	})
	if err != nil {
		return switches.Result{}, err
	}
	return result, nil
}

type bpduWriteRow struct {
	Index    json.RawMessage `json:"phyInfIndex"`
	Media    json.RawMessage `json:"phyInfMediaType"`
	BPDU     string          `json:"phyInfBPDUPassThrough"`
	Function string          `json:"FuncName,omitempty"`
}

func (s *session) checkBPDUState(ctx context.Context, bridge rstpBridge, ports []rstpPortSettings, management managementBinding, expected State, live *[]string) error {
	if err := s.checkSpanningTreeState(ctx, bridge, ports); err != nil {
		return err
	}
	actualManagement, err := s.readManagementBinding(ctx, expected)
	if err != nil {
		return err
	}
	if actualManagement != management {
		return fmt.Errorf("%w: TRENDnet management interface or VLAN binding changed", ErrConflict)
	}
	current, err := s.read(ctx)
	if err != nil {
		return err
	}
	if err := checkTopologyProtection(current, live); err != nil {
		return err
	}
	return checkTopologyConfig(expected, current)
}

type managementBinding struct {
	iface managementInterface
	vlan  number
}

func (s *session) readManagementBinding(ctx context.Context, inventory State) (managementBinding, error) {
	iface, err := s.managementInterface(ctx)
	if err != nil {
		return managementBinding{}, fmt.Errorf("%w: cannot confirm the TRENDnet management interface: %w", ErrConflict, err)
	}
	var links []struct {
		Index number `json:"multiIfMainIndex"`
		VLAN  number `json:"multiIfIpBindVlanId"`
	}
	if err := s.get(ctx, "multiIfMainEntry", &links); err != nil {
		return managementBinding{}, err
	}
	var binding number
	for _, row := range links {
		if row.Index != iface.index {
			continue
		}
		if _, exists := inventory.VLANs[int(row.VLAN)]; !exists || binding != 0 {
			return managementBinding{}, fmt.Errorf("%w: invalid TRENDnet management VLAN binding", ErrConflict)
		}
		binding = row.VLAN
	}
	if binding == 0 {
		return managementBinding{}, fmt.Errorf("%w: missing TRENDnet management VLAN binding", ErrConflict)
	}
	return managementBinding{iface: iface, vlan: binding}, nil
}
