package trendnet

import (
	"context"
	"encoding/json"
	"errors"
	"math/bits"
	"strconv"

	"github.com/cavanaug/switchctl/internal/switches"
)

func readQualified[T any](ctx context.Context, c *Client, read func(*session) (T, error)) (T, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var empty T
	s, err := c.login(ctx)
	if err != nil {
		return empty, err
	}
	defer s.close()
	if _, err := s.identify(ctx); err != nil {
		return empty, err
	}
	return read(s)
}

func readDiagnostics[T any](ctx context.Context, c *Client, read func(*session) (T, error)) (T, error) {
	return readQualified(ctx, c, func(s *session) (T, error) {
		if !s.profile.diagnostics {
			var empty T
			return empty, ErrUnsupportedProfile
		}
		return read(s)
	})
}

func (c *Client) PortCounters(ctx context.Context) ([]switches.PortCounters, error) {
	return readDiagnostics(ctx, c, func(s *session) ([]switches.PortCounters, error) {
		var rows []struct {
			Index                                                    number `json:"statisIndex"`
			StatisInUcastPkts, StatisInNUcastPkts, StatisInErrors    string
			StatisOutUcastPkts, StatisOutNUcastPkts, StatisOutErrors string
		}
		if err := s.get(ctx, "statisticsChartEntry", &rows); err != nil {
			return nil, err
		}
		if len(rows) != s.profile.ports {
			return nil, errors.New("TRENDnet physical port counters are incomplete")
		}
		state, err := s.read(ctx)
		if err != nil {
			return nil, err
		}
		out := make([]switches.PortCounters, s.profile.ports)
		for _, row := range rows {
			index := int(row.Index)
			if !s.profile.validPort(index) || out[index-1].Port != "" {
				return nil, errors.New("TRENDnet returned an invalid port counter index")
			}
			rx, rxBad, rxOK := frameCounters(row.StatisInUcastPkts, row.StatisInNUcastPkts, row.StatisInErrors)
			tx, txBad, txOK := frameCounters(row.StatisOutUcastPkts, row.StatisOutNUcastPkts, row.StatisOutErrors)
			if !rxOK || !txOK {
				return nil, errors.New("TRENDnet returned invalid packet counters")
			}
			link := "Unknown"
			port := state.Interfaces[index]
			if port.LinkKnown {
				link = "Down"
				if port.LinkUp {
					link = "Up"
				}
			}
			out[index-1] = switches.PortCounters{Port: strconv.Itoa(index), Link: link, RXGood: rx, RXBad: rxBad, TXGood: tx, TXBad: txBad}
		}
		return out, nil
	})
}

func frameCounters(unicast, other, failures string) (good, bad uint64, ok bool) {
	a, errA := strconv.ParseUint(unicast, 10, 64)
	b, errB := strconv.ParseUint(other, 10, 64)
	bad, errBad := strconv.ParseUint(failures, 10, 64)
	good, overflow := bits.Add64(a, b, 0)
	return good, bad, errA == nil && errB == nil && errBad == nil && overflow == 0
}

func (c *Client) SpanningTree(ctx context.Context) (switches.STPStatus, error) {
	return readDiagnostics(ctx, c, func(s *session) (switches.STPStatus, error) {
		var cfg struct {
			StpStatus, StpVersion, StpBridgePriority, StpBridgeHelloTime, StpBridgeMaxAge, StpBridgeForwardDelay string
		}
		if err := s.get(ctx, "stpProtocolSetting", &cfg); err != nil {
			return switches.STPStatus{}, err
		}
		protocol := map[string]string{"0": "STP", "2": "RSTP", "3": "MSTP"}[cfg.StpVersion]
		if (cfg.StpStatus != "1" && cfg.StpStatus != "2") || protocol == "" {
			return switches.STPStatus{}, errors.New("TRENDnet spanning tree configuration is incomplete")
		}
		var rows []struct {
			Port                                                                                      number `json:"stpPort"`
			StpPortRole, StpPortState, StpPortPriority, StpPortPathCost, StpPortAdminP2P, StpPortEdge string
		}
		if err := s.get(ctx, "stpPortConfigurationEntry", &rows); err != nil {
			return switches.STPStatus{}, err
		}
		if len(rows) != s.profile.ports {
			return switches.STPStatus{}, errors.New("TRENDnet physical spanning tree port table is incomplete")
		}
		out := switches.STPStatus{
			Enabled: cfg.StpStatus == "1", Version: protocol, Priority: cfg.StpBridgePriority,
			Hello: cfg.StpBridgeHelloTime, MaxAge: cfg.StpBridgeMaxAge, Forward: cfg.StpBridgeForwardDelay,
			Ports: make([]switches.STPPort, s.profile.ports),
		}
		states := [...]string{"Disabled", "Disabled", "Discarding", "Unknown", "Learning", "Forwarding"}
		roles := [...]string{"Disabled", "Alternate", "Backup", "Root", "Designated", "Master"}
		for _, row := range rows {
			index := int(row.Port)
			state, stateErr := strconv.Atoi(row.StpPortState)
			role, roleErr := strconv.Atoi(row.StpPortRole)
			if !s.profile.validPort(index) || out.Ports[index-1].Port != "" || stateErr != nil || state < 0 || state >= len(states) ||
				roleErr != nil || role < 0 || role >= len(roles) {
				return switches.STPStatus{}, errors.New("TRENDnet returned invalid spanning tree port data")
			}
			out.Ports[index-1] = switches.STPPort{
				Port: strconv.Itoa(index), State: states[state], Role: roles[role],
				Priority: row.StpPortPriority, PathCost: row.StpPortPathCost, P2P: row.StpPortAdminP2P, Edge: row.StpPortEdge,
			}
		}
		return out, nil
	})
}

func (c *Client) LLDPNeighbors(ctx context.Context) ([]switches.Neighbor, error) {
	return readDiagnostics(ctx, c, func(s *session) ([]switches.Neighbor, error) {
		var raw json.RawMessage
		if err := s.get(ctx, "lldpRemEntry", &raw); err != nil {
			return nil, err
		}
		var rows []struct {
			Port                                            number `json:"lldpRemLocalPortNum"`
			LldpRemChassisId, LldpRemPortId, LldpRemSysName string
		}
		if err := json.Unmarshal(raw, &rows); err != nil || rows == nil {
			// The shared UI returns a count object when no remotes exist.
			// A positive or missing count cannot stand in for rows.
			var summary struct{ Count, UnActiveCount *number }
			if json.Unmarshal(raw, &summary) == nil && summary.Count != nil && *summary.Count == 0 &&
				summary.UnActiveCount != nil && *summary.UnActiveCount == 0 {
				return []switches.Neighbor{}, nil
			}
			return nil, errors.New("unrecognized TRENDnet LLDP table")
		}
		out := make([]switches.Neighbor, 0, len(rows))
		for _, row := range rows {
			if !s.profile.validPort(int(row.Port)) || row.LldpRemChassisId == "" || row.LldpRemPortId == "" {
				return nil, errors.New("TRENDnet returned invalid LLDP neighbor data")
			}
			out = append(out, switches.Neighbor{
				LocalPort: strconv.Itoa(int(row.Port)), RemotePort: row.LldpRemPortId,
				ChassisID: row.LldpRemChassisId, SystemName: row.LldpRemSysName,
			})
		}
		return out, nil
	})
}

func (c *Client) IGMPSnooping(ctx context.Context) (switches.IGMPStatus, error) {
	return readDiagnostics(ctx, c, func(s *session) (switches.IGMPStatus, error) {
		var cfg struct{ IgsStatus string }
		if err := s.get(ctx, "igsSystem", &cfg); err != nil {
			return switches.IGMPStatus{}, err
		}
		if cfg.IgsStatus != "1" && cfg.IgsStatus != "2" {
			return switches.IGMPStatus{}, errors.New("TRENDnet IGMP snooping state is missing or invalid")
		}
		return switches.IGMPStatus{Enabled: cfg.IgsStatus == "1", GroupsUnavailable: true}, nil
	})
}

func (c *Client) LoopProtection(ctx context.Context) (switches.LoopStatus, error) {
	return readDiagnostics(ctx, c, func(s *session) (switches.LoopStatus, error) {
		var cfg struct{ LbdStatus, LbdInterval, LbdRecoverTime string }
		if err := s.get(ctx, "lbdGlobal", &cfg); err != nil {
			return switches.LoopStatus{}, err
		}
		mode := "Disabled"
		switch cfg.LbdStatus {
		case "1":
			mode = "Enabled"
		case "2":
		default:
			return switches.LoopStatus{}, errors.New("TRENDnet loop protection state is missing or invalid")
		}
		return switches.LoopStatus{Mode: mode, Interval: cfg.LbdInterval, Recovery: cfg.LbdRecoverTime}, nil
	})
}
