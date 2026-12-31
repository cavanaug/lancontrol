package main

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cavanaug/lancontrol/internal/switchclient"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestWalkParsesTypesAndNumericOrdering(t *testing.T) {
	rows, err := parseResponse(strings.NewReader(`
.1.3.6.1.2.1.31.1.1.1.1.2 = Hex-STRING: 67 32
.1.3.6.1.2.1.31.1.1.1.1.10 = Hex-STRING: 67 31
30
.1.3.6.1.2.1.31.1.1.1.6.10 = Counter64: 18446744073709551615
.1.3.6.1.2.1.31.1.1.1.6.10 = No more variables left in this MIB View (It is past the end of the MIB tree)
`), ifXRoot, true)
	if err != nil || len(rows) != 3 || rows[1].Value != "673130" ||
		rows[2].Syntax != "Counter64" || rows[2].Value != "18446744073709551615" {
		t.Fatalf("typed walk: %#v, %v", rows, err)
	}
	for _, bad := range []string{
		".1.3.6.1.2.1.31.1.1.1.1.10 = STRING: a\n.1.3.6.1.2.1.31.1.1.1.1.2 = STRING: b",
		".1.3.6.1.2.1.2.2.1.1.2 = INTEGER: 2",
	} {
		if _, err := parseResponse(strings.NewReader(bad), ifXRoot, true); err == nil {
			t.Fatalf("accepted invalid walk: %s", bad)
		}
	}
}

func TestMalformedWalkRetainsOnlyValidatedPrefix(t *testing.T) {
	first := ifName + ".2 = STRING: port2\n"
	for _, malformed := range []string{
		ifName + ".3 = Hex-STRING: GG",
		ifName + ".3 = untyped",
		ifName + ".3 = No Such Instance currently exists at this OID",
		ifName + ".3 = No more variables left in this MIB View",
		ifName + ".1 = STRING: out of order",
	} {
		rows, err := parseResponse(strings.NewReader(first+malformed), ifXRoot, true)
		if err == nil || len(rows) != 1 || rows[0] != (binding{ifName + ".2", "OCTET STRING", octets("port2")}) {
			t.Errorf("malformed suffix %q: got %+v, %v", malformed, rows, err)
		}
	}
}

func TestDescriptionRequiresOctetStringEvenInPartialWalk(t *testing.T) {
	const sysDescr = ".1.3.6.1.2.1.1.1.0"
	c := capture{
		Device: switchclient.Device{Brand: "Test", Model: "Switch", Firmware: "1"},
		Driver: driverCapture{Ports: []switchclient.InterfaceStatus{{Port: "1"}}},
		Native: samples{systemRoot: {Rows: []binding{{sysDescr, "OCTET STRING", octets("Fixture agent")}}}},
		Adapter: samples{
			systemRoot: {Rows: []binding{{sysDescr, "INTEGER", octets("Test Switch 1")}}},
			ifRoot: {Rows: []binding{{idx(ifIndex, 1), "INTEGER", "1"},
				{idx(ifDescr, 1), "INTEGER", octets("1")}}, Error: "request_timeout"},
			ifXRoot: {Rows: []binding{{idx(ifName, 1), "OCTET STRING", octets("1")}}},
		},
	}
	rows := compare(c)
	for _, object := range []string{"sysDescr", "ifDescr"} {
		if !slices.ContainsFunc(rows, func(row result) bool {
			return row.Object == object && row.Status == "adapter_defect"
		}) {
			t.Errorf("%s accepted non-octet ASN.1 type", object)
		}
	}
}

func TestDuplexUsesItsOwnSampleTime(t *testing.T) {
	const root = ".1.3.6.1.2.1.10.7.2"
	oid := root + ".1.19.1"
	at := time.Unix(1000, 0)
	port := switchclient.InterfaceStatus{Port: "1", LinkUp: new(true), Negotiated: "1G Full"}
	observed := samples{
		ifRoot:  {Rows: []binding{{idx(ifIndex, 1), "INTEGER", "1"}}},
		ifXRoot: {Rows: []binding{{idx(ifName, 1), "OCTET STRING", octets("1")}}},
		root:    {At: at, Rows: []binding{{oid, "INTEGER", "3"}}},
	}
	c := capture{
		MaxSkew: time.Second,
		Driver:  driverCapture{Ports: []switchclient.InterfaceStatus{port}, FinalPorts: []switchclient.InterfaceStatus{port}},
		Native:  observed,
		Adapter: samples{ifRoot: observed[ifRoot], ifXRoot: observed[ifXRoot], root: observed[root]},
	}
	for _, want := range []string{"match", "inconclusive"} {
		if !slices.ContainsFunc(compare(c), func(row result) bool {
			return row.Object == "dot3StatsDuplexStatus" && row.NativeOID == oid && row.AdapterOID == oid && row.Status == want
		}) {
			t.Errorf("duplex comparison missing result %q", want)
		}
		c.Adapter[root] = observation{At: at.Add(2 * time.Second), Rows: observed[root].Rows}
	}
}

func TestSpanningTreeComparisonUsesEachAgentsBridgePort(t *testing.T) {
	const column = ".1.3.6.1.2.1.17.2.15.1.3"
	at := time.Unix(1000, 0)
	port := switchclient.InterfaceStatus{Port: "1"}
	tree := &switches.STPStatus{Enabled: true, Ports: []switches.STPPort{{Port: "1", State: "Forwarding"}}}
	observations := func(bridge int) samples {
		portNumber := idx(basePort, bridge)
		return samples{
			ifRoot:              {Rows: []binding{{idx(ifIndex, 1), "INTEGER", "1"}}},
			ifXRoot:             {Rows: []binding{{idx(ifName, 1), "OCTET STRING", octets("1")}}},
			bridgeRoot:          {Rows: []binding{{portNumber, "INTEGER", strconv.Itoa(bridge)}, {idx(bridgeIndex, bridge), "INTEGER", "1"}}},
			".1.3.6.1.2.1.17.2": {At: at, Rows: []binding{{idx(column, bridge), "INTEGER", "5"}}},
		}
	}
	c := capture{
		MaxSkew: time.Second,
		Driver:  driverCapture{Ports: []switchclient.InterfaceStatus{port}, SpanningTree: tree, FinalSpanningTree: tree},
		Native:  observations(4),
		Adapter: observations(2),
	}
	if !slices.ContainsFunc(compare(c), func(row result) bool {
		return row.Object == "dot1dStpPortState" && row.Status == "match" &&
			row.NativeOID == column+".4" && row.AdapterOID == column+".2"
	}) {
		t.Fatal("STP port state comparison did not use independent bridge-port maps")
	}
}

func TestSpanningTreeComparisonDesignatedRoot(t *testing.T) {
	const oid = ".1.3.6.1.2.1.17.2.5.0"
	const syntax = "OCTET STRING"
	const wire = "6000020000000010"
	const dotted = "6000.020000000010"
	const colon = "60:00:02:00:00:00:00:10"
	at := time.Unix(1000, 0)
	for _, tc := range []struct {
		name, first, last, want string
		adapterMissing          bool
	}{
		{name: "dotted then colon", first: dotted, last: colon, want: "match"},
		{name: "colon then dotted", first: colon, last: dotted, want: "match"},
		{name: "missing adapter value", first: dotted, last: colon, want: "adapter_defect", adapterMissing: true},
		{name: "changed priority octets", first: dotted, last: "6001.020000000010", want: "inconclusive"},
		{name: "invalid final value", first: dotted, last: "02:00:00:00:00:10", want: "inconclusive"},
		{name: "malformed first value", first: "6000.02000000001g", last: colon},
		{name: "zero first value", first: "0000.000000000000", last: colon},
		{name: "MAC only first value", first: "02:00:00:00:00:10", last: colon},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := capture{
				MaxSkew: time.Second,
				Driver: driverCapture{
					SpanningTree:      &switches.STPStatus{Enabled: true, RootBridgeID: tc.first},
					FinalSpanningTree: &switches.STPStatus{Enabled: true, RootBridgeID: tc.last},
				},
				Native:  samples{stpRoot: {At: at, Rows: []binding{{oid, syntax, wire}}}},
				Adapter: samples{stpRoot: {At: at, Rows: []binding{{oid, syntax, wire}}}},
			}
			if tc.adapterMissing {
				c.Adapter[stpRoot] = observation{At: at}
			}
			rows := compare(c)
			i := slices.IndexFunc(rows, func(row result) bool { return row.Object == "dot1dStpDesignatedRoot" })
			if tc.want == "" {
				if i >= 0 {
					t.Fatalf("unexpected result for %q: %+v", tc.first, rows[i])
				}
				return
			}
			if i < 0 {
				t.Fatalf("comparison omitted %s for %q then %q; want %s", oid, tc.first, tc.last, tc.want)
			}
			got := rows[i]
			if got.Status != tc.want || got.NativeOID != oid || got.AdapterOID != oid {
				t.Fatalf("comparison = %+v; want %s at %s", got, tc.want, oid)
			}
			if tc.want == "match" && (got.NativeASN1 != syntax || got.AdapterASN1 != syntax ||
				got.NativeDriver != "match" || got.DriverAdapter != "match" || got.NativeAdapter != "match") {
				t.Fatalf("comparison did not match exact %s %s in all three paths: %+v", syntax, wire, got)
			}
		})
	}
}

func TestChassisComparisonUsesTopLevelEntityInEachAgent(t *testing.T) {
	const root = ".1.3.6.1.2.1.47.1.1.1"
	const entry = root + ".1"
	const serial = "FIXTURE-SERIAL"
	observations := func(chassis int) samples {
		return samples{root: {Rows: []binding{
			{idx(entry+".4", chassis), "INTEGER", "0"},
			{idx(entry+".5", chassis), "INTEGER", "3"},
			{idx(entry+".11", chassis), "OCTET STRING", octets(serial)},
		}}}
	}
	c := capture{
		Driver:  driverCapture{System: switchclient.SystemInfo{SystemInfo: switches.SystemInfo{SerialNumber: serial}}},
		Native:  observations(101),
		Adapter: observations(1),
	}
	if !slices.ContainsFunc(compare(c), func(row result) bool {
		return row.Object == "entPhysicalSerialNum" && row.Status == "match" &&
			row.NativeOID == entry+".11.101" && row.AdapterOID == entry+".11.1"
	}) {
		t.Fatal("chassis serial comparison did not use independent entity indices")
	}
}

func TestBulkTerminationRequiresRequestedOID(t *testing.T) {
	const requested = ".1.3.6.1.2147483647"
	const beyondIEEE = ".1.3.2147483647"
	for _, tc := range []struct{ requestOID, replyOID, status string }{
		{requested, requested, "match"},
		{requested, ".2.1023.2147483647", "inconclusive"},
		{beyondIEEE, beyondIEEE, "match"},
		{beyondIEEE, requested, "inconclusive"},
	} {
		observed := observation{RequestedOID: tc.requestOID, Rows: []binding{{tc.replyOID, "exception", "endOfMibView"}}}
		c := capture{Adapter: samples{"GETBULK": observed}}
		if !slices.ContainsFunc(compare(c), func(r result) bool {
			return r.Object == "GETBULK_termination" && r.Key == "adapter:"+tc.requestOID && r.Status == tc.status
		}) {
			t.Errorf("endOfMibView with OID %s: want %s for probe %s", tc.replyOID, tc.status, tc.requestOID)
		}
	}
}

func TestIncompleteGETNEXTWalkRetainsRowsWithoutPassingProtocolCheck(t *testing.T) {
	c := capture{Native: samples{
		"GETNEXT": {Rows: []binding{{idx(ifIndex, 1), "INTEGER", "1"}}, Error: "request_timeout"},
	}}
	for _, row := range compare(c) {
		if row.Object == "GETNEXT_walk" && row.Key == "native:"+ifRoot {
			if row.Status != "inconclusive" {
				t.Fatalf("incomplete walk reported as %s", row.Status)
			}
			return
		}
	}
	t.Fatal("missing native GETNEXT walk result")
}

func TestCompareInterfaceStatusUsesIndependentIndices(t *testing.T) {
	port := switchclient.InterfaceStatus{Port: "g2", Enabled: new(true), LinkUp: new(false)}
	c := capture{
		Device: switchclient.Device{Model: "GS324T"},
		PortMap: map[string]portMapping{
			"g2": {NativeIfIndex: 102, NativeName: "port2"},
		},
		Driver: driverCapture{Ports: []switchclient.InterfaceStatus{port}, FinalPorts: []switchclient.InterfaceStatus{port}},
		Native: samples{
			ifRoot:  {Rows: []binding{{ifIndex + ".102", "INTEGER", "102"}, {adminStatus + ".102", "INTEGER", "1"}}},
			ifXRoot: {Rows: []binding{{ifName + ".102", "OCTET STRING", "706f727432"}}},
		},
		Adapter: samples{
			ifRoot:  {Rows: []binding{{ifIndex + ".9", "INTEGER", "9"}, {adminStatus + ".9", "INTEGER", "2"}}},
			ifXRoot: {Rows: []binding{{ifName + ".9", "OCTET STRING", "6732"}}},
		},
	}
	findAdmin := func(c capture) result {
		for _, row := range compare(c) {
			if row.Object == "ifAdminStatus" && row.Key == "g2" {
				return row
			}
		}
		t.Fatal("missing ifAdminStatus report")
		return result{}
	}
	row := findAdmin(c)
	if row.Status != "adapter_defect" || row.NativeOID != adminStatus+".102" || row.AdapterOID != adminStatus+".9" {
		t.Fatalf("wrong report row: %+v", row)
	}
	partial := c.Native[ifRoot]
	partial.Error = "walk_incomplete"
	c.Native[ifRoot] = partial
	if row := findAdmin(c); row.NativeDriver != "match" || row.Status != "adapter_defect" {
		t.Fatalf("verified values were discarded because the rest of the walk did not complete: %+v", row)
	}
	c.Native = nil
	if row := findAdmin(c); row.Status != "adapter_defect" || row.DriverAdapter != "different" {
		t.Fatalf("unavailable native observation hid a driver-to-adapter mismatch: %+v", row)
	}
}

func TestInterfaceStatusUsesDirectGETTimeAfterIncompleteWalk(t *testing.T) {
	start := time.Unix(1000, 0)
	const port = "1"
	oper := idx(operStatus, 1)
	p := switchclient.InterfaceStatus{Port: port, LinkUp: new(true)}
	base := observation{At: start, Rows: []binding{{idx(ifIndex, 1), "INTEGER", "1"}, {oper, "INTEGER", "1"}}}
	label := observation{Rows: []binding{{idx(ifName, 1), "OCTET STRING", "31"}}}
	c := capture{
		MaxSkew: time.Second,
		Driver:  driverCapture{Ports: []switchclient.InterfaceStatus{p}, FinalPorts: []switchclient.InterfaceStatus{p}},
		Native:  samples{ifRoot: base, ifXRoot: label},
		Adapter: samples{ifRoot: base, ifXRoot: label},
	}
	recovered := c.Native[ifRoot]
	recovered.Error = "request_timeout"
	recovered.IndividualGETAt = map[string]time.Time{oper: start.Add(2 * time.Second)}
	c.Native[ifRoot] = recovered
	for _, row := range compare(c) {
		if row.Object == "ifOperStatus" && row.Key == port {
			if row.Status != "inconclusive" {
				t.Fatalf("late direct GET was treated as simultaneous with the walk: %+v", row)
			}
			return
		}
	}
	t.Fatal("missing ifOperStatus report")
}

func TestLinkRateUsesItsOwnSampleTime(t *testing.T) {
	start := time.Unix(1000, 0)
	p := switchclient.InterfaceStatus{Port: "1", LinkUp: new(true), Negotiated: "2500 Mbps"}
	base := observation{At: start, Rows: []binding{
		{idx(ifIndex, 1), "INTEGER", "1"}, {idx(operStatus, 1), "INTEGER", "1"},
	}}
	oid := idx(ifHighSpeed, 1)
	label := observation{At: start, Rows: []binding{
		{idx(ifName, 1), "OCTET STRING", "31"}, {oid, "Gauge32", "2500"},
	}}
	for _, tc := range []struct {
		name string
		at   time.Time
		want string
	}{
		{"within_limit", start.Add(time.Second), "match"},
		{"late_rate", start.Add(2 * time.Second), "inconclusive"},
		{"missing_time", time.Time{}, "inconclusive"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			nativeLabel := label
			nativeLabel.IndividualGETAt = map[string]time.Time{oid: tc.at}
			c := capture{
				MaxSkew: time.Second,
				Driver:  driverCapture{Ports: []switchclient.InterfaceStatus{p}, FinalPorts: []switchclient.InterfaceStatus{p}},
				Native:  samples{ifRoot: base, ifXRoot: nativeLabel},
				Adapter: samples{ifRoot: base, ifXRoot: label},
			}
			for _, row := range compare(c) {
				if row.Object == "ifHighSpeed" && row.Key == p.Port {
					if row.Status != tc.want {
						t.Fatalf("got %s, want %s: %+v", row.Status, tc.want, row)
					}
					return
				}
			}
			t.Fatal("missing ifHighSpeed report")
		})
	}
}

func TestReplayIndependentReferenceShapes(t *testing.T) {
	for _, tc := range []struct{ model, file, object, key, outcome string }{
		{"TEG-3102WS", "teg-3102ws.json", "ifHighSpeed", "9", "match"},
		{"TEG-3284WS", "teg-3284ws.json", "dot1qVlanStaticUntaggedPorts", "12/2", "match"},
		{"TEG-3284WS", "teg-3284ws.json", "dot1dTpFdbEntry", "1/2", "match"},
		{"GS324T", "gs324t.json", "ifAlias", "g1", "match"},
		{"GS324T", "gs324t.json", "lldpRemEntry", "g1", "unsupported"},
		{"GS324T", "gs324t-hardware.json", "ifAlias", "g3", "match"},
		{"GS324T", "gs324t-hardware.json", "dot1dBasePortIfIndex", "g3", "expected_difference"},
		{"GS308T", "gs308t-hardware.json", "ifName", "g4", "expected_difference"},
		{"GS308T", "gs308t-hardware.json", "ifHighSpeed", "g4", "match"},
		{"TEG-3102WS", "teg-3102ws-hardware.json", "ifAdminStatus", "2", "match"},
		{"TEG-3102WS", "teg-3102ws-hardware.json", "ifSpeed", "2", "match"},
		{"TEG-3102WS", "teg-3102ws-hardware.json", "ifAlias", "2", "inconclusive"},
		{"TEG-3284WS", "teg-3284ws-hardware.json", "ifSpeed", "11", "inconclusive"},
		{"TEG-3284WS", "teg-3284ws-hardware.json", "ifHighSpeed", "11", "match"},
	} {
		t.Run(tc.model+"/"+tc.object, func(t *testing.T) {
			var out bytes.Buffer
			if err := run([]string{"--replay", filepath.Join("testdata", tc.file)}, &out); err != nil {
				t.Fatal(err)
			}
			var r report
			if err := json.Unmarshal(out.Bytes(), &r); err != nil {
				t.Fatal(err)
			}
			if r.Evidence != "replay" || r.Device.Model != tc.model || !slices.ContainsFunc(r.Results, func(row result) bool {
				return row.Object == tc.object && row.Key == tc.key && row.Status == tc.outcome
			}) {
				t.Fatalf("unexpected replay evidence for %s %s", tc.object, tc.key)
			}
		})
	}
}

func TestHardwareReportRequiresOptIn(t *testing.T) {
	t.Setenv("SNMP_HARDWARE_TEST", "")
	for _, model := range []string{"TEG-3102WS", "GS308T"} {
		var out bytes.Buffer
		if err := run([]string{"--model", model}, &out); err == nil {
			t.Fatalf("accepted a %s live comparison without opt-in", model)
		}
		var r report
		if err := json.Unmarshal(out.Bytes(), &r); err != nil || r.Evidence != "unverified" || r.Device.Model != model {
			t.Fatalf("%s hardware report = %+v, %v", model, r, err)
		}
	}
}

func TestCounter32WrapRequiresContinuityEvidence(t *testing.T) {
	t0 := time.Unix(1000, 0)
	counter := ifEntry + ".14"
	build := func(at time.Time, tick, value, reset string) view {
		return newView(samples{
			systemRoot: {At: at, Rows: []binding{{sysUptime, "Timeticks", tick}}},
			ifRoot:     {At: at, Rows: []binding{{idx(counter, 1), "Counter32", value}}},
			ifXRoot:    {At: at, Rows: []binding{{idx(discontinuity, 1), "Timeticks", reset}}},
		})
	}
	first := build(t0, "100", "4294967294", "0")
	after := build(t0.Add(time.Second), "200", "3", "0")
	if delta, ok := sumDelta(first, after, []string{counter}, 1, "Counter32", 32); !ok || delta != 5 {
		t.Fatalf("counter wrap: %d, %t", delta, ok)
	}
	reset := build(t0.Add(time.Second), "200", "3", "150")
	if _, ok := sumDelta(first, reset, []string{counter}, 1, "Counter32", 32); ok {
		t.Fatal("counter reset was interpreted as a wrap")
	}
}

func TestCounterComparisonUsesTypedDiscardsNotBadPackets(t *testing.T) {
	firstAt := time.Unix(1000, 0)
	lastAt := firstAt.Add(5 * time.Second)
	oid := idx(ifEntry+".13", 1)
	sample := func(at time.Time, uptime, discards string) samples {
		return samples{
			systemRoot: {At: at, Rows: []binding{{sysUptime, "Timeticks", uptime}}},
			ifRoot:     {At: at, Rows: []binding{{oid, "Counter32", discards}}},
		}
	}
	row := func(discards uint32) switches.PortCounters {
		return switches.PortCounters{Port: "1", RXBad: 100, Traffic: &switches.TrafficCounters{
			In: switches.TrafficDirection{Discards: &discards},
		}}
	}
	first, last := sample(firstAt, "100", "30"), sample(lastAt, "600", "32")
	c := capture{
		MaxSkew: 10 * time.Second, Native: first, Adapter: first, NativeAfter: last, AdapterAfter: last,
		Driver: driverCapture{Started: firstAt, Finished: lastAt, Ports: []switchclient.InterfaceStatus{{Port: "1"}},
			Counters: []switches.PortCounters{row(30)}, FinalCounters: []switches.PortCounters{row(32)}},
	}
	m := comparison{c: c, n: newView(first), a: newView(first)}
	m.counters(map[string]int{"1": 1}, map[string]int{"1": 1})
	if !slices.ContainsFunc(m.r, func(r result) bool {
		return r.Object == "ifInDiscards" && r.Status == "match" && r.DriverDelta != nil && *r.DriverDelta == 2
	}) {
		t.Fatal("typed discard delta did not compare independently of bad packets")
	}
}
