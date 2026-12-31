package snmpdaemon

import (
	"net"
	"net/netip"
	"testing"

	"github.com/gosnmp/gosnmp"

	"github.com/cavanaug/lancontrol/internal/snmpadapter"
	"github.com/cavanaug/lancontrol/internal/snmpadapter/config"
)

func TestIPv6LoopbackUDPWireV2cAndV3(t *testing.T) {
	// Skip gracefully only if the host has no IPv6 loopback interface.
	probe, err := net.ListenPacket("udp6", "[::1]:0")
	if err != nil {
		t.Skipf("IPv6 loopback unavailable on host: %v", err)
	}
	probe.Close()

	observer := &readObserver{}
	user := monitorUser()
	target := config.Target{
		ID:      "ipv6-fixture",
		Listen:  netip.MustParseAddrPort("[::1]:0"),
		SNMP:    config.SNMP{Community: "public", Users: []config.User{user}},
		Refresh: snmpadapter.DefaultRefreshOptions(),
	}
	ep, err := openEndpoint(t.Context(), t.TempDir(), 32473, target, observer)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- ep.server.ServeForever() }()
	t.Cleanup(func() {
		if err := ep.close(); err != nil {
			t.Error(err)
		}
		if err := <-done; err != nil {
			t.Error(err)
		}
	})

	addr := ep.server.Address().(*net.UDPAddr)
	if addr.IP.To4() != nil || !addr.IP.IsLoopback() {
		t.Fatalf("expected IPv6 loopback listener, got %s", addr.String())
	}

	// 1. SNMPv2c mixed GET over UDP6 ([::1]) — verifies TimeTicks, NoSuchInstance, NoSuchObject.
	v2 := &gosnmp.GoSNMP{
		Version:   gosnmp.Version2c,
		Community: "public",
		Transport: "udp6",
	}
	initClient(t, ep, v2)
	pkt, err := v2.Get([]string{sysNameBase, unknownOID, uptimeOID})
	if err != nil {
		t.Fatalf("SNMPv2c IPv6 Get failed: %v", err)
	}
	if pkt.Error != gosnmp.NoError || len(pkt.Variables) != 3 ||
		pkt.Variables[0].Type != gosnmp.NoSuchInstance ||
		pkt.Variables[1].Type != gosnmp.NoSuchObject ||
		pkt.Variables[2].Type != gosnmp.TimeTicks {
		t.Fatalf("SNMPv2c IPv6 Get reply unexpected: err=%v vars=%+v", pkt.Error, pkt.Variables)
	}

	// 2. SNMPv2c GETNEXT over UDP6 ([::1]) advancing to sysUpTime (.1.3.6.1.2.1.1.3.0).
	next, err := v2.GetNext([]string{".1.3.6.1.2.1.1.2"})
	if err != nil || next.Error != gosnmp.NoError || len(next.Variables) != 1 || next.Variables[0].Name != uptimeOID {
		t.Fatalf("SNMPv2c IPv6 GetNext failed: %v, pkt=%+v", err, next)
	}

	// 3. SNMPv3 AuthPriv (SHA-256 / AES-128) GET over UDP6 ([::1]).
	v3 := authPriv(user)
	v3.Transport = "udp6"
	initClient(t, ep, v3)
	pkt3, err := v3.Get([]string{uptimeOID})
	if err != nil {
		t.Fatalf("SNMPv3 IPv6 Get failed: %v", err)
	}
	if pkt3.Error != gosnmp.NoError || len(pkt3.Variables) != 1 || pkt3.Variables[0].Type != gosnmp.TimeTicks {
		t.Fatalf("SNMPv3 IPv6 Get reply unexpected: err=%v vars=%+v", pkt3.Error, pkt3.Variables)
	}
}
