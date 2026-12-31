package trendnetrest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/bits"
	"net"
	"net/netip"
	"strconv"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func (d *device) PortCounters(ctx context.Context) ([]switches.PortCounters, error) {
	var reply struct {
		Rows []struct {
			ID          int    `json:"portNo"`
			RXOctets    string `json:"rx_octets"`
			RXHCOctets  string `json:"rx_64_octets"`
			RXUnicast   string `json:"rx_unicast_frames"`
			RXOther     string `json:"rx_non_unicast_frames"`
			RXMulticast string `json:"rx_multicast_frames"`
			RXBroadcast string `json:"rx_broadcast_frames"`
			RXDiscard   string `json:"rx_discard_frames"`
			RXError     string `json:"rx_error_frames"`
			TXOctets    string `json:"tx_octets"`
			TXHCOctets  string `json:"tx_64_octets"`
			TXUnicast   string `json:"tx_unicast_frames"`
			TXOther     string `json:"tx_non_unicast_frames"`
			TXMulticast string `json:"tx_multicast_frames"`
			TXBroadcast string `json:"tx_broadcast_frames"`
			TXDiscard   string `json:"tx_discard_frames"`
			TXError     string `json:"tx_error_frames"`
		} `json:"portStats"`
	}
	if err := d.get(ctx, "/api/ports/statistics/", &reply); err != nil {
		return nil, err
	}
	ports, err := d.ports(ctx)
	if err != nil {
		return nil, err
	}
	p := d.profile
	out := make([]switches.PortCounters, p.physicalPorts)
	for _, row := range reply.Rows {
		if row.ID >= p.counterTrunkStart && row.ID < p.counterTrunkStart+p.trunkPorts {
			continue
		}
		if row.ID < 1 || row.ID > p.physicalPorts || out[row.ID-1].Port != "" {
			return nil, errors.New("TRENDnet returned an invalid or duplicate counter port")
		}
		rx, rxBad, rxOK := frameCounts(row.RXUnicast, row.RXOther, row.RXError)
		tx, txBad, txOK := frameCounts(row.TXUnicast, row.TXOther, row.TXError)
		if !rxOK || !txOK {
			return nil, fmt.Errorf("TRENDnet returned an invalid frame count for port %d", row.ID)
		}
		link := "Down"
		if *ports[row.ID-1].status.LinkUp {
			link = "Up"
		}
		out[row.ID-1] = switches.PortCounters{Port: strconv.Itoa(row.ID), Link: link, RXGood: rx, RXBad: rxBad, TXGood: tx, TXBad: txBad}
		// The qualified stock UIs distinguish the *_64_octets
		// fields (HCInCount/HCOutCount) from its ordinary octet counters.
		if d.trafficCounters {
			incoming, outgoing := restOctets(row.RXOctets, row.RXHCOctets), restOctets(row.TXOctets, row.TXHCOctets)
			incoming.Unicast, outgoing.Unicast = switches.ParseCounter32(row.RXUnicast), switches.ParseCounter32(row.TXUnicast)
			incoming.NonUnicast, outgoing.NonUnicast = switches.ParseCounter32(row.RXOther), switches.ParseCounter32(row.TXOther)
			incoming.Multicast, outgoing.Multicast = switches.ParseCounter32(row.RXMulticast), switches.ParseCounter32(row.TXMulticast)
			incoming.Broadcast, outgoing.Broadcast = switches.ParseCounter32(row.RXBroadcast), switches.ParseCounter32(row.TXBroadcast)
			incoming.Discards, outgoing.Discards = switches.ParseCounter32(row.RXDiscard), switches.ParseCounter32(row.TXDiscard)
			incoming.Errors, outgoing.Errors = switches.ParseCounter32(row.RXError), switches.ParseCounter32(row.TXError)
			out[row.ID-1].Traffic = &switches.TrafficCounters{In: incoming, Out: outgoing}
		}
	}
	for _, row := range out {
		if row.Port == "" {
			return nil, errors.New("TRENDnet physical port counter table is incomplete")
		}
	}
	return out, nil
}

func restOctets(octets, highCapacity string) switches.TrafficDirection {
	if value, err := strconv.ParseUint(highCapacity, 10, 64); err == nil {
		return switches.TrafficDirection{HCOctets: &value, Octets: new(uint32(value))}
	}
	return switches.TrafficDirection{Octets: switches.ParseCounter32(octets)}
}

func frameCounts(unicast, other, failures string) (good, bad uint64, ok bool) {
	a, errA := strconv.ParseUint(unicast, 10, 64)
	b, errB := strconv.ParseUint(other, 10, 64)
	bad, errBad := strconv.ParseUint(failures, 10, 64)
	good, overflow := bits.Add64(a, b, 0)
	return good, bad, errA == nil && errB == nil && errBad == nil && overflow == 0
}

func (d *device) MACTable(ctx context.Context) ([]switches.MACEntry, error) {
	var reply struct {
		Settings struct {
			Rows []struct {
				VLAN int    `json:"vlanID"`
				MAC  string `json:"macAddr"`
				Port string `json:"portID"`
				Mode string `json:"mode"`
			} `json:"macAddrTable"`
		} `json:"macaddrConfs"`
	}
	if err := d.get(ctx, "/api/macaddr", &reply); err != nil {
		return nil, err
	}
	if reply.Settings.Rows == nil {
		return nil, errors.New("TRENDnet MAC table is missing")
	}
	out := make([]switches.MACEntry, 0, len(reply.Settings.Rows))
	for _, row := range reply.Settings.Rows {
		address, err := net.ParseMAC(row.MAC)
		if err != nil || len(address) != 6 || !validVLAN(row.VLAN) || d.profile.portNumber(row.Port) == 0 || row.Mode == "" {
			return nil, errors.New("TRENDnet returned an invalid MAC table row")
		}
		out = append(out, switches.MACEntry{Address: address.String(), VLAN: row.VLAN, Port: row.Port, Type: row.Mode})
	}
	return out, nil
}

func (d *device) LLDPNeighbors(ctx context.Context) ([]switches.Neighbor, error) {
	var reply struct {
		Rows []struct {
			nativeLLDPIdentity
			Port    int    `json:"portNo"`
			Remote  string `json:"remoteID"`
			Address string `json:"remoteIp"`
		} `json:"lldpRemoteInfo"`
	}
	if err := d.get(ctx, "/api/lldp/remote", &reply); err != nil {
		return nil, err
	}
	if reply.Rows == nil {
		return nil, errors.New("TRENDnet LLDP table is missing")
	}
	out := make([]switches.Neighbor, 0, len(reply.Rows))
	for _, row := range reply.Rows {
		if row.Port < 1 || row.Port > d.profile.physicalPorts || row.Chassis == "" || row.Remote == "" {
			return nil, errors.New("TRENDnet returned an invalid LLDP neighbor")
		}
		out = append(out, switches.Neighbor{
			LocalPort: strconv.Itoa(row.Port), ChassisID: row.Chassis, RemotePort: row.Remote, SystemName: row.Name,
			SystemDescription: row.Description, ManagementAddresses: lldpAddresses(row.Address),
			SupportedCapabilities: lldpCapabilities(row.Supported), EnabledCapabilities: lldpCapabilities(row.Enabled),
		})
	}
	return out, nil
}

func (d *device) SpanningTree(ctx context.Context) (switches.STPStatus, error) {
	var reply struct {
		Config struct {
			Enabled  *bool           `json:"enable"`
			Protocol string          `json:"protocol"`
			Root     json.RawMessage `json:"rootBridge"`
			Global   struct {
				Priority *int `json:"priority"`
				Forward  *int `json:"forwardDelay"`
				MaxAge   *int `json:"maximumAge"`
				Hello    *int `json:"helloTime"`
			} `json:"globalStpSettings"`
		} `json:"stpConfs"`
	}
	if err := d.get(ctx, "/api/stp", &reply); err != nil {
		return switches.STPStatus{}, err
	}
	cfg := reply.Config
	if cfg.Enabled == nil || cfg.Protocol == "" || cfg.Global.Priority == nil || cfg.Global.Forward == nil ||
		cfg.Global.MaxAge == nil || cfg.Global.Hello == nil {
		return switches.STPStatus{}, errors.New("TRENDnet spanning tree configuration is incomplete")
	}
	type spanningTreePort struct {
		Port     string `json:"portID"`
		Role     string `json:"portRole"`
		State    string `json:"portState"`
		Priority *int   `json:"priority"`
		CostOper *int   `json:"pathCostOper"`
		Cost     *int   `json:"pathCost"`
		P2P      string `json:"p2PMacOper"`
		Edge     string `json:"edgePortOper"`
	}
	var status struct {
		CIST []spanningTreePort `json:"cistPortConfs"`
		RSTP []spanningTreePort `json:"rstpPortConfs"`
	}
	path := cistPortsPath
	stockRSTP := cfg.Protocol == "rstp" && d.hasStockLayer2Reads()
	if stockRSTP {
		path = rstpPortsPath
	}
	if err := d.get(ctx, path, &status); err != nil {
		return switches.STPStatus{}, err
	}
	rows := status.CIST
	if stockRSTP {
		rows = status.RSTP
	}
	out := switches.STPStatus{
		Enabled: *cfg.Enabled, Version: cfg.Protocol, Priority: strconv.Itoa(*cfg.Global.Priority),
		Forward: strconv.Itoa(*cfg.Global.Forward), MaxAge: strconv.Itoa(*cfg.Global.MaxAge),
		Hello: strconv.Itoa(*cfg.Global.Hello), Ports: make([]switches.STPPort, 0, len(rows)),
	}
	p := d.profile
	if out.Enabled {
		p.readSTPRoot(cfg.Root, &out)
	}
	seen := p.portSet()
	for _, row := range rows {
		port := p.portNumber(row.Port)
		cost := row.CostOper
		if cost == nil && (p.draft || stockRSTP) {
			// These stock tables can display only pathCost.
			cost = row.Cost
		}
		if port == 0 || seen[port] || row.Priority == nil || cost == nil || row.State == "" || row.Role == "" {
			return switches.STPStatus{}, errors.New("TRENDnet returned invalid spanning tree port data")
		}
		seen[port] = true
		out.Ports = append(out.Ports, switches.STPPort{
			Port: row.Port, State: row.State, Role: row.Role, PathCost: strconv.Itoa(*cost),
			Priority: strconv.Itoa(*row.Priority), P2P: row.P2P, Edge: row.Edge,
		}.WithTopologyKinds(out.Version))
	}
	for _, found := range seen[1 : p.physicalPorts+1] {
		if !found {
			return switches.STPStatus{}, errors.New("TRENDnet spanning tree port table is incomplete")
		}
	}
	return out, nil
}

func (p profile) readSTPRoot(data json.RawMessage, out *switches.STPStatus) {
	var root struct {
		Address  string          `json:"rootAddr"`
		Priority *uint16         `json:"priority"`
		Port     json.RawMessage `json:"portNo"`
		Cost     *uint32         `json:"cost"`
	}
	if json.Unmarshal(data, &root) != nil || root.Priority == nil {
		return
	}
	address, err := net.ParseMAC(root.Address)
	if err != nil || len(address) != 6 || address[0]&1 != 0 || address.String() == "00:00:00:00:00:00" {
		return
	}
	out.RootBridgeID = fmt.Sprintf("%04x.%x", *root.Priority, []byte(address))
	out.RootPathCost = root.Cost
	// The live stock REST API uses a string; its browser sample uses a number.
	var rootPort string
	if json.Unmarshal(root.Port, &rootPort) != nil {
		rootPort = string(root.Port)
	}
	if p.portNumber(rootPort) != 0 {
		out.RootPort = rootPort
	}
}

func (d *device) IGMPSnooping(ctx context.Context) (switches.IGMPStatus, error) {
	var reply struct {
		Config struct {
			Enabled *bool `json:"enable"`
			VLANs   []struct {
				ID     int `json:"vlanID"`
				Groups []struct {
					IP      string `json:"groupIpAddr"`
					MAC     string `json:"groupMacAddr"`
					Members string `json:"groupMember"`
				} `json:"groupList"`
			} `json:"vlan"`
		} `json:"igmpConfs"`
	}
	if err := d.get(ctx, "/api/igmp", &reply); err != nil {
		return switches.IGMPStatus{}, err
	}
	if reply.Config.Enabled == nil || reply.Config.VLANs == nil {
		return switches.IGMPStatus{}, errors.New("TRENDnet IGMP snooping table is missing")
	}
	out := switches.IGMPStatus{Enabled: *reply.Config.Enabled, Groups: []switches.MulticastGroup{}}
	for _, vlan := range reply.Config.VLANs {
		if !validVLAN(vlan.ID) || vlan.Groups == nil {
			return switches.IGMPStatus{}, errors.New("TRENDnet returned invalid IGMP VLAN data")
		}
		for _, group := range vlan.Groups {
			address := group.IP
			if address == "" {
				address = group.MAC
			}
			ip, ipErr := netip.ParseAddr(address)
			mac, macErr := net.ParseMAC(address)
			if !(ipErr == nil && ip.Is4() && ip.IsMulticast()) && !(macErr == nil && len(mac) == 6 && mac[0]&1 != 0) {
				return switches.IGMPStatus{}, errors.New("TRENDnet returned an invalid IGMP multicast address")
			}
			ports, err := d.profile.vlanMembers(group.Members, d.profile.portSet())
			if err != nil {
				return switches.IGMPStatus{}, err
			}
			for _, port := range ports {
				out.Groups = append(out.Groups, switches.MulticastGroup{VLAN: vlan.ID, Address: address, Port: port})
			}
		}
	}
	return out, nil
}

func (d *device) LoopProtection(ctx context.Context) (switches.LoopStatus, error) {
	var reply struct {
		Config struct {
			Enabled *bool `json:"enable"`
		} `json:"lbdConfs"`
	}
	if err := d.get(ctx, "/api/lbd", &reply); err != nil {
		return switches.LoopStatus{}, err
	}
	if reply.Config.Enabled == nil {
		return switches.LoopStatus{}, errors.New("TRENDnet loop protection status is missing")
	}
	mode := "Disabled"
	if *reply.Config.Enabled {
		mode = "Enabled"
	}
	return switches.LoopStatus{Mode: mode}, nil
}

func (d *device) JumboFrames(ctx context.Context) (switches.JumboFrameConfig, error) {
	var reply struct {
		Config struct {
			FrameSize int `json:"frameSize"`
		} `json:"jumboFrameConfs"`
	}
	if err := d.get(ctx, "/api/system/settings/jumboframe", &reply); err != nil {
		return switches.JumboFrameConfig{}, err
	}
	if size := reply.Config.FrameSize; size < 1522 || size > 10240 {
		return switches.JumboFrameConfig{}, errors.New("TRENDnet switch-wide frame size is missing or invalid")
	}
	return switches.JumboFrameConfig{FrameSizeBytes: reply.Config.FrameSize}, nil
}
