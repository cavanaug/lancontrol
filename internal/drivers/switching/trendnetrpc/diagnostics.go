package trendnetrpc

import (
	"context"
	"encoding/json"
	"errors"
	"math/bits"
	"net"
	"strconv"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func readQualified[T any](ctx context.Context, c *Client, read func(*session) (T, error)) (T, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return readQualifiedLocked(ctx, c, read)
}

func readQualifiedLocked[T any](ctx context.Context, c *Client, read func(*session) (T, error)) (T, error) {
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
			Index                                                                number `json:"statisIndex"`
			StatisInUcastPkts, StatisInNUcastPkts, StatisInErrors                string
			StatisOutUcastPkts, StatisOutNUcastPkts, StatisOutErrors             string
			StatisInOctets, StatisOutOctets, StatisInDiscards, StatisOutDiscards string
		}
		if err := s.get(ctx, "statisticsChartEntry", &rows); err != nil {
			return nil, err
		}
		if len(rows) != s.profile.ports {
			return nil, errors.New("TRENDnet physical port counters are incomplete")
		}
		view, err := (readSource{c, s}).physical(ctx)
		if err != nil {
			return nil, err
		}
		ports := view.ports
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
			port := ports[index]
			if port.LinkKnown {
				link = "Down"
				if port.LinkUp {
					link = "Up"
				}
			}
			out[index-1] = switches.PortCounters{Port: strconv.Itoa(index), Link: link, RXGood: rx, RXBad: rxBad, TXGood: tx, TXBad: txBad}
			if s.hasMultiGigLayer2() {
				// The 1.00.003 vendor MIB defines these table fields as
				// cumulative Counter32 values. The traffic page can also
				// display rates, which are separate from these fields.
				out[index-1].Traffic = &switches.TrafficCounters{
					In: switches.TrafficDirection{
						Octets: switches.ParseCounter32(row.StatisInOctets), Unicast: switches.ParseCounter32(row.StatisInUcastPkts),
						NonUnicast: switches.ParseCounter32(row.StatisInNUcastPkts), Discards: switches.ParseCounter32(row.StatisInDiscards),
						Errors: switches.ParseCounter32(row.StatisInErrors),
					},
					Out: switches.TrafficDirection{
						Octets: switches.ParseCounter32(row.StatisOutOctets), Unicast: switches.ParseCounter32(row.StatisOutUcastPkts),
						NonUnicast: switches.ParseCounter32(row.StatisOutNUcastPkts), Discards: switches.ParseCounter32(row.StatisOutDiscards),
						Errors: switches.ParseCounter32(row.StatisOutErrors),
					},
				}
			}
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
		return s.SpanningTree(ctx)
	})
}

func (s *session) SpanningTree(ctx context.Context) (switches.STPStatus, error) {
	var cfg struct {
		StpStatus, StpVersion, StpBridgePriority, StpBridgeHelloTime, StpBridgeMaxAge, StpBridgeForwardDelay string
		StpRootBridge, StpRootCost, StpRootPort                                                              string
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
	if out.Enabled && s.hasMultiGigLayer2() {
		if cfg.StpRootBridge != "" && cfg.StpRootBridge != "00:00:00:00:00:00:00:00" {
			id, err := net.ParseMAC(cfg.StpRootBridge)
			if err != nil || len(id) != 8 {
				return switches.STPStatus{}, errors.New("invalid TRENDnet spanning tree root bridge ID")
			}
			out.RootBridgeID = id.String()
		}
		if cfg.StpRootCost != "" {
			cost, err := strconv.ParseUint(cfg.StpRootCost, 10, 32)
			if err != nil {
				return switches.STPStatus{}, errors.New("invalid TRENDnet spanning tree root path cost")
			}
			out.RootPathCost = new(uint32(cost))
		}
		if cfg.StpRootPort != "" {
			index, err := strconv.Atoi(cfg.StpRootPort)
			if err != nil || index < 0 || index > s.profile.ports+s.profile.lags {
				return switches.STPStatus{}, errors.New("invalid TRENDnet spanning tree root port index")
			}
			if index > s.profile.ports {
				out.RootPort = "po" + strconv.Itoa(index-s.profile.ports)
			} else if index > 0 {
				out.RootPort = strconv.Itoa(index)
			}
		}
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
		}.WithTopologyKinds(out.Version)
	}
	return out, nil
}

func (c *Client) LLDPNeighbors(ctx context.Context) ([]switches.Neighbor, error) {
	return readDiagnostics(ctx, c, func(s *session) ([]switches.Neighbor, error) {
		return s.LLDPNeighbors(ctx)
	})
}

func (s *session) LLDPNeighbors(ctx context.Context) ([]switches.Neighbor, error) {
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
}

// WithPortTopology reads physical status and lets the caller read optional
// topology from the same qualified session. The readers are only valid
// during use, while the session is open and locked.
func (c *Client) WithPortTopology(ctx context.Context, use func(map[int]Interface, switches.STPReader, switches.LLDPReader)) error {
	_, err := readDiagnostics(ctx, c, func(s *session) (struct{}, error) {
		view, err := (readSource{c, s}).physical(ctx)
		if err == nil {
			use(cloneInterfaces(view.ports), s, s)
		}
		return struct{}{}, err
	})
	return err
}

func (c *Client) IGMPSnooping(ctx context.Context) (switches.IGMPStatus, error) {
	return readDiagnostics(ctx, c, func(s *session) (switches.IGMPStatus, error) {
		enabled, err := s.igmpEnabled(ctx)
		if err != nil {
			return switches.IGMPStatus{}, err
		}
		result := switches.IGMPStatus{Enabled: enabled, Groups: []switches.MulticastGroup{}, GroupsUnavailable: true}
		if enabled && s.hasMultiGigLayer2() {
			err := s.qualifyLayer2Chunk(ctx, igmpSettingsChunk)
			switch {
			case err == nil:
				result.Groups, err = s.multicastGroups(ctx, false)
				result.GroupsUnavailable = false
			case errors.Is(err, ErrUnsupportedProfile):
				err = nil
			}
			if err != nil {
				return switches.IGMPStatus{}, err
			}
		}
		return result, nil
	})
}

func (s *session) igmpEnabled(ctx context.Context) (bool, error) {
	var cfg struct{ IgsStatus string }
	if err := s.get(ctx, "igsSystem", &cfg); err != nil {
		return false, err
	}
	if !rstpStatus(cfg.IgsStatus) {
		return false, errors.New("TRENDnet IGMP snooping state is missing or invalid")
	}
	return cfg.IgsStatus == "1", nil
}

func (c *Client) IGMPConfig(ctx context.Context) (switches.MulticastSnoopingConfig, error) {
	return readDiagnostics(ctx, c, func(s *session) (switches.MulticastSnoopingConfig, error) {
		enabled, err := s.igmpEnabled(ctx)
		if err != nil {
			return switches.MulticastSnoopingConfig{}, err
		}
		return switches.MulticastSnoopingConfig{
			Global: switches.MulticastSnoopingGlobal{Enabled: enabled},
			VLANs:  []switches.MulticastSnoopingVLAN{}, VLANsUnavailable: true,
		}, nil
	})
}

func (c *Client) LoopDetectionConfig(ctx context.Context) (switches.LoopDetectionConfig, error) {
	status, err := c.LoopProtection(ctx)
	return switches.LoopDetectionConfig{Enabled: status.Mode == "Enabled"}, err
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
