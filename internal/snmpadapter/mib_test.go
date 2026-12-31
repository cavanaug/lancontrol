package snmpadapter

import (
	"strings"
	"testing"
	"time"

	"github.com/cavanaug/lancontrol/internal/switchclient"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestMIBReportsOnlyKnownPhysicalInterfaceValues(t *testing.T) {
	view := View{
		portsFresh:    true,
		countersFresh: true,
		ports: interfaceMIB([]switchclient.InterfaceStatus{
			{Port: "2", Enabled: new(false), LinkUp: new(true), Negotiated: "10G Full", Description: new("")},
			{Port: "10", Speed: "2.5G", LinkUp: new(false)},
		}, map[string]int32{"2": 2, "10": 10}),
	}
	for _, check := range []struct {
		oid    string
		syntax Syntax
		value  any
	}{
		{".1.3.6.1.2.1.2.1.0", Integer, int32(2)},               // ifNumber
		{".1.3.6.1.2.1.2.2.1.5.2", Gauge32, uint32(4294967295)}, // ifSpeed
		{".1.3.6.1.2.1.2.2.1.7.2", Integer, int32(2)},           // ifAdminStatus
		{".1.3.6.1.2.1.2.2.1.8.2", Integer, int32(1)},           // ifOperStatus
		{".1.3.6.1.2.1.2.2.1.8.10", Integer, int32(2)},
		{".1.3.6.1.2.1.31.1.1.1.15.2", Gauge32, uint32(10000)}, // ifHighSpeed
		{".1.3.6.1.2.1.31.1.1.1.18.2", OctetString, ""},        // ifAlias
	} {
		got := view.Get(check.oid)
		if got.Status != Found || got.Binding != (Binding{check.oid, check.syntax, check.value}) {
			t.Errorf("GET %s = %+v; want %v", check.oid, got, check.value)
		}
	}
	for _, oid := range []string{
		".1.3.6.1.2.1.2.2.1.5.10",     // configured speed is not negotiated
		".1.3.6.1.2.1.2.2.1.7.10",     // down link does not establish admin state
		".1.3.6.1.2.1.31.1.1.1.18.10", // unknown description
	} {
		if got := view.Get(oid); got.Status != NoSuchInstance {
			t.Errorf("GET %s = %+v; want noSuchInstance", oid, got)
		}
	}
	if got := view.Get(".1.3.6.1.2.1.2.2.1.10.2"); got.Status != NoSuchInstance {
		t.Fatalf("unreported octets: %+v", got)
	}
}

func TestEtherLikeDuplexRequiresAnOperationalObservation(t *testing.T) {
	view := View{
		portsFresh: true,
		ports: interfaceMIB([]switchclient.InterfaceStatus{
			{Port: "1", LinkUp: new(true), Negotiated: "2.5Gbps Full"},
			{Port: "2", LinkUp: new(true), Negotiated: "100 Mbps Half Duplex"},
			{Port: "3", LinkUp: new(true), Negotiated: "1G", Speed: "1G Full"},
			{Port: "4", LinkUp: new(false), Negotiated: "1G Full"},
		}, map[string]int32{"1": 1, "2": 2, "3": 3, "4": 4}),
	}
	const duplex = ".1.3.6.1.2.1.10.7.2.1.19."
	for oid, want := range map[string]int32{duplex + "1": 3, duplex + "2": 2} {
		if got := view.Get(oid); got.Status != Found || got.Binding != (Binding{oid, Integer, want}) {
			t.Errorf("GET %s = %+v, want duplex %d", oid, got, want)
		}
	}
	for _, oid := range []string{duplex + "3", duplex + "4"} {
		if got := view.Get(oid); got.Status != NoSuchInstance {
			t.Errorf("GET %s = %+v, want absent observation", oid, got)
		}
	}
}

func TestMIBWalkUsesNumericOIDOrderAndTerminates(t *testing.T) {
	view := View{
		portsFresh: true,
		ports: interfaceMIB([]switchclient.InterfaceStatus{
			{Port: "10"}, {Port: "2"},
		}, map[string]int32{"2": 2, "10": 10}),
	}
	next := view.Next("1.3.6.1.2.1.2.2.1.1")
	if next.Status != Found || next.Binding.OID != ".1.3.6.1.2.1.2.2.1.1.2" {
		t.Fatalf("first index = %+v; want .2", next)
	}
	next = view.Next(next.Binding.OID)
	if next.Status != Found || next.Binding.OID != ".1.3.6.1.2.1.2.2.1.1.10" {
		t.Fatalf("second index = %+v; want .10", next)
	}
	if got := view.Next(".1.3.6.1.2.1.47.1.1.1.1.13.1"); got.Status != EndOfView || got.Demand != 0 {
		t.Fatalf("end of view = %+v", got)
	}
}

func TestMIBDoesNotSkipAnUnavailableGroupDuringWalk(t *testing.T) {
	view := View{uptime: 123}
	got := view.Next(".1.3.6.1.2.1.1")
	if got.Status != Unavailable || got.Demand != IdentityGroup {
		t.Fatalf("walk before sysDescr = %+v", got)
	}
	got = view.Next(".1.3.6.1.2.1.1.2.0")
	if got.Status != Found || got.Binding.Value != uint32(123) || got.Demand != 0 {
		t.Fatalf("walk after sysObjectID = %+v", got)
	}
	got = view.Next(".1.3.6.1.2.1.1.6.0")
	if got.Status != Unavailable || got.Demand != PortGroup {
		t.Fatalf("walk from system to interfaces = %+v", got)
	}
}

func TestMIBSystemMetadataAndUptime(t *testing.T) {
	started := time.Unix(100, 0)
	device := switchclient.Device{Brand: "Vendor", Model: "Model", Firmware: "1.2"}
	view := View{
		identity:      identityMIB(device),
		identityFresh: true,
		systemFresh:   true,
		uptime:        uptimeTicks(started, started.Add(1250*time.Millisecond)),
		system: systemMIB(switchclient.SystemInfo{
			Device: device,
			SystemInfo: switches.SystemInfo{
				UptimeSeconds: new(uint64(9999)),
				Settings:      &switches.SystemSettings{Name: new("edge"), Location: new("")},
			},
		}),
	}
	for oid, want := range map[string]any{
		".1.3.6.1.2.1.1.1.0": "Vendor Model 1.2",
		".1.3.6.1.2.1.1.3.0": uint32(125),
		".1.3.6.1.2.1.1.5.0": "edge",
		".1.3.6.1.2.1.1.6.0": "",
	} {
		if got := view.Get(oid); got.Status != Found || got.Binding.Value != want {
			t.Errorf("GET %s = %+v; want %v", oid, got, want)
		}
	}
	if got := view.Get(".1.3.6.1.2.1.1.5"); got.Status != NoSuchInstance || got.Demand != 0 {
		t.Errorf("sysName without instance = %+v", got)
	}
	if got := view.Get(".1.3.6.1.2.1.1.2.0"); got.Status != NoSuchObject || got.Demand != 0 {
		t.Errorf("sysObjectID = %+v", got)
	}
	view.identityFresh = false
	if got := view.Get(".1.3.6.1.2.1.1.1.0"); got.Status != Unavailable || got.Demand != IdentityGroup {
		t.Errorf("fresh settings let an expired identity answer: %+v", got)
	}
}

func TestEntityMIBUsesReportedChassisIdentity(t *testing.T) {
	const entry = ".1.3.6.1.2.1.47.1.1.1.1."
	info := switchclient.SystemInfo{
		Device:     switchclient.Device{Model: "FixtureSwitch", Firmware: "1.2.3"},
		SystemInfo: switches.SystemInfo{SerialNumber: "TEST-SERIAL-01"},
	}
	view := View{systemFresh: true, system: systemMIB(info)}
	wantFirst := entry + "4.1"
	if got := view.Next(entry + "4"); got.Status != Found || got.Binding.OID != wantFirst {
		t.Fatalf("first ENTITY-MIB instance = %+v, want %s", got, wantFirst)
	}
	for _, want := range []Binding{
		{entry + "4.1", Integer, int32(0)},
		{entry + "5.1", Integer, int32(3)},
		{entry + "9.1", OctetString, "1.2.3"},
		{entry + "11.1", OctetString, "TEST-SERIAL-01"},
		{entry + "13.1", OctetString, "FixtureSwitch"},
	} {
		if got := view.Get(want.OID); got.Status != Found || got.Binding != want {
			t.Errorf("GET %s = %+v, want %+v", want.OID, got, want)
		}
	}
	for _, serial := range []string{"", " ", "\xff", strings.Repeat("a", 33)} {
		info.SerialNumber = serial
		view.system = systemMIB(info)
		if got := view.Get(entry + "5.1"); got.Status != NoSuchInstance {
			t.Errorf("GET chassis class without a reported serial: %+v", got)
		}
	}
}

func TestMIBTopologyExactLookupAndNumericWalk(t *testing.T) {
	indices := map[string]int32{"sfp": 9}
	numbering := bridgePortNumbers(indices)
	view := View{
		bridge: bridgeFDBMIB([]switches.MACEntry{{
			Address: "02:10:00:ab:ff:00", Port: "sfp", Type: "dynamic",
		}}, numbering),
		bridgeFresh: true,
		lldp:        lldpMIB(switches.LLDPLocal{SystemName: "edge"}),
		lldpFresh:   true,
	}
	valid := ".1.3.6.1.2.1.17.4.3.1.2.2.16.0.171.255.0"
	if got := view.Get(valid); got.Status != Found || got.Binding.Value != int32(1) {
		t.Fatalf("FDB MAC with trailing zero = %+v", got)
	}
	for _, invalid := range []string{
		".1.3.6.1.2.1.17.4.3.1.2.2.256.0.171.255.0",
		".1.3.6.1.2.1.17.7.1.4.3.1.2.1.12",
		".1.3.6.1.2.1.17.7.1.4.3.1.2.0",
	} {
		if got := view.Get(invalid); got.Status != NoSuchInstance || got.Demand != 0 {
			t.Errorf("invalid topology OID %s = %+v", invalid, got)
		}
	}
	if got := view.Next(".1.0"); got.Status != Found || got.Binding.OID != ".1.0.8802.1.1.2.1.3.3.0" {
		t.Fatalf("first LLDP successor = %+v", got)
	}
}
