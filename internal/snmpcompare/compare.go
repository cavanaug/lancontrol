package main

import (
	"encoding/hex"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cavanaug/lancontrol/internal/switchclient"
	"github.com/cavanaug/lancontrol/internal/switches"
)

const (
	ifEntry     = ifRoot + ".2.1"
	ifXEntry    = ifXRoot + ".1"
	ifIndex     = ifEntry + ".1"
	ifDescr     = ifEntry + ".2"
	ifType      = ifEntry + ".3"
	ifMTU       = ifEntry + ".4"
	ifSpeed     = ifEntry + ".5"
	adminStatus = ifEntry + ".7"
	operStatus  = ifEntry + ".8"
	ifName      = ifXEntry + ".1"
	ifHighSpeed = ifXEntry + ".15"
	ifAlias     = ifXEntry + ".18"
	dot3Duplex  = etherRoot + ".1.19"
	sysUptime   = systemRoot + ".3.0"
)

type result struct {
	Object        string  `json:"object"`
	Key           string  `json:"key,omitempty"`
	NativeOID     string  `json:"native_oid,omitempty"`
	AdapterOID    string  `json:"adapter_oid,omitempty"`
	NativeASN1    string  `json:"native_asn1,omitempty"`
	AdapterASN1   string  `json:"adapter_asn1,omitempty"`
	NativeDriver  string  `json:"native_vs_driver,omitempty"`
	DriverAdapter string  `json:"driver_vs_adapter,omitempty"`
	NativeAdapter string  `json:"native_vs_adapter,omitempty"`
	NativeDelta   *uint64 `json:"native_delta,omitempty"`
	DriverDelta   *uint64 `json:"driver_delta,omitempty"`
	AdapterDelta  *uint64 `json:"adapter_delta,omitempty"`
	Status        string  `json:"status"`
	Reason        string  `json:"reason"`
}

type view struct {
	rows   map[string]binding
	byRoot samples
}

func newView(s samples) view {
	v := view{rows: make(map[string]binding), byRoot: s}
	for _, root := range roots {
		part := s[root]
		for _, b := range part.Rows {
			if b.Syntax != "exception" {
				v.rows[b.OID] = b
			}
		}
	}
	return v
}

func (v view) polled(oid string) bool {
	for _, root := range roots {
		if inSubtree(oid, root) {
			s, ok := v.byRoot[root]
			return ok && s.Error == ""
		}
	}
	return false
}

func (v view) when(oid string) time.Time {
	for _, root := range roots {
		if inSubtree(oid, root) {
			part := v.byRoot[root]
			if at, ok := part.IndividualGETAt[oid]; ok {
				return at
			}
			return part.At
		}
	}
	return time.Time{}
}

type comparison struct {
	c    capture
	n, a view
	r    []result
}

func compare(c capture) []result {
	m := comparison{c: c, n: newView(c.Native), a: newView(c.Adapter)}
	m.protocol()
	m.system()
	m.chassis()
	nativemap, adaptermap := map[string]int{}, map[string]int{}
	finalPorts := make(map[string]switchclient.InterfaceStatus, len(c.Driver.FinalPorts))
	for _, p := range c.Driver.FinalPorts {
		finalPorts[p.Port] = p
	}
	for _, p := range c.Driver.Ports {
		n, a := m.physicalIndex(p.Port)
		nativemap[p.Port], adaptermap[p.Port] = n, a
		m.interfaceRows(p, finalPorts[p.Port], n, a)
	}
	if len(c.Driver.Ports) == 0 {
		m.add("physical_ports", "", "inconclusive", "driver reported no physical interface rows")
	}
	m.topology(nativemap, adaptermap)
	m.counters(nativemap, adaptermap)
	return m.r
}

func (m *comparison) add(object, key, status, reason string) {
	m.r = append(m.r, result{Object: object, Key: key, Status: status, Reason: reason})
}

func (m *comparison) diagnostic(object, key, nOID, aOID string) result {
	return result{Object: object, Key: key, NativeOID: nOID, AdapterOID: aOID,
		NativeASN1: m.n.rows[nOID].Syntax, AdapterASN1: m.a.rows[aOID].Syntax,
		Status: "inconclusive", Reason: "one or more required observations are missing"}
}

func (m *comparison) value(object, key, nOID, aOID, syntax string, expected *string, stable bool) {
	r := m.diagnostic(object, key, nOID, aOID)
	defer func() { m.r = append(m.r, r) }()
	n, a := m.n.rows[nOID], m.a.rows[aOID]
	if n.Syntax != "" && a.Syntax != "" {
		r.NativeAdapter = equivalence(n.Syntax == a.Syntax && n.Value == a.Value)
	}
	if expected == nil {
		r.Status, r.Reason = "unsupported", "no comparable typed driver value"
		return
	}
	if !stable {
		r.Reason = "state changed or sampling skew exceeded the configured limit"
		return
	}
	nMatch, aMatch := n.Syntax == syntax && n.Value == *expected, a.Syntax == syntax && a.Value == *expected
	if n.Syntax != "" {
		r.NativeDriver = equivalence(nMatch)
	}
	if a.Syntax != "" {
		r.DriverAdapter = equivalence(aMatch)
	}
	switch {
	case nMatch && aMatch:
		r.Status, r.Reason = "match", "all three paths agree in the defined units and ASN.1 type"
	case a.Syntax != "" && !aMatch:
		r.Status, r.Reason = "adapter_defect", "adapter's typed value differs from the qualified driver observation"
	case nMatch && aOID != "" && m.a.polled(aOID):
		r.Status, r.Reason = "adapter_defect", "native agrees with the typed driver; adapter value is missing or differs"
	case n.Syntax == "" && nOID != "" && m.n.polled(nOID):
		r.Status, r.Reason = "unsupported", "native object absent from the sampled read view"
	case n.Syntax != syntax:
		r.Reason = "native response uses the wrong ASN.1 type; driver comparison is not conclusive"
	case aMatch:
		r.Reason = "native differs from driver and adapter; validate vendor semantics before attributing a driver defect"
	}
}

func equivalence(match bool) string {
	if match {
		return "match"
	}
	return "different"
}

func octets(text string) string { return hex.EncodeToString([]byte(text)) }

func idx(column string, index int) string {
	if index <= 0 {
		return ""
	}
	return column + "." + strconv.Itoa(index)
}

func (m *comparison) skew(nOID, aOID string) bool {
	n, a := m.n.when(nOID), m.a.when(aOID)
	return !n.IsZero() && !a.IsZero() && n.Sub(a).Abs() <= m.c.MaxSkew
}

func (v view) indexByName(name string) int {
	return v.indexFor(name, ifName)
}

func (v view) indexFor(name, column string) int {
	index := 0
	for oid, b := range v.rows {
		if b.Syntax != "OCTET STRING" || b.Value != octets(name) {
			continue
		}
		suffix, ok := strings.CutPrefix(oid, column+".")
		if !ok {
			continue
		}
		i, err := strconv.Atoi(suffix)
		if err != nil || i < 1 || index != 0 {
			return 0
		}
		index = i
	}
	return index
}

func (m *comparison) physicalIndex(port string) (int, int) {
	n, a := m.n.indexByName(port), m.a.indexByName(port)
	if p, ok := m.c.PortMap[port]; ok {
		label := m.n.rows[idx(ifName, p.NativeIfIndex)]
		if label.Value == "" {
			label = m.n.rows[idx(ifDescr, p.NativeIfIndex)]
		}
		n = 0
		if label.Syntax == "OCTET STRING" && label.Value == octets(p.NativeName) {
			n = p.NativeIfIndex
		}
	}
	if !m.n.validIndex(n) {
		n = 0
	}
	if !m.a.validIndex(a) {
		a = 0
	}
	return n, a
}

func (v view) validIndex(i int) bool {
	n, ok := number(v.rows[idx(ifIndex, i)], "INTEGER", 31)
	return ok && i > 0 && int(n) == i
}

func (m *comparison) system() {
	system := m.c.Driver.System
	for _, f := range []struct {
		label, oid string
		val        *string
	}{
		{"sysName", systemRoot + ".5.0", field(system.Settings, "name")},
		{"sysContact", systemRoot + ".4.0", field(system.Settings, "contact")},
		{"sysLocation", systemRoot + ".6.0", field(system.Settings, "location")},
	} {
		m.value(f.label, "", f.oid, f.oid, "OCTET STRING", f.val, true)
	}
	if d := m.c.Device; m.n.rows[systemRoot+".1.0"].Syntax == "OCTET STRING" &&
		m.a.rows[systemRoot+".1.0"].Syntax == "OCTET STRING" &&
		m.a.rows[systemRoot+".1.0"].Value == octets(strings.Join(strings.Fields(d.Brand+" "+d.Model+" "+d.Firmware), " ")) {
		r := m.diagnostic("sysDescr", "", systemRoot+".1.0", systemRoot+".1.0")
		r.Status, r.Reason = "expected_difference", "adapter describes authenticated model and firmware; native text is vendor-defined"
		m.r = append(m.r, r)
	} else {
		text := octets(strings.Join(strings.Fields(m.c.Device.Brand+" "+m.c.Device.Model+" "+m.c.Device.Firmware), " "))
		m.value("sysDescr", "", systemRoot+".1.0", systemRoot+".1.0", "OCTET STRING", &text, true)
	}
	m.value("sysObjectID", "", systemRoot+".2.0", systemRoot+".2.0", "OID", nil, true)
	objectID := &m.r[len(m.r)-1]
	if system.ObjectID != "" && m.n.rows[objectID.NativeOID].Syntax == "OID" {
		objectID.NativeDriver = equivalence(m.n.rows[objectID.NativeOID].Value == "."+strings.TrimPrefix(system.ObjectID, "."))
	}
	r := m.diagnostic("sysUpTime", "", sysUptime, sysUptime)
	if _, nOK := number(m.n.rows[sysUptime], "Timeticks", 32); nOK {
		if _, aOK := number(m.a.rows[sysUptime], "Timeticks", 32); aOK {
			r.Status, r.Reason = "expected_difference", "native and virtual SNMP agents have independent uptime"
		}
	}
	m.r = append(m.r, r)
	count := strconv.Itoa(len(m.c.Driver.Ports))
	m.value("ifNumber", "", ifRoot+".1.0", ifRoot+".1.0", "INTEGER", &count, true)
	r = m.r[len(m.r)-1]
	if r.DriverAdapter == "match" && r.NativeDriver == "different" {
		nativeCount, valid := number(m.n.rows[r.NativeOID], "INTEGER", 31)
		nativeRows, mapped := 0, 0
		for oid, row := range m.n.rows {
			if _, ok := strings.CutPrefix(oid, ifIndex+"."); ok && row.Syntax == "INTEGER" && oid == ifIndex+"."+row.Value {
				nativeRows++
			}
		}
		for _, p := range m.c.Driver.Ports {
			if n, _ := m.physicalIndex(p.Port); n > 0 {
				mapped++
			}
		}
		if valid && nativeCount == uint64(nativeRows) && nativeRows > mapped && mapped == len(m.c.Driver.Ports) {
			r.Status, r.Reason = "expected_difference", "native includes indexed rows beyond the fully mapped physical inventory"
			m.r[len(m.r)-1] = r
		}
	}
}

func field(s *switches.SystemSettings, name string) *string {
	if s == nil {
		return nil
	}
	var p *string
	switch name {
	case "name":
		p = s.Name
	case "contact":
		p = s.Contact
	case "location":
		p = s.Location
	}
	if p == nil {
		return nil
	}
	return new(octets(*p))
}

func (m *comparison) interfaceRows(p, final switchclient.InterfaceStatus, n, a int) {
	r := m.diagnostic("ifIndex", p.Port, idx(ifIndex, n), idx(ifIndex, a))
	if native, ok := number(m.n.rows[r.NativeOID], "INTEGER", 31); ok && int(native) == n {
		if adapter, ok := number(m.a.rows[r.AdapterOID], "INTEGER", 31); ok && int(adapter) == a {
			r.Status, r.Reason = "expected_difference", "indices are agent-local; both rows identify the mapped physical port"
			if a == n {
				r.Status = "match"
			}
		}
	}
	m.r = append(m.r, r)
	for _, column := range []struct{ label, prefix string }{{"ifName", ifName}, {"ifDescr", ifDescr}} {
		r := m.diagnostic(column.label, p.Port, idx(column.prefix, n), idx(column.prefix, a))
		if (r.AdapterASN1 != "" || m.a.polled(r.AdapterOID)) &&
			(r.AdapterASN1 != "OCTET STRING" || m.a.rows[r.AdapterOID].Value != octets(p.Port)) {
			r.Status, r.Reason = "adapter_defect", "adapter label does not match mapped driver port"
		} else if m.n.rows[r.NativeOID].Syntax == "OCTET STRING" && r.AdapterASN1 == "OCTET STRING" {
			r.Status, r.Reason = "expected_difference", "native port label and driver label can use different spellings"
			if m.n.rows[r.NativeOID].Value == octets(p.Port) {
				r.Status = "match"
			}
		}
		m.r = append(m.r, r)
	}
	m.value("ifType", p.Port, idx(ifType, n), idx(ifType, a), "INTEGER", new("6"), true)
	m.value("ifAdminStatus", p.Port, idx(adminStatus, n), idx(adminStatus, a), "INTEGER", state(p.Enabled), true)
	nOID, aOID := idx(operStatus, n), idx(operStatus, a)
	stable := final.Port == p.Port && p.LinkUp != nil && final.LinkUp != nil &&
		*p.LinkUp == *final.LinkUp
	m.value("ifOperStatus", p.Port, nOID, aOID, "INTEGER", state(p.LinkUp), stable && m.skew(nOID, aOID))
	var speed, highSpeed, duplex *string
	if p.LinkUp != nil && *p.LinkUp {
		if mbps, negotiatedDuplex := negotiatedRate(p.Negotiated); mbps > 0 {
			speed = new(strconv.FormatUint(min(mbps*1_000_000, math.MaxUint32), 10))
			highSpeed = new(strconv.FormatUint(mbps, 10))
			duplex = negotiatedDuplex
		}
	}
	stableRate := stable && p.Negotiated == final.Negotiated
	nOID, aOID = idx(ifSpeed, n), idx(ifSpeed, a)
	m.value("ifSpeed", p.Port, nOID, aOID, "Gauge32", speed, stableRate && m.skew(nOID, aOID))
	nOID, aOID = idx(ifHighSpeed, n), idx(ifHighSpeed, a)
	m.value("ifHighSpeed", p.Port, nOID, aOID, "Gauge32", highSpeed, stableRate && m.skew(nOID, aOID))
	nOID, aOID = idx(dot3Duplex, n), idx(dot3Duplex, a)
	m.value("dot3StatsDuplexStatus", p.Port, nOID, aOID, "INTEGER", duplex, stableRate && m.skew(nOID, aOID))
	var alias *string
	if p.Description != nil {
		alias = new(octets(*p.Description))
	}
	m.value("ifAlias", p.Port, idx(ifAlias, n), idx(ifAlias, a), "OCTET STRING", alias, true)
	m.value("ifMtu", p.Port, idx(ifMTU, n), idx(ifMTU, a), "INTEGER", nil, true)
}

func state(up *bool) *string {
	if up == nil {
		return nil
	}
	if *up {
		return new("1")
	}
	return new("2")
}

var rate = regexp.MustCompile(`(?i)^(\d+(?:\.\d+)?)\s*(g(?:bps|be)?|m(?:bps)?)?(?:[\s/-]*(full|half)(?:\s+duplex)?)?$`)

func negotiatedRate(text string) (uint64, *string) {
	parts := rate.FindStringSubmatch(strings.TrimSpace(text))
	if parts == nil {
		return 0, nil
	}
	value, err := strconv.ParseFloat(parts[1], 64)
	if strings.HasPrefix(strings.ToLower(parts[2]), "g") {
		value *= 1000
	}
	if err != nil || value <= 0 || value > math.MaxUint32 || value != math.Trunc(value) {
		return 0, nil
	}
	var duplex *string
	switch strings.ToLower(parts[3]) {
	case "half":
		duplex = new("2")
	case "full":
		duplex = new("3")
	}
	return uint64(value), duplex
}

func number(b binding, syntax string, bits int) (uint64, bool) {
	n, err := strconv.ParseUint(b.Value, 10, bits)
	return n, err == nil && b.Syntax == syntax
}

func (m *comparison) protocol() {
	for _, ep := range []struct {
		name string
		data samples
	}{{"native", m.c.Native}, {"adapter", m.c.Adapter}} {
		for _, root := range roots {
			part, ok := ep.data[root]
			status, reason := "inconclusive", "walk sample missing or failed"
			if ok && part.Error == "" {
				status, reason = "match", "numeric OIDs stayed in subtree and increased lexicographically"
				if len(part.Rows) == 0 || part.Rows[0].Syntax == "exception" {
					status, reason = "unsupported", "walk returned no objects in the read view"
				}
			}
			if len(part.Rows) > 0 && part.Error != "" {
				reason = "walk did not complete; " + part.Error + "; validated individual observations were retained"
			}
			if (part.Error == "invalid_response" || part.Error == "non_increasing_oid") && ep.name == "adapter" {
				status, reason = "adapter_defect", "walk returned invalid, untyped, duplicate or out-of-subtree output"
			}
			m.add("GETBULK_walk", ep.name+":"+root, status, reason)
		}
		get := ep.data["GET"]
		next := ep.data["GETNEXT"]
		end := ep.data["GETBULK"]
		probe := end.RequestedOID
		if probe == "" {
			probe = endOfMIBProbe
		}
		tests := []struct {
			name, oid string
			ok        bool
		}{
			{"GET_scalar", sysUptime, slices.ContainsFunc(get.Rows, func(b binding) bool {
				_, ok := number(b, "Timeticks", 32)
				return b.OID == sysUptime && ok
			})},
			{"GET_missing_instance", ifIndex + ".0", slices.ContainsFunc(get.Rows, func(b binding) bool {
				return b.OID == ifIndex+".0" && b.Syntax == "exception" && (b.Value == "noSuchInstance" || ep.name == "native" && b.Value == "noSuchObject")
			})},
			{"GETNEXT_walk", ifRoot, next.Error == "" && len(next.Rows) > 0 && next.Rows[0].Syntax != "exception"},
			{"GETBULK_termination", probe, end.Error == "" && len(end.Rows) > 0 && !slices.ContainsFunc(end.Rows, func(b binding) bool {
				return b.OID != probe || b.Syntax != "exception" || b.Value != "endOfMibView"
			})},
		}
		for _, test := range tests {
			status, reason := "inconclusive", "probe missing or response did not establish expected behavior"
			if test.ok {
				status, reason = "match", "independent client observed expected protocol behavior"
			}
			m.add(test.name, ep.name+":"+test.oid, status, reason)
		}
		bulk := ep.data[ifRoot]
		if next.Error == "" && bulk.Error == "" && len(next.Rows) > 0 && len(bulk.Rows) > 0 {
			same := slices.EqualFunc(next.Rows, bulk.Rows, func(a, b binding) bool { return a.OID == b.OID })
			status, reason := "inconclusive", "independent walks returned different IF-MIB OID sets"
			if same {
				status, reason = "match", "GETNEXT and GETBULK returned the same numeric IF-MIB OID set"
			}
			m.add("walk_agreement", ep.name+":"+ifRoot, status, reason)
		}
	}
}
