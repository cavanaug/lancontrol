package tplink

import (
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
)

// These views and data declarations are from TL-SG108E v4.0 stock firmware
// 1.0.0 Build 20211021 Rel.58928.
func (d *device) PortCounters(ctx context.Context) ([]switches.PortCounters, error) {
	var data struct {
		State   []uint64 `json:"state"`
		Link    []uint64 `json:"link_status"`
		Packets []uint64 `json:"pkts"`
	}
	if err := d.readData(ctx, "/PortStatisticsRpm.htm", "all_info", &data); err != nil {
		return nil, err
	}
	const (
		countersPerPort = 4
		packetCount     = portCount * countersPerPort
		paddingSlots    = 2
	)
	packetPadding := paddingSlots * countersPerPort
	// The stock page can append just two zero counters alongside the two
	// zero status slots. The UI reads only four counters per physical port.
	if len(data.Packets) == packetCount+paddingSlots &&
		len(data.State) == portCount+paddingSlots && len(data.Link) == portCount+paddingSlots {
		packetPadding = paddingSlots
	}
	if !counterSlots(data.State, portCount, paddingSlots) || !counterSlots(data.Link, portCount, paddingSlots) ||
		!counterSlots(data.Packets, packetCount, packetPadding) {
		return nil, fmt.Errorf("invalid TP-Link packet counter layout")
	}
	ports := make([]switches.PortCounters, portCount)
	for i := range ports {
		if data.Link[i] >= uint64(len(portSpeeds)) || data.State[i] > 1 {
			return nil, fmt.Errorf("invalid TP-Link counter port status")
		}
		offset := countersPerPort * i
		ports[i] = switches.PortCounters{
			Port: strconv.Itoa(i + 1), Link: portSpeeds[data.Link[i]],
			TXGood: data.Packets[offset], TXBad: data.Packets[offset+1],
			RXGood: data.Packets[offset+2], RXBad: data.Packets[offset+3],
		}
	}
	return ports, nil
}

func counterSlots(values []uint64, count, padding int) bool {
	return len(values) == count || (len(values) == count+padding &&
		!slices.ContainsFunc(values[count:], func(value uint64) bool { return value != 0 }))
}

type managementIPv4Data struct {
	State   *int
	VLAN    *int
	Address []string `json:"ipStr"`
	Mask    []string `json:"netmaskStr"`
	Gateway []string `json:"gatewayStr"`
}

func (d *device) ManagementIPv4(ctx context.Context) (switches.ManagementIPv4, error) {
	var data managementIPv4Data
	if err := d.readData(ctx, managementIPv4View, "ip_ds", &data); err != nil {
		return switches.ManagementIPv4{}, err
	}
	return data.managementIPv4()
}

func (data managementIPv4Data) managementIPv4() (switches.ManagementIPv4, error) {
	if data.State == nil || (*data.State != 0 && *data.State != 1) ||
		len(data.Address) != 1 || len(data.Mask) != 1 || len(data.Gateway) != 1 {
		return switches.ManagementIPv4{}, fmt.Errorf("invalid TP-Link management IPv4 layout")
	}
	result := switches.ManagementIPv4{Interface: "management", Mode: switches.IPv4DHCP, NameServers: []string{}}
	if data.VLAN != nil && *data.VLAN >= 1 && *data.VLAN <= 4094 {
		result.VLAN = *data.VLAN
	}
	if *data.State == 1 {
		// The settings page doesn't distinguish DHCP lease fields from fallback settings.
		return result, nil
	}
	addr, addressErr := netip.ParseAddr(data.Address[0])
	mask, maskErr := netip.ParseAddr(data.Mask[0])
	if addressErr != nil || !ipv4Host(addr) || maskErr != nil || !mask.Is4() {
		return switches.ManagementIPv4{}, fmt.Errorf("invalid TP-Link management address or subnet mask")
	}
	maskBytes := mask.As4()
	prefix, bits := net.IPMask(maskBytes[:]).Size()
	gateway := data.Gateway[0]
	if gateway == "0.0.0.0" {
		gateway = ""
	}
	gatewayAddr, _ := netip.ParseAddr(gateway)
	if bits != 32 || (gateway != "" && !ipv4Host(gatewayAddr)) {
		return switches.ManagementIPv4{}, fmt.Errorf("invalid TP-Link management subnet mask or gateway")
	}
	result.Mode = switches.IPv4Static
	configured := switches.IPv4Network{Address: netip.PrefixFrom(addr, prefix).String(), Gateway: gateway}
	effective := configured
	result.Configured, result.Effective = &configured, &effective
	return result, nil
}

func ipv4Host(addr netip.Addr) bool {
	return addr.Is4() && addr.As4()[0] != 0 && (addr.IsGlobalUnicast() || addr.IsLinkLocalUnicast())
}

const loopGroup = "easy-smart-loop"

var loopKey = readsnapshot.NewKey[switches.LoopDetectionConfig](loopGroup)

func (d *device) LoopDetectionConfig(ctx context.Context) (switches.LoopDetectionConfig, error) {
	return readsnapshot.Get(ctx, &d.reads, loopKey, 0, d.loadLoopConfig)
}

func (d *device) loadLoopConfig(ctx context.Context) (switches.LoopDetectionConfig, error) {
	var enabled int
	if err := d.readData(ctx, "/LoopPreventionRpm.htm", "lpEn", &enabled); err != nil {
		return switches.LoopDetectionConfig{}, err
	}
	if enabled != 0 && enabled != 1 {
		return switches.LoopDetectionConfig{}, fmt.Errorf("invalid TP-Link loop prevention state")
	}
	return switches.LoopDetectionConfig{Enabled: enabled == 1}, nil
}

func (d *device) LoopProtection(ctx context.Context) (switches.LoopStatus, error) {
	settings, err := d.LoopDetectionConfig(ctx)
	if err != nil {
		return switches.LoopStatus{}, err
	}
	return switches.LoopStatus{Mode: switchMode(settings.Enabled)}, nil
}

func switchMode(enabled bool) string {
	if enabled {
		return "enabled"
	}
	return "disabled"
}

type igmpData struct {
	Enabled     *int     `json:"state"`
	Suppression *int     `json:"suppressionState"`
	Count       *int     `json:"count"`
	Address     []uint32 `json:"ipStr"`
	VLAN        []int    `json:"vlanStr"`
	Members     []uint   `json:"portStr"`
	LAGMembers  []uint   `json:"lagMbrs"`
}

type igmpSnapshot struct {
	enabled     bool
	suppression int
	groups      []switches.MulticastGroup
	groupsErr   error
}

var igmpKey = readsnapshot.NewKey[igmpSnapshot]("easy-smart-igmp", portGroup, vlanGroup)

func (d *device) readIGMP(ctx context.Context) (igmpSnapshot, error) {
	return readsnapshot.Get(ctx, &d.reads, igmpKey, 0, d.loadIGMP)
}

func (d *device) loadIGMP(ctx context.Context) (igmpSnapshot, error) {
	var data igmpData
	if err := d.readData(ctx, "/IgmpSnoopingRpm.htm", "igmp_ds", &data); err != nil {
		return igmpSnapshot{}, err
	}
	if data.Enabled == nil || (*data.Enabled != 0 && *data.Enabled != 1) ||
		data.Suppression == nil || (*data.Suppression != 0 && *data.Suppression != 1) {
		return igmpSnapshot{}, fmt.Errorf("invalid TP-Link IGMP snooping configuration")
	}
	// Global configuration can still be read if the operational rows are
	// incomplete. Retain only their validated projection or validation error.
	groups, err := data.groups()
	return igmpSnapshot{enabled: *data.Enabled == 1, suppression: *data.Suppression, groups: groups, groupsErr: err}, nil
}

func (d *device) IGMPConfig(ctx context.Context) (switches.MulticastSnoopingConfig, error) {
	data, err := d.readIGMP(ctx)
	if err != nil {
		return switches.MulticastSnoopingConfig{}, err
	}
	return switches.MulticastSnoopingConfig{
		Global: switches.MulticastSnoopingGlobal{Enabled: data.enabled, ReportSuppression: &data.suppression},
		VLANs:  []switches.MulticastSnoopingVLAN{}, VLANsUnavailable: true,
	}, nil
}

func (d *device) IGMPSnooping(ctx context.Context) (switches.IGMPStatus, error) {
	data, err := d.readIGMP(ctx)
	if err != nil {
		return switches.IGMPStatus{}, err
	}
	if data.groupsErr != nil {
		return switches.IGMPStatus{}, data.groupsErr
	}
	return switches.IGMPStatus{Enabled: data.enabled, Groups: slices.Clone(data.groups)}, nil
}

func (data igmpData) groups() ([]switches.MulticastGroup, error) {
	if data.Count == nil || *data.Count < 0 || data.Address == nil || data.VLAN == nil || data.Members == nil ||
		len(data.Address) != *data.Count || len(data.VLAN) != *data.Count || len(data.Members) != *data.Count {
		return nil, fmt.Errorf("incomplete TP-Link IGMP group table")
	}
	if data.LAGMembers == nil || len(data.LAGMembers) > lagCount {
		return nil, fmt.Errorf("incomplete TP-Link IGMP LAG layout")
	}
	var lagPorts uint
	for _, mask := range data.LAGMembers {
		if mask>>portCount != 0 || mask&lagPorts != 0 {
			return nil, fmt.Errorf("invalid TP-Link IGMP LAG layout")
		}
		lagPorts |= mask
	}
	groups := make([]switches.MulticastGroup, 0, *data.Count)
	seen := make(map[switches.MulticastGroup]bool)
	for i, raw := range data.Address {
		var octets [4]byte
		binary.BigEndian.PutUint32(octets[:], raw)
		address := netip.AddrFrom4(octets)
		vlan, members := data.VLAN[i], data.Members[i]
		if !address.IsMulticast() || !validVLAN(vlan) || members>>portCount != 0 {
			return nil, fmt.Errorf("invalid TP-Link IGMP group row")
		}
		// The stock summary reports a LAG when any of its physical members
		// is present, then lists the remaining standalone physical ports.
		ports := make([]string, 0, portCount)
		for slot, mask := range data.LAGMembers {
			if members&mask != 0 {
				ports = append(ports, "LAG"+strconv.Itoa(slot+1))
			}
		}
		ports = append(ports, maskPorts(members&^lagPorts)...)
		for _, port := range ports {
			row := switches.MulticastGroup{Address: address.String(), VLAN: vlan, Port: port}
			if seen[row] {
				return nil, fmt.Errorf("duplicate TP-Link IGMP group membership")
			}
			seen[row] = true
			groups = append(groups, row)
		}
	}
	return groups, nil
}

func (d *device) IGMPGroups(ctx context.Context) ([]switches.MulticastGroup, error) {
	status, err := d.IGMPSnooping(ctx)
	return status.Groups, err
}
