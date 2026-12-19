package main

import (
	"encoding/hex"
	"fmt"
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
	basePort      = bridgeRoot + ".4.1.1"
	bridgeIndex   = bridgeRoot + ".4.1.2"
	stpRootID     = stpRoot + ".5.0"
	stpRootCost   = stpRoot + ".6.0"
	stpPortState  = stpRoot + ".15.1.3"
	entityParent  = entityRoot + ".1.4"
	entityClass   = entityRoot + ".1.5"
	entityFW      = entityRoot + ".1.9"
	entitySerial  = entityRoot + ".1.11"
	entityModel   = entityRoot + ".1.13"
	fdbEntry      = fdbRoot + ".1"
	staticName    = vlanRoot + ".3.1.1"
	staticEgress  = vlanRoot + ".3.1.2"
	staticUntag   = vlanRoot + ".3.1.4"
	currentEgress = vlanRoot + ".2.1.4"
	currentUntag  = vlanRoot + ".2.1.5"
	pvidColumn    = vlanRoot + ".5.1.1"
	remoteName    = lldpRemote + ".1.9"
	remotePort    = lldpRemote + ".1.7"
	remoteChassis = lldpRemote + ".1.5"
)

func (v view) bridgePort(ifIndex int) int {
	if ifIndex <= 0 {
		return 0
	}
	result := 0
	for oid, b := range v.rows {
		suffix, ok := strings.CutPrefix(oid, bridgeIndex+".")
		if !ok {
			continue
		}
		i, valid := number(b, "INTEGER", 31)
		if !valid || int(i) != ifIndex {
			continue
		}
		port, err := strconv.Atoi(suffix)
		if err != nil || port <= 0 || result != 0 {
			return 0
		}
		base, baseOK := number(v.rows[idx(basePort, port)], "INTEGER", 31)
		if !baseOK || int(base) != port {
			return 0
		}
		result = port
	}
	return result
}

func (v view) chassisIndex() int {
	chassis := 0
	for oid, row := range v.rows {
		suffix, ok := strings.CutPrefix(oid, entityClass+".")
		if !ok || row.Syntax != "INTEGER" || row.Value != "3" {
			continue
		}
		index, err := strconv.ParseInt(suffix, 10, 32)
		if err != nil || index <= 0 {
			continue
		}
		parent, valid := number(v.rows[idx(entityParent, int(index))], "INTEGER", 31)
		if !valid || parent != 0 {
			continue
		}
		if chassis != 0 {
			return 0
		}
		chassis = int(index)
	}
	return chassis
}

func (m *comparison) chassis() {
	serial := m.c.Driver.System.SerialNumber
	if strings.TrimSpace(serial) == "" || len(serial) > 32 || !utf8.ValidString(serial) {
		return
	}
	n, a := m.n.chassisIndex(), m.a.chassisIndex()
	for _, field := range []struct{ label, column, value string }{
		{"entPhysicalSerialNum", entitySerial, serial},
		{"entPhysicalModelName", entityModel, m.c.Device.Model},
		{"entPhysicalFirmwareRev", entityFW, m.c.Device.Firmware},
	} {
		if field.value != "" && len(field.value) <= 255 && utf8.ValidString(field.value) {
			expected := octets(field.value)
			m.value(field.label, "", idx(field.column, n), idx(field.column, a), "OCTET STRING", &expected, true)
		}
	}
}

func (m *comparison) topology(nmap, amap map[string]int) {
	nb, ab := make(map[string]int), make(map[string]int)
	for _, p := range m.c.Driver.Ports {
		port := p.Port
		nb[port], ab[port] = m.n.bridgePort(nmap[port]), m.a.bridgePort(amap[port])
		r := m.diagnostic("dot1dBasePortIfIndex", port, idx(bridgeIndex, nb[port]), idx(bridgeIndex, ab[port]))
		if nb[port] > 0 && ab[port] > 0 {
			r.Status, r.Reason = "expected_difference", "bridge-port numbers are agent-local; both reference the mapped physical interface"
			if nb[port] == ab[port] {
				r.Status = "match"
			}
		} else if nb[port] > 0 && amap[port] > 0 && m.a.polled(bridgeIndex) {
			r.Status, r.Reason = "adapter_defect", "adapter is missing the mapped physical port in its bridge table"
		}
		m.r = append(m.r, r)
	}
	for _, p := range m.c.Driver.Interfaces {
		var expected *string
		if p.PVID != nil {
			expected = new(strconv.Itoa(*p.PVID))
		}
		m.value("dot1qPvid", p.Port, idx(pvidColumn, nb[p.Port]), idx(pvidColumn, ab[p.Port]), "Gauge32", expected, true)
		m.adapterGap("dot1qPvid", p.Port, "PVID absent from the captured adapter view")
	}
	m.spanningTree(nb, ab)
	m.vlans(nb, ab)
	m.fdb(nb, ab)
	m.lldp()
}

func (m *comparison) spanningTree(nb, ab map[string]int) {
	first, last := m.c.Driver.SpanningTree, m.c.Driver.FinalSpanningTree
	if first == nil || last == nil || m.c.Driver.Errors["spanning_tree"] != "" ||
		m.c.Driver.Errors["final_spanning_tree"] != "" || !first.Enabled {
		return
	}

	if root, err := net.ParseMAC(first.RootBridgeID); err == nil && len(root) == 8 && [8]byte(root) != [8]byte{} {
		finalRoot, _ := net.ParseMAC(last.RootBridgeID)
		value := octets(string(root))
		m.value("dot1dStpDesignatedRoot", "", stpRootID, stpRootID, "OCTET STRING", &value,
			last.Enabled && slices.Equal(root, finalRoot) && m.skew(stpRootID, stpRootID))
	}
	if cost := first.RootPathCost; cost != nil && *cost <= math.MaxInt32 {
		value := strconv.FormatUint(uint64(*cost), 10)
		m.value("dot1dStpRootCost", "", stpRootCost, stpRootCost, "INTEGER", &value,
			last.Enabled && last.RootPathCost != nil && *cost == *last.RootPathCost && m.skew(stpRootCost, stpRootCost))
	}
	before, after := stpStates(first.Ports), stpStates(last.Ports)
	for _, port := range m.c.Driver.Ports {
		if state := before[port.Port]; state != 0 {
			nOID, aOID := idx(stpPortState, nb[port.Port]), idx(stpPortState, ab[port.Port])
			value := strconv.Itoa(state)
			m.value("dot1dStpPortState", port.Port, nOID, aOID, "INTEGER", &value,
				last.Enabled && after[port.Port] == state && m.skew(nOID, aOID))
		}
	}
}

func stpStates(ports []switches.STPPort) map[string]int {
	codes := map[string]int{"disabled": 1, "blocking": 2, "listening": 3, "learning": 4, "forwarding": 5, "broken": 6}
	states := make(map[string]int, len(ports))
	for _, port := range ports {
		state := codes[strings.ToLower(strings.TrimSpace(port.State))]
		if _, duplicate := states[port.Port]; duplicate {
			state = 0
		}
		states[port.Port] = state
	}
	return states
}

func (m *comparison) adapterGap(label, key, reason string) {
	r := &m.r[len(m.r)-1]
	if r.Object == label && r.Key == key && r.AdapterASN1 == "" && r.AdapterOID != "" && m.a.polled(r.AdapterOID) {
		r.Status, r.Reason = "unsupported", reason
	}
}

func (m *comparison) vlans(nb, ab map[string]int) {
	// A generic configured VLAN does not prove static/effective membership
	// semantics. Only the dedicated static VLAN read supplies that baseline.
	ids := make(map[int]bool)
	for _, v := range m.c.Driver.VLANs {
		ids[v.ID] = true
	}
	statics := make(map[int]switchclient.VLAN)
	for _, v := range m.c.Driver.StaticVLANs {
		statics[v.ID] = v
		ids[v.ID] = true
	}
	var ordered []int
	for id := range ids {
		ordered = append(ordered, id)
	}
	slices.Sort(ordered)
	if len(ordered) == 0 {
		m.add("vlan_membership", "", "inconclusive", "driver reported no VLAN inventory")
	}
	for _, id := range ordered {
		vlan, qualified := statics[id]
		var name *string
		if vlan.Name != "" && len(vlan.Name) <= 32 && utf8.ValidString(vlan.Name) {
			name = new(octets(vlan.Name))
		}
		m.value("dot1qVlanStaticName", strconv.Itoa(id), idx(staticName, id), idx(staticName, id), "OCTET STRING", name, true)
		m.adapterGap("dot1qVlanStaticName", strconv.Itoa(id), "static VLAN name absent from the captured adapter view")
		for _, port := range m.c.Driver.Ports {
			key := fmt.Sprintf("%d/%s", id, port.Port)
			untag := slices.Contains(vlan.Untagged, port.Port)
			m.bitmap("dot1qVlanStaticEgressPorts", key, staticEgress, id, nb[port.Port], ab[port.Port], qualified, untag || slices.Contains(vlan.Tagged, port.Port))
			m.bitmap("dot1qVlanStaticUntaggedPorts", key, staticUntag, id, nb[port.Port], ab[port.Port], qualified, untag)
		}
		key := strconv.Itoa(id)
		for _, t := range []struct{ label, oid string }{
			{"dot1qVlanCurrentEgressPorts", currentEgress}, {"dot1qVlanCurrentUntaggedPorts", currentUntag},
		} {
			r := m.diagnostic(t.label, key, t.oid, t.oid)
			r.Status, r.Reason = "unsupported", "no qualified driver evidence for effective current membership"
			m.r = append(m.r, r)
		}
	}
}

func bitmapMember(b binding, bridge int) (bool, bool) {
	bytes, err := hex.DecodeString(b.Value)
	if b.Syntax != "OCTET STRING" || err != nil || bridge <= 0 || bridge > len(bytes)*8 {
		return false, false
	}
	return bytes[(bridge-1)/8]&(0x80>>((bridge-1)%8)) != 0, true
}

func (m *comparison) bitmap(label, key, column string, id, nb, ab int, qualified, expected bool) {
	oid := idx(column, id)
	r := m.diagnostic(label, key, oid, oid)
	n, nOK := bitmapMember(m.n.rows[oid], nb)
	a, aOK := bitmapMember(m.a.rows[oid], ab)
	switch {
	case !qualified:
		r.Status, r.Reason = "unsupported", "driver did not qualify this VLAN's static membership"
	case nOK && aOK && n == expected && a == expected:
		r.Status, r.Reason = "match", "decoded MSB-first membership agrees after bridge-port mapping"
	case aOK && a != expected || nOK && n == expected && m.a.polled(oid) && ab > 0 && !aOK:
		r.Status, r.Reason = "adapter_defect", "adapter bitmap is missing, too short, or differs from qualified static membership"
	case !nOK && m.n.polled(oid):
		r.Status, r.Reason = "unsupported", "native static membership is absent or lacks a mapped bit"
	}
	if qualified && nOK {
		r.NativeDriver = equivalence(n == expected)
	}
	if qualified && aOK {
		r.DriverAdapter = equivalence(a == expected)
	}
	if nOK && aOK {
		r.NativeAdapter = equivalence(n == a)
	}
	m.r = append(m.r, r)
}

func (m *comparison) fdb(nb, ab map[string]int) {
	learned := map[string]string{}
	for _, entry := range m.c.Driver.MAC {
		addr, err := net.ParseMAC(entry.Address)
		if err != nil || len(addr) != 6 || addr[0]&1 != 0 ||
			!(strings.EqualFold(entry.Type, "learned") || strings.EqualFold(entry.Type, "dynamic")) {
			continue
		}
		id := addr.String()
		if old, ok := learned[id]; ok && old != entry.Port {
			learned[id] = "" // VLAN-dependent destinations aren't equivalent to BRIDGE-MIB.
		} else {
			learned[id] = entry.Port
		}
	}
	var macs []string
	for address := range learned {
		macs = append(macs, address)
	}
	slices.Sort(macs)
	for i, mac := range macs {
		port := learned[mac]
		key := strconv.Itoa(i+1) + "/" + port
		r := m.diagnostic("dot1dTpFdbEntry", key, fdbEntry, fdbEntry)
		addr, _ := net.ParseMAC(mac)
		suffix := ""
		for _, b := range addr {
			suffix += "." + strconv.Itoa(int(b))
		}
		n := m.n.learns(suffix, addr, nb[port])
		a := m.a.learns(suffix, addr, ab[port])
		r.NativeOID, r.AdapterOID = fdbEntry+".2"+suffix, fdbEntry+".2"+suffix
		r.NativeASN1, r.AdapterASN1 = m.n.rows[r.NativeOID].Syntax, m.a.rows[r.AdapterOID].Syntax
		if n {
			r.NativeDriver = "match"
		}
		if a {
			r.DriverAdapter = "match"
		}
		if n && a && m.skew(fdbRoot, fdbRoot) {
			r.Status, r.Reason = "match", "typed learned address, MAC index bytes and mapped physical destination agree"
			r.NativeDriver, r.DriverAdapter, r.NativeAdapter = "match", "match", "match"
		} else {
			r.Reason = "FDB state is changing, VLAN-dependent, unavailable, or sampled outside the skew limit"
		}
		m.r = append(m.r, r)
	}
	if len(macs) == 0 {
		m.add("dot1dTpFdbEntry", "", "inconclusive", "driver did not report a comparable learned unicast address")
	}
	r := m.diagnostic("dot1qTpFdbEntry", "", qFDBRoot, qFDBRoot)
	r.Status, r.Reason = "unsupported", "adapter omits VLAN-aware FDB without qualified mapping evidence"
	m.r = append(m.r, r)
}

func (v view) learns(suffix string, addr net.HardwareAddr, bridge int) bool {
	port, valid := number(v.rows[fdbEntry+".2"+suffix], "INTEGER", 31)
	status, statusOK := number(v.rows[fdbEntry+".3"+suffix], "INTEGER", 32)
	address := v.rows[fdbEntry+".1"+suffix]
	return valid && int(port) == bridge && bridge > 0 && statusOK && status == 3 &&
		address.Syntax == "OCTET STRING" && address.Value == hex.EncodeToString(addr)
}

func (m *comparison) lldp() {
	local := m.c.Driver.Local
	for _, f := range []struct{ name, oid, value string }{
		{"lldpLocSysName", lldpLocal + ".3.0", local.SystemName},
		{"lldpLocSysDesc", lldpLocal + ".4.0", local.SystemDescription},
		{"lldpLocSysCapSupported", lldpLocal + ".5.0", lldpCaps(local.SupportedCapabilities)},
		{"lldpLocSysCapEnabled", lldpLocal + ".6.0", lldpCaps(local.EnabledCapabilities)},
	} {
		var wanted *string
		if f.value != "" {
			wanted = new(octets(f.value))
		}
		m.value(f.name, "", f.oid, f.oid, "OCTET STRING", wanted, true)
	}
	for _, neighbor := range m.c.Driver.Neighbors {
		port := neighbor.LocalPort
		mapping := m.c.PortMap[port]
		r := m.diagnostic("lldpRemEntry", port, remoteName, remoteName)
		if mapping.NativeLLDP == 0 || neighbor.SystemName == "" || neighbor.RemotePort == "" || neighbor.ChassisID == "" {
			r.Reason = "native LLDP local-port mapping or canonical neighbor fields unavailable"
		} else if oid := m.n.remote(mapping.NativeLLDP, neighbor.SystemName, neighbor.RemotePort, neighbor.ChassisID); oid != "" {
			r.NativeOID, r.NativeASN1 = oid, m.n.rows[oid].Syntax
			r.NativeDriver = "match"
			if m.a.polled(remoteName) {
				r.Status, r.Reason = "unsupported", "adapter does not expose remote LLDP"
				if oid := m.a.remote(mapping.AdapterLLDP, neighbor.SystemName, neighbor.RemotePort, neighbor.ChassisID); oid != "" && m.skew(remoteName, remoteName) {
					r.AdapterOID, r.AdapterASN1 = oid, m.a.rows[oid].Syntax
					r.Status, r.Reason = "match", "mapped LLDP neighbor agrees in all three paths"
					r.NativeAdapter, r.DriverAdapter = "match", "match"
				}
			}
		}
		m.r = append(m.r, r)
	}
	if len(m.c.Driver.Neighbors) == 0 {
		m.add("lldpRemEntry", "", "inconclusive", "no typed LLDP neighbor was captured")
	}
}

func (v view) remote(localPort int, name, port, chassis string) string {
	if localPort == 0 {
		return ""
	}
	match := ""
	for oid, row := range v.rows {
		suffix, ok := strings.CutPrefix(oid, remoteName)
		if !ok {
			continue
		}
		parts := oidArcs(".1.3" + suffix)
		remote := v.rows[remotePort+suffix]
		remoteID := v.rows[remoteChassis+suffix]
		if len(parts) == 5 && parts[3] == uint32(localPort) && parts[4] > 0 && parts[4] <= 2147483647 &&
			row.Syntax == "OCTET STRING" && remote.Syntax == "OCTET STRING" && remoteID.Syntax == "OCTET STRING" &&
			row.Value == octets(name) && remote.Value == octets(port) && chassisMatches(remoteID.Value, chassis) {
			if match != "" {
				return ""
			}
			match = oid
		}
	}
	return match
}

func chassisMatches(wire, id string) bool {
	mac, err := net.ParseMAC(id)
	return wire == octets(id) || err == nil && wire == hex.EncodeToString(mac)
}

func lldpCaps(labels []string) string {
	bits := map[string]byte{"other": 0x80, "repeater": 0x40, "bridge": 0x20, "wlan-access-point": 0x10,
		"router": 0x08, "telephone": 0x04, "docsis-cable-device": 0x02, "station-only": 0x01}
	var word byte
	for _, label := range labels {
		bit := bits[strings.ToLower(label)]
		if bit == 0 {
			return ""
		}
		word |= bit
	}
	if len(labels) == 0 {
		return ""
	}
	return string([]byte{word})
}
