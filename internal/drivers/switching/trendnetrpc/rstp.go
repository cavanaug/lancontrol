package trendnetrpc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cavanaug/switchctl/internal/switches"
	"github.com/cavanaug/switchctl/internal/transport/webmgmt"
)

const rstpProtocolChunk = `"chunk-abc5378a":"55ca2395"`

func hasRSTPProtocolUI(page []byte) bool {
	// The native app selects this exact Protocol module via the chunk manifest.
	return bytes.Contains(page, []byte(rstpProtocolChunk))
}

// The native form resends its bridge settings even for a status-only intent.
// Root information is operational; TC Protect and max hop count are retained
// for readback but are not submitted by the browser in RSTP mode.
type rstpBridge struct {
	StpStatus, StpVersion, StpBridgePriority, StpBridgeMaxAge, StpBridgeHelloTime, StpBridgeForwardDelay     string
	StpTxHoldCount, StpMaxHopCount, StpBridgeTcProtect, StpBridgeTcProtectThreshold, StpBridgeTcProtectCycle string
}

func (s *session) rstpBridge(ctx context.Context) (rstpBridge, error) {
	var bridge rstpBridge
	err := s.get(ctx, "stpProtocolSetting", &bridge)
	return bridge, err
}

func (b rstpBridge) config() (switches.RSTPConfig, error) {
	protocol := map[string]string{"0": "stp", "2": "rstp", "3": "mstp"}[b.StpVersion]
	priority, priorityOK := rstpNumber(b.StpBridgePriority, 0, 61440)
	maxAge, ageOK := rstpNumber(b.StpBridgeMaxAge, 6, 40)
	hello, helloOK := rstpNumber(b.StpBridgeHelloTime, 1, 10)
	forward, forwardOK := rstpNumber(b.StpBridgeForwardDelay, 4, 30)
	hold, holdOK := rstpNumber(b.StpTxHoldCount, 1, 10)
	if protocol == "" || !rstpStatus(b.StpStatus) || !priorityOK || priority%4096 != 0 ||
		!ageOK || !helloOK || !forwardOK || !holdOK {
		return switches.RSTPConfig{}, errors.New("invalid or incomplete TRENDnet spanning-tree bridge settings")
	}
	return switches.RSTPConfig{
		Enabled: b.StpStatus == "1", Protocol: protocol, Priority: priority, MaxAgeSeconds: maxAge,
		HelloTimeSeconds: hello, ForwardDelaySeconds: forward, TransmitHoldCount: hold,
	}, nil
}

func rstpNumber(value string, lower, upper int) (int, bool) {
	n, err := strconv.ParseUint(value, 10, 32)
	return int(n), err == nil && n >= uint64(lower) && n <= uint64(upper)
}

func rstpStatus(value string) bool { return value == "1" || value == "2" }

func (c *Client) RSTPConfig(ctx context.Context) (switches.RSTPConfig, error) {
	return readQualified(ctx, c, func(s *session) (switches.RSTPConfig, error) {
		if !s.stock3284 {
			if err := s.qualifyLayer2Chunk(ctx, rstpProtocolChunk); err != nil {
				return switches.RSTPConfig{}, err
			}
		}
		bridge, err := s.rstpBridge(ctx)
		if err != nil {
			return switches.RSTPConfig{}, err
		}
		return bridge.config()
	})
}

func (c *Client) MutateRSTP(ctx context.Context, intent switches.RSTPIntent, apply bool) (switches.Result, error) {
	if c.verifiedOnly || webmgmt.VerifiedOnly(ctx) {
		return switches.Result{}, ErrUnsupportedProfile
	}
	if intent.Enabled == nil || intent.EditsBridgeSettings() ||
		(intent.Protocol != nil && *intent.Protocol != "rstp") {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet supports only global enable or disable in the existing RSTP mode", ErrInvalidIntent)
	}
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	var result switches.Result
	err := c.change(ctx, apply, func(s *session, inventory State) error {
		if !s.stock3284 {
			return ErrUnsupportedProfile
		}
		page, err := s.webUIPage(ctx)
		if err != nil {
			return err
		}
		if !hasRSTPProtocolUI(page) {
			return fmt.Errorf("%w: unqualified TRENDnet spanning-tree Protocol page", ErrUnsupportedProfile)
		}
		bridge, err := s.rstpBridge(ctx)
		if err != nil {
			return err
		}
		before, err := bridge.config()
		if err != nil {
			return err
		}
		if intent.Expected != nil && *intent.Expected != before {
			return fmt.Errorf("%w: TRENDnet RSTP configuration changed; abort and restage", ErrConflict)
		}
		if before.Protocol != "rstp" {
			return fmt.Errorf("%w: TRENDnet global enable or disable requires RSTP to be already selected", ErrConflict)
		}
		desired := before
		desired.Enabled = *intent.Enabled
		result = switches.Result{Before: before, After: desired, Changed: before != desired}
		if !result.Changed && intent.ExpectedLivePorts == nil {
			return nil
		}
		if err := checkRSTPProtection(inventory, intent.ExpectedLivePorts); err != nil || !result.Changed {
			return err
		}
		_, hopOK := rstpNumber(bridge.StpMaxHopCount, 6, 40)
		_, thresholdOK := rstpNumber(bridge.StpBridgeTcProtectThreshold, 1, 100)
		_, cycleOK := rstpNumber(bridge.StpBridgeTcProtectCycle, 1, 10)
		if !rstpStatus(bridge.StpBridgeTcProtect) || !hopOK || !thresholdOK || !cycleOK {
			return fmt.Errorf("%w: TRENDnet max hop count or TC Protect settings could not be verified", ErrConflict)
		}
		ports, err := s.rstpPorts(ctx)
		if err != nil {
			return err
		}
		if _, err := s.startupBackup(ctx); err != nil || !apply {
			return err
		}
		if err := s.checkRSTPState(ctx, bridge, ports, inventory, intent.ExpectedLivePorts); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}

		bridge.StpStatus = "2"
		if desired.Enabled {
			bridge.StpStatus = "1"
		}
		fields := map[string]string{
			"stpStatus": bridge.StpStatus, "stpVersion": bridge.StpVersion, "stpBridgePriority": bridge.StpBridgePriority,
			"stpBridgeMaxAge": bridge.StpBridgeMaxAge, "stpBridgeHelloTime": bridge.StpBridgeHelloTime,
			"stpBridgeForwardDelay": bridge.StpBridgeForwardDelay, "stpTxHoldCount": bridge.StpTxHoldCount,
		}
		if err := s.action(ctx, "STPProtocol_Set", fields, false, 120*time.Second); err != nil {
			return attempted(err)
		}
		if err := s.checkRSTPState(ctx, bridge, ports, inventory, intent.ExpectedLivePorts); err != nil {
			return attempted(err)
		}
		return nil
	})
	if err != nil {
		return switches.Result{}, err
	}
	return result, nil
}

type rstpPortSettings struct {
	StpPort                                                                               number
	StpPortMstpState, StpPortPriority, StpPortAdminPathCost, StpPortEdge, StpPortAdminP2P string
	StpPortRestrictedRole, StpPortRestrictedTCN                                           string
}

func (s *session) rstpPorts(ctx context.Context) ([]rstpPortSettings, error) {
	var rows []rstpPortSettings
	if err := s.get(ctx, "stpPortConfigurationEntry", &rows); err != nil {
		return nil, err
	}
	ports := make([]rstpPortSettings, PortCount)
	if len(rows) != len(ports) {
		return nil, fmt.Errorf("%w: incomplete TRENDnet spanning-tree port settings", ErrConflict)
	}
	for _, row := range rows {
		index := int(row.StpPort)
		priority, priorityOK := rstpNumber(row.StpPortPriority, 0, 240)
		_, costOK := rstpNumber(row.StpPortAdminPathCost, 0, 200_000_000)
		_, edgeOK := rstpNumber(row.StpPortEdge, 0, 2)
		_, p2pOK := rstpNumber(row.StpPortAdminP2P, 0, 2)
		if !s.profile.validPort(index) || ports[index-1].StpPort != 0 || !rstpStatus(row.StpPortMstpState) ||
			!priorityOK || priority%16 != 0 || !costOK || !edgeOK || !p2pOK ||
			!rstpStatus(row.StpPortRestrictedRole) || !rstpStatus(row.StpPortRestrictedTCN) {
			return nil, fmt.Errorf("%w: invalid or incomplete TRENDnet spanning-tree settings for port %d", ErrConflict, index)
		}
		ports[index-1] = row
	}
	return ports, nil
}

func (s *session) checkRSTPState(ctx context.Context, bridge rstpBridge, ports []rstpPortSettings, inventory State, expectedLive *[]string) error {
	if err := s.checkSpanningTreeState(ctx, bridge, ports); err != nil {
		return err
	}
	currentInventory, err := s.read(ctx)
	if err != nil {
		return err
	}
	if err := checkRSTPProtection(currentInventory, expectedLive); err != nil {
		return err
	}
	return checkTopologyConfig(inventory, currentInventory)
}

func (s *session) checkSpanningTreeState(ctx context.Context, bridge rstpBridge, ports []rstpPortSettings) error {
	currentBridge, err := s.rstpBridge(ctx)
	if err != nil {
		return err
	}
	if currentBridge != bridge {
		return fmt.Errorf("%w: TRENDnet spanning-tree bridge settings differ from the expected state", ErrConflict)
	}
	currentPorts, err := s.rstpPorts(ctx)
	if err != nil {
		return err
	}
	if !slices.Equal(currentPorts, ports) {
		return fmt.Errorf("%w: TRENDnet spanning-tree port settings changed", ErrConflict)
	}
	return nil
}

func checkRSTPProtection(inventory State, expectedLive *[]string) error {
	if err := checkTopologyProtection(inventory, expectedLive); err != nil {
		return err
	}
	rows, err := bpduPorts(inventory)
	if err != nil {
		return err
	}
	var enabled []string
	for _, port := range rows {
		if port.Enabled {
			enabled = append(enabled, port.Port)
		}
	}
	if len(enabled) != 0 {
		return fmt.Errorf("%w: BPDU passthrough is enabled on ports %s", ErrConflict, strings.Join(enabled, ","))
	}
	return nil
}
