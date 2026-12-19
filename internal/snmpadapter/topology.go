package snmpadapter

import (
	"cmp"
	"math"
	"net"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/cavanaug/switchctl/internal/switchclient"
	"github.com/cavanaug/switchctl/internal/switches"
)

const (
	BridgeGroup Group = 1 << 3 // BRIDGE-MIB forwarding database; bridge ports come from PortGroup.
	VLANGroup   Group = 1 << 4
	LLDPGroup   Group = 1 << 5
	PVIDGroup   Group = 1 << 6
	STPGroup    Group = 1 << 7

	bridgePortDependentGroups = BridgeGroup | VLANGroup | PVIDGroup | STPGroup
)

const (
	dot1dBaseNumPorts    = ".1.3.6.1.2.1.17.1.2"
	dot1dBasePort        = ".1.3.6.1.2.1.17.1.4.1.1"
	dot1dBasePortIfIndex = ".1.3.6.1.2.1.17.1.4.1.2"
	dot1dStpRoot         = ".1.3.6.1.2.1.17.2.5"
	dot1dStpRootCost     = ".1.3.6.1.2.1.17.2.6"
	dot1dStpRootPort     = ".1.3.6.1.2.1.17.2.7"
	dot1dStpPortState    = ".1.3.6.1.2.1.17.2.15.1.3"
	dot1dTpFdbAddress    = ".1.3.6.1.2.1.17.4.3.1.1"
	dot1dTpFdbPort       = ".1.3.6.1.2.1.17.4.3.1.2"
	dot1dTpFdbStatus     = ".1.3.6.1.2.1.17.4.3.1.3"

	dot1qVlanStaticName          = ".1.3.6.1.2.1.17.7.1.4.3.1.1"
	dot1qVlanStaticEgressPorts   = ".1.3.6.1.2.1.17.7.1.4.3.1.2"
	dot1qVlanStaticUntaggedPorts = ".1.3.6.1.2.1.17.7.1.4.3.1.4"
	dot1qPvid                    = ".1.3.6.1.2.1.17.7.1.4.5.1.1"

	lldpLocSysName         = ".1.0.8802.1.1.2.1.3.3"
	lldpLocSysDesc         = ".1.0.8802.1.1.2.1.3.4"
	lldpLocSysCapSupported = ".1.0.8802.1.1.2.1.3.5"
	lldpLocSysCapEnabled   = ".1.0.8802.1.1.2.1.3.6"

	maxBridgePort = 65535
	maxVLANID     = 4094
)

// The suffix of last enumerates the per-arc upper bounds of each exposed
// index. A bridge port and a VLAN ID start at 1; any MAC octet may be 0.
var topologyObjects = []mibObject{
	object(lldpLocSysName, LLDPGroup, true),
	object(lldpLocSysDesc, LLDPGroup, true),
	object(lldpLocSysCapSupported, LLDPGroup, true),
	object(lldpLocSysCapEnabled, LLDPGroup, true),
	object(dot1dBaseNumPorts, PortGroup, true),
	topologyColumn(dot1dBasePort, PortGroup, maxBridgePort),
	topologyColumn(dot1dBasePortIfIndex, PortGroup, maxBridgePort),
	object(dot1dStpRoot, STPGroup, true),
	object(dot1dStpRootCost, STPGroup, true),
	object(dot1dStpRootPort, STPGroup, true),
	topologyColumn(dot1dStpPortState, STPGroup, maxBridgePort),
	topologyColumn(dot1dTpFdbAddress, BridgeGroup, 255, 255, 255, 255, 255, 255),
	topologyColumn(dot1dTpFdbPort, BridgeGroup, 255, 255, 255, 255, 255, 255),
	topologyColumn(dot1dTpFdbStatus, BridgeGroup, 255, 255, 255, 255, 255, 255),
	topologyColumn(dot1qVlanStaticName, VLANGroup, maxVLANID),
	topologyColumn(dot1qVlanStaticEgressPorts, VLANGroup, maxVLANID),
	topologyColumn(dot1qVlanStaticUntaggedPorts, VLANGroup, maxVLANID),
	topologyColumn(dot1qPvid, PVIDGroup, maxBridgePort),
}

func topologyColumn(oid string, group Group, upperBounds ...uint32) mibObject {
	prefix := parseOID(oid)
	return mibObject{prefix: prefix, last: append(slices.Clone(prefix), upperBounds...), group: group}
}

func topologyInstance(oid string, index []uint32, syntax Syntax, value any) mibInstance {
	name := []byte(oid)
	for _, arc := range index {
		name = strconv.AppendUint(append(name, '.'), uint64(arc), 10)
	}
	text := string(name)
	return mibInstance{Binding: Binding{text, syntax, value}, arcs: parseOID(text)}
}

// bridgePortNumbers assigns this agent's bridge ports in increasing M1
// ifIndex order. The input must cover the active projected physical inventory.
// The same numbering must back the bridge-port table, FDB and VLAN PortLists.
func bridgePortNumbers(indices map[string]int32) map[string]int32 {
	if len(indices) == 0 || len(indices) > maxBridgePort {
		return nil
	}
	labels := make([]string, 0, len(indices))
	for label, ifIndex := range indices {
		if label == "" || ifIndex <= 0 {
			return nil
		}
		labels = append(labels, label)
	}
	slices.SortFunc(labels, func(a, b string) int {
		return cmp.Compare(indices[a], indices[b])
	})
	numbers := make(map[string]int32, len(labels))
	for i, label := range labels {
		if i > 0 && indices[labels[i-1]] == indices[label] {
			return nil
		}
		numbers[label] = int32(i + 1)
	}
	return numbers
}

func bridgePortsMIB(indices, numbers map[string]int32) []mibInstance {
	if len(numbers) == 0 {
		return nil
	}
	values := []mibInstance{instance(dot1dBaseNumPorts, 0, Integer, int32(len(numbers)))}
	for label, number := range numbers {
		values = append(values,
			instance(dot1dBasePort, number, Integer, number),
			instance(dot1dBasePortIfIndex, number, Integer, indices[label]),
		)
	}
	return sortedInstances(values)
}

// bridgeFDBMIB collapses learned unicast rows by MAC address (RFC 4363
// §3.4.3.3). When several ports qualify, select the lowest exposed bridge port.
func bridgeFDBMIB(entries []switches.MACEntry, numbers map[string]int32) []mibInstance {
	if len(numbers) == 0 {
		return nil
	}
	ports := make(map[[6]byte]int32)
	for _, entry := range entries {
		port := numbers[entry.Port]
		if port == 0 || !(strings.EqualFold(entry.Type, "dynamic") || strings.EqualFold(entry.Type, "learned")) {
			continue
		}
		mac, err := net.ParseMAC(entry.Address)
		if err != nil || len(mac) != 6 || mac[0]&1 != 0 {
			continue
		}
		address := [6]byte(mac)
		if address == [6]byte{} {
			continue
		}
		if existing := ports[address]; existing == 0 || port < existing {
			ports[address] = port
		}
	}
	values := make([]mibInstance, 0, len(ports)*3)
	for address, port := range ports {
		var index [6]uint32
		for i, octet := range address {
			index[i] = uint32(octet)
		}
		values = append(values,
			topologyInstance(dot1dTpFdbAddress, index[:], OctetString, string(address[:])),
			topologyInstance(dot1dTpFdbPort, index[:], Integer, port),
			topologyInstance(dot1dTpFdbStatus, index[:], Integer, int32(3)), // learned(3)
		)
	}
	return sortedInstances(values)
}

// staticVLANMIB accepts a driver's explicitly static membership table.
func staticVLANMIB(entries []switchclient.VLAN, numbers map[string]int32) []mibInstance {
	if len(numbers) == 0 {
		return nil
	}
	counts := make(map[int]int, len(entries))
	for _, vlan := range entries {
		counts[vlan.ID]++
	}
	var values []mibInstance
	for _, vlan := range entries {
		if vlan.ID < 1 || vlan.ID > maxVLANID || counts[vlan.ID] != 1 {
			continue
		}
		egress, untagged, ok := vlanPortLists(vlan, numbers)
		if !ok {
			continue
		}
		values = append(values,
			instance(dot1qVlanStaticEgressPorts, int32(vlan.ID), OctetString, egress),
			instance(dot1qVlanStaticUntaggedPorts, int32(vlan.ID), OctetString, untagged),
		)
		if vlan.Name != "" && len(vlan.Name) <= 32 && utf8.ValidString(vlan.Name) {
			values = append(values, instance(dot1qVlanStaticName, int32(vlan.ID), OctetString, vlan.Name))
		}
	}
	return sortedInstances(values)
}

func portPVIDMIB(entries []switches.PortVLAN, numbers map[string]int32) []mibInstance {
	counts := make(map[string]int, len(entries))
	for _, entry := range entries {
		counts[entry.Port]++
	}
	var values []mibInstance
	for _, entry := range entries {
		port, ok := numbers[entry.Port]
		if ok && counts[entry.Port] == 1 && entry.PVID >= 1 && entry.PVID <= maxVLANID {
			values = append(values, instance(dot1qPvid, port, Gauge32, uint32(entry.PVID)))
		}
	}
	return sortedInstances(values)
}

func spanningTreeMIB(tree switches.STPStatus, numbers map[string]int32) []mibInstance {
	if !tree.Enabled {
		return nil
	}
	var values []mibInstance
	if root, err := net.ParseMAC(tree.RootBridgeID); err == nil && len(root) == 8 && [8]byte(root) != [8]byte{} {
		values = append(values, instance(dot1dStpRoot, 0, OctetString, string(root)))
	}
	if tree.RootPathCost != nil && *tree.RootPathCost <= math.MaxInt32 {
		values = append(values, instance(dot1dStpRootCost, 0, Integer, int32(*tree.RootPathCost)))
	}
	if rootPort := numbers[tree.RootPort]; rootPort > 0 {
		values = append(values, instance(dot1dStpRootPort, 0, Integer, rootPort))
	}
	counts := make(map[string]int, len(tree.Ports))
	for _, entry := range tree.Ports {
		counts[entry.Port]++
	}
	states := [...]string{"", "disabled", "blocking", "listening", "learning", "forwarding", "broken"}
	for _, entry := range tree.Ports {
		port, ok := numbers[entry.Port]
		state := slices.Index(states[:], strings.ToLower(strings.TrimSpace(entry.State)))
		if ok && counts[entry.Port] == 1 && state > 0 {
			values = append(values, instance(dot1dStpPortState, port, Integer, int32(state)))
		}
	}
	return sortedInstances(values)
}

func vlanPortLists(vlan switchclient.VLAN, numbers map[string]int32) (string, string, bool) {
	untagged := make([]byte, (len(numbers)+7)/8)
	for _, label := range vlan.Untagged {
		port, ok := numbers[label]
		if !ok {
			return "", "", false
		}
		n := port - 1
		untagged[n/8] |= 0x80 >> (n % 8)
	}
	egress := slices.Clone(untagged)
	for _, label := range vlan.Tagged {
		port, ok := numbers[label]
		if !ok {
			return "", "", false
		}
		n := port - 1
		bit := byte(0x80 >> (n % 8))
		if untagged[n/8]&bit != 0 {
			return "", "", false // The port is also explicitly untagged.
		}
		egress[n/8] |= bit
	}
	return string(egress), string(untagged), true
}

func lldpMIB(local switches.LLDPLocal) []mibInstance {
	var values []mibInstance
	if name := local.SystemName; name != "" && len(name) <= 255 && utf8.ValidString(name) {
		values = append(values, instance(lldpLocSysName, 0, OctetString, name))
	}
	if description := local.SystemDescription; description != "" && len(description) <= 255 && utf8.ValidString(description) {
		values = append(values, instance(lldpLocSysDesc, 0, OctetString, description))
	}
	if mask, ok := lldpCapabilities(local.SupportedCapabilities); ok {
		values = append(values, instance(lldpLocSysCapSupported, 0, OctetString, mask))
	}
	if mask, ok := lldpCapabilities(local.EnabledCapabilities); ok {
		values = append(values, instance(lldpLocSysCapEnabled, 0, OctetString, mask))
	}
	return values
}

func lldpCapabilities(names []string) (string, bool) {
	if len(names) == 0 {
		return "", false // The facade does not distinguish missing from explicitly empty.
	}
	// IEEE 802.1AB-2005 LLDP-MIB BITS are ordered from the most significant bit.
	known := [...]string{"other", "repeater", "bridge", "wlan-access-point", "router", "telephone", "docsis-cable-device", "station"}
	var mask byte
	for _, name := range names {
		bit := slices.Index(known[:], strings.ToLower(name))
		if bit < 0 {
			return "", false
		}
		mask |= 0x80 >> bit
	}
	return string([]byte{mask}), true
}
