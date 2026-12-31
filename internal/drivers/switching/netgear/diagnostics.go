package netgear

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func (d *device) MACTable(ctx context.Context) ([]switches.MACEntry, error) {
	var reply struct {
		Total *int `json:"totalNum"`
		Rows  []struct {
			Address string `json:"mac"`
			Index   *int   `json:"port"`
			Type    *int   `json:"status"`
			VLAN    int    `json:"vid"`
		} `json:"macs"`
	}
	if err := d.get(ctx, "mac_tbl", &reply); err != nil {
		return nil, err
	}
	if reply.Total == nil || reply.Rows == nil || *reply.Total != len(reply.Rows) {
		return nil, errors.New("NETGEAR returned an incomplete MAC address table")
	}
	out := make([]switches.MACEntry, 0, len(reply.Rows))
	for _, row := range reply.Rows {
		mac, err := net.ParseMAC(row.Address)
		if err != nil || len(mac) != 6 || !validVID(row.VLAN) || row.Index == nil || row.Type == nil {
			return nil, errors.New("NETGEAR returned invalid MAC address data")
		}
		var port string
		switch {
		case *row.Index >= 0 && *row.Index < len(d.portLabels):
			port = d.portLabels[*row.Index]
		case *row.Index == -1 && *row.Type == 2:
			port = "CPU"
		default:
			return nil, errors.New("NETGEAR returned an unknown MAC table interface")
		}
		kind := fmt.Sprintf("Status %d", *row.Type)
		switch *row.Type {
		case 0:
			kind = "Learned"
		case 2:
			kind = "Management"
		}
		out = append(out, switches.MACEntry{Address: mac.String(), Port: port, VLAN: row.VLAN, Type: kind})
	}
	return out, nil
}

func (d *device) PortCounters(ctx context.Context) ([]switches.PortCounters, error) {
	var reply struct {
		Ports []struct {
			TXGood *uint64 `json:"goodPktTx"`
			TXBad  *uint64 `json:"errPktTx"`
			RXGood *uint64 `json:"goodPktRx"`
			RXBad  *uint64 `json:"errPktRx"`
		}
	}
	if err := d.get(ctx, "port_portStatistics", &reply); err != nil {
		return nil, err
	}
	if len(reply.Ports) != len(d.portLabels) {
		return nil, errors.New("NETGEAR port counter table has an unexpected interface layout")
	}
	status, err := d.physicalPortRows(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]switches.PortCounters, d.profile.ports)
	for i, row := range reply.Ports[:d.profile.ports] {
		if row.TXGood == nil || row.TXBad == nil || row.RXGood == nil || row.RXBad == nil {
			return nil, errors.New("NETGEAR physical port counters are incomplete")
		}
		link := "Down"
		if *status[i].Link == 1 {
			link = "Up"
		}
		out[i] = switches.PortCounters{
			Port: d.portLabels[i], Link: link, TXGood: *row.TXGood, TXBad: *row.TXBad, RXGood: *row.RXGood, RXBad: *row.RXBad,
			Traffic: switches.TrafficErrorTotals(*row.RXBad, *row.TXBad),
		}
	}
	return out, nil
}

func (d *device) SpanningTree(ctx context.Context) (switches.STPStatus, error) {
	var cfg struct {
		State    *bool
		Mode     string  `json:"operMode"`
		MaxAge   *int    `json:"maxAge"`
		Forward  *int    `json:"fwdDelay"`
		BridgeID string  `json:"bridgeId"`
		RootID   string  `json:"desgRootBridgeId"`
		RootPort string  `json:"desgRootPort"`
		RootCost *uint32 `json:"desgRootCost"`
	}
	if err := d.get(ctx, "stp_conf", &cfg); err != nil {
		return switches.STPStatus{}, err
	}
	if cfg.State == nil || cfg.Mode == "" || cfg.MaxAge == nil || cfg.Forward == nil {
		return switches.STPStatus{}, errors.New("NETGEAR spanning tree configuration is incomplete")
	}
	var reply struct {
		Ports []struct {
			Role  string
			State string
			Cost  *int `json:"cstCost"`
			P2P   *bool
			Edge  *bool
		}
	}
	if err := d.get(ctx, "stp_cstPortStatus", &reply); err != nil {
		return switches.STPStatus{}, err
	}
	if len(reply.Ports) != len(d.portLabels) {
		return switches.STPStatus{}, errors.New("NETGEAR spanning tree table has an unexpected interface layout")
	}
	out := switches.STPStatus{
		Enabled: *cfg.State, Version: cfg.Mode, MaxAge: strconv.Itoa(*cfg.MaxAge),
		Forward: strconv.Itoa(*cfg.Forward), BridgeID: strings.TrimSpace(cfg.BridgeID),
		Ports: make([]switches.STPPort, d.profile.ports),
	}
	if out.Enabled {
		out.RootBridgeID, out.RootPathCost = strings.TrimSpace(cfg.RootID), cfg.RootCost
		if port := strings.TrimSpace(cfg.RootPort); slices.Contains(d.portLabels, port) {
			out.RootPort = port
		}
	}
	for i, row := range reply.Ports[:d.profile.ports] {
		if row.Role == "" || row.State == "" || row.Cost == nil || row.P2P == nil || row.Edge == nil {
			return switches.STPStatus{}, errors.New("NETGEAR spanning tree port data is incomplete")
		}
		out.Ports[i] = switches.STPPort{
			Port: d.portLabels[i], State: row.State, Role: row.Role, PathCost: strconv.Itoa(*row.Cost),
			P2P: strconv.FormatBool(*row.P2P), Edge: strconv.FormatBool(*row.Edge),
		}.WithTopologyKinds(out.Version)
	}
	return out, nil
}

func (d *device) IGMPSnooping(ctx context.Context) (switches.IGMPStatus, error) {
	var reply struct {
		State *int `json:"igsState"`
	}
	if err := d.get(ctx, igmpGlobalCommand, &reply); err != nil {
		return switches.IGMPStatus{}, err
	}
	if !enumValue(reply.State, 2) {
		return switches.IGMPStatus{}, errors.New("NETGEAR IGMP snooping state is missing or invalid")
	}
	groups, err := d.IGMPGroups(ctx)
	if err != nil {
		return switches.IGMPStatus{}, err
	}
	return switches.IGMPStatus{Enabled: *reply.State == 1, Groups: groups}, nil
}

type loopProtectionState struct {
	Admin    *int
	Interval *int `json:"txInterval"`
	Recovery *int `json:"disableTimer"`
	Receive  *int `json:"rxPdu"`
	Ports    []loopProtectionPort
}

func (d *device) readLoopProtection(ctx context.Context) (loopProtectionState, error) {
	var reply loopProtectionState
	if err := d.get(ctx, "loop_protect", &reply); err != nil {
		return loopProtectionState{}, err
	}
	if !enumValue(reply.Admin, 2) || reply.Interval == nil || reply.Recovery == nil {
		return loopProtectionState{}, errors.New("NETGEAR loop protection configuration is incomplete")
	}
	return reply, nil
}

func (d *device) LoopProtection(ctx context.Context) (switches.LoopStatus, error) {
	reply, err := d.readLoopProtection(ctx)
	if err != nil {
		return switches.LoopStatus{}, err
	}
	return switches.LoopStatus{
		Mode: []string{"Disabled", "Enabled"}[*reply.Admin], Interval: strconv.Itoa(*reply.Interval), Recovery: strconv.Itoa(*reply.Recovery),
	}, nil
}

func (d *device) LoopDetectionConfig(ctx context.Context) (switches.LoopDetectionConfig, error) {
	reply, err := d.readLoopProtection(ctx)
	if err != nil {
		return switches.LoopDetectionConfig{}, err
	}
	return switches.LoopDetectionConfig{Enabled: *reply.Admin == 1}, nil
}

func (d *device) LoopDetectionPorts(ctx context.Context) ([]switches.LoopDetectionPortStatus, error) {
	reply, err := d.readLoopProtection(ctx)
	if err != nil {
		return nil, err
	}
	if len(reply.Ports) != len(d.portLabels) {
		return nil, errors.New("NETGEAR loop protection table has an unexpected interface layout")
	}
	out := make([]switches.LoopDetectionPortStatus, d.profile.ports)
	for i, row := range reply.Ports[:d.profile.ports] {
		if !enumValue(row.Status, 3) {
			return nil, errors.New("NETGEAR loop protection port status is missing or invalid")
		}
		out[i] = switches.LoopDetectionPortStatus{
			Port: d.portLabels[i], Status: []string{"Disabled", "Enabled", "D-disabled"}[*row.Status],
		}
	}
	return out, nil
}
