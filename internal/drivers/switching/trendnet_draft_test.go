package switching

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	trendnet "github.com/cavanaug/lancontrol/internal/drivers/switching/trendnetrpc"
	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

func TestTRENDnetDraftRPCProfiles(t *testing.T) {
	for _, tc := range []struct {
		name, firmware, boot, oid string
		ports, copper, lags       int
		vlans                     string
		combo, verifiedOnly       bool
	}{
		{"TEG-3182WS", "1.00.003", "2.00.001", "1.3.6.1.4.1.28866.2.56", 18, 16, 8, "ff:ff:c0:00:00:00:00:00", false, false},
		{"TEG-082WS", "3.01.015", "1.00.014", "1.3.6.1.4.1.28866.2.13", 10, 8, 4, "ff:c0:00:00", false, false},
		{"TEG-284WS", "3.01.015", "1.00.014", "1.3.6.1.4.1.28866.2.13", 28, 24, 8, "ff:ff:ff:f0:00:00:00:00", true, false},
		{"TEG-524WS", "3.01.015", "1.00.014", "1.3.6.1.4.1.28866.2.13", 52, 48, 8, "ff:ff:ff:ff:ff:ff:f0:00", true, false},
		{"TEG-3182WS", "1.00.003", "2.00.001", "1.3.6.1.4.1.28866.2.56", 18, 16, 8, "ff:ff:c0:00:00:00:00:00", false, true},
		{"TEG-3182WS", "1.00.003", "2.00.999", "1.3.6.1.4.1.28866.2.56", 18, 16, 8, "ff:ff:c0:00:00:00:00:00", false, false},
		{"TEG-3182WS", "1.00.003", "2.00.001", "1.3.6.1.4.1.28866.2.57", 18, 16, 8, "ff:ff:c0:00:00:00:00:00", false, false},
		{"TEG-3182WS-OTHER", "1.00.003", "2.00.001", "1.3.6.1.4.1.28866.2.56", 18, 16, 8, "ff:ff:c0:00:00:00:00:00", false, false},
	} {
		name := fmt.Sprintf("%s/%s/%s/verified-only=%t", tc.name, tc.boot, tc.oid, tc.verifiedOnly)
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			if tc.verifiedOnly {
				ctx = webmgmt.WithVerifiedOnly(ctx)
			}
			f := newDraftRPCFixture(t)
			f.model, f.firmware, f.boot, f.oid = tc.name, tc.firmware, tc.boot, tc.oid
			f.ports, f.copper, f.lags, f.bitmap = tc.ports, tc.copper, tc.lags, tc.vlans
			f.combo = tc.combo
			server := httptest.NewServer(f)
			defer server.Close()
			fallback := false
			registry := familyRegistry{connectTRENDnet, func(context.Context, string, bool, switches.Credentials) (*switches.Connection, error) {
				fallback = true
				return nil, switches.ErrNoMatch
			}}
			conn, err := registry.open(ctx, server.URL, true, draftRPCCredentials)
			switch {
			case tc.verifiedOnly || tc.oid == "1.3.6.1.4.1.28866.2.57" || tc.name == "TEG-3182WS-OTHER":
				if conn != nil || !errors.Is(err, switches.ErrUnsupported) || fallback {
					t.Fatalf("terminal identity rejection: %v, %v, fallthrough=%v", conn, err, fallback)
				}
				return
			case err != nil || fallback:
				t.Fatalf("open draft: %v, fallthrough=%v", err, fallback)
			}
			if identity := conn.Identity(); !conn.Draft || identity.Model != tc.name || identity.Firmware != tc.firmware || identity.Boot != tc.boot {
				t.Fatalf("incorrect draft identity: %+v, draft=%t", identity, conn.Draft)
			}
			wantWrites := tc.name == "TEG-3182WS"
			if (conn.VLANWrite != nil) != wantWrites || (conn.InterfaceWrite != nil) != wantWrites || conn.WriteCapabilityError != nil {
				t.Fatalf("unexpected capabilities for %s: %+v", tc.name, conn.Services)
			}
			if tc.name != "TEG-3182WS" && conn.Backup != nil {
				t.Fatalf("unqualified backup on %s", tc.name)
			}
			inv, err := conn.Inventory.Inventory(context.Background())
			port := strconv.Itoa(tc.ports)
			if err != nil || len(inv.Interfaces) != tc.ports || len(inv.LAGs) != tc.lags ||
				len(inv.VLANs) != 2 || inv.Interfaces[tc.ports-1].Port != port || inv.VLANs[0].Untagged[tc.ports-1] != port {
				t.Fatalf("draft inventory: %+v, %v", inv, err)
			}
			last := inv.Interfaces[tc.ports-1]
			if tc.combo && (last.Description != nil || last.Enabled != nil || last.LinkUp == nil || !*last.LinkUp) {
				t.Fatalf("combo port should expose one logical port and combine copper/fiber link: %+v", last)
			}
			if tc.name != "TEG-3182WS" {
				if conn.Counters == nil || conn.STP == nil || conn.LLDP == nil || conn.IGMP == nil || conn.Loop == nil {
					t.Fatalf("missing draft diagnostics on %s", tc.name)
				}
				counters, err := conn.Counters.PortCounters(context.Background())
				if err != nil || len(counters) != tc.ports || counters[tc.ports-1].Port != port {
					t.Fatalf("draft counters: %+v, %v", counters, err)
				}
				stp, err := conn.STP.SpanningTree(context.Background())
				if err != nil || len(stp.Ports) != tc.ports || stp.Ports[tc.ports-1].Port != port {
					t.Fatalf("draft STP: %+v, %v", stp, err)
				}
				client, err := trendnet.New(trendnet.Config{Host: server.URL, Username: "fixture", Password: "test-only", AllowHTTP: true})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := client.ChangeVLAN(context.Background(), trendnet.VLANIntent{ID: 42, Name: "blocked"}, "update", true); !errors.Is(err, trendnet.ErrUnsupportedProfile) || f.writeCount() != 0 {
					t.Fatalf("native write on read-only draft: %v, writes=%d", err, f.writeCount())
				}
			}
		})
	}
}

func TestTRENDnet3284ManagementIPv4(t *testing.T) {
	f := newDraftRPCFixture(t)
	f.model, f.ports, f.copper, f.bitmap = "TEG-3284WS", 28, 24, "ff:ff:ff:f0:00:00:00:00"
	f.ipv4Mode = "1"
	server := httptest.NewServer(f)
	defer server.Close()
	ctx := webmgmt.WithVerifiedOnly(t.Context())

	conn, err := connectTRENDnet(ctx, server.URL, true, draftRPCCredentials)
	if err != nil {
		t.Fatal(err)
	}
	if conn.ManagementIPv4Read == nil || conn.ManagementIPv4Plan != nil {
		t.Fatalf("unexpected management IPv4 services: %+v", conn.Services)
	}
	ipv4, err := conn.ManagementIPv4Read.ManagementIPv4(ctx)
	if err != nil || ipv4.Interface != "vlan1" || ipv4.Mode != switches.IPv4Static ||
		ipv4.Configured == nil || ipv4.Configured.Address != "192.0.2.8/24" || ipv4.Configured.Gateway != "192.0.2.1" ||
		ipv4.Effective == nil || ipv4.Effective.Address != "192.0.2.8/24" || ipv4.Effective.Gateway != "" ||
		!ipv4.DNSEnabled || len(ipv4.NameServers) != 1 || ipv4.NameServers[0] != "192.0.2.53" {
		t.Fatalf("read static management IPv4: %+v, %v", ipv4, err)
	}
	f.mu.Lock()
	f.ipv4Mode = "2"
	f.mu.Unlock()
	ipv4, err = conn.ManagementIPv4Read.ManagementIPv4(ctx)
	if err != nil || ipv4.Mode != switches.IPv4DHCP || ipv4.Configured != nil ||
		ipv4.Effective == nil || ipv4.Effective.Address != "192.0.2.8/24" {
		t.Fatalf("read DHCP management IPv4: %+v, %v", ipv4, err)
	}
	f.mu.Lock()
	f.extraIPv4 = true
	f.mu.Unlock()
	if ipv4, err := conn.ManagementIPv4Read.ManagementIPv4(ctx); err == nil {
		t.Fatalf("ambiguous management IPv4: %+v", ipv4)
	}
	f.mu.Lock()
	f.qualifiedUI = false
	f.mu.Unlock()
	if _, err := conn.ManagementIPv4Read.ManagementIPv4(ctx); !errors.Is(err, trendnet.ErrUnsupportedProfile) {
		t.Fatalf("management IPv4 accepted a different UI revision: %v", err)
	}
	if f.writeCount() != 0 {
		t.Fatalf("management IPv4 read sent %d writes", f.writeCount())
	}
}

func TestTRENDnet3284ReportsNegotiatedSpeed(t *testing.T) {
	f := newDraftRPCFixture(t)
	f.model, f.ports, f.copper, f.bitmap = "TEG-3284WS", 28, 24, "ff:ff:ff:f0:00:00:00:00"
	f.negotiatedFixture = true
	server := httptest.NewServer(f)
	defer server.Close()
	conn, err := connectTRENDnet(t.Context(), server.URL, true, draftRPCCredentials)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if conn.Status == nil {
		t.Fatal("TEG-3284WS did not expose port status")
	}
	ports, err := conn.Status.PortStatus(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, check := range []struct {
		port  int
		up    bool
		speed string
	}{{1, true, "2.5G"}, {2, false, ""}, {3, true, ""}, {4, true, ""}, {25, true, "10G"}} {
		port := ports[check.port-1]
		if port.Port != strconv.Itoa(check.port) || port.LinkUp == nil || *port.LinkUp != check.up || port.Negotiated != check.speed {
			t.Errorf("port %d: got %+v, want up=%t, negotiated=%q", check.port, port, check.up, check.speed)
		}
	}
}

func TestTRENDnet3284UsesNative32BitTrafficCounters(t *testing.T) {
	f := newDraftRPCFixture(t)
	f.model, f.ports, f.copper, f.bitmap = "TEG-3284WS", 28, 24, "ff:ff:ff:f0:00:00:00:00"
	f.oid = "1.3.6.1.4.1.28866.3.8"
	server := httptest.NewServer(f)
	defer server.Close()
	conn, err := connectTRENDnet(t.Context(), server.URL, true, draftRPCCredentials)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	counters, err := conn.Counters.PortCounters(t.Context())
	if err != nil || len(counters) != 28 || counters[27].Traffic == nil {
		t.Fatalf("unexpected counter read: %v, %v", counters, err)
	}
	in, out := counters[27].Traffic.In, counters[27].Traffic.Out
	if in.Octets == nil || *in.Octets != 4294967295 || in.HCOctets != nil ||
		out.Octets != nil || out.HCOctets != nil || in.Discards == nil || *in.Discards != 0 ||
		out.Discards == nil || *out.Discards != 8 {
		t.Fatalf("mismatched traffic counters: %+v, %+v", in, out)
	}
}

func TestTRENDnet3182ManagementIPv4WithoutQualifiedStartupImage(t *testing.T) {
	f := newDraftRPCFixture(t)
	f.ipv4Mode = "1"
	f.backupModel = "TEG-3284WS"
	server := httptest.NewServer(f)
	defer server.Close()

	conn, err := connectTRENDnet(t.Context(), server.URL, true, draftRPCCredentials)
	if err != nil {
		t.Fatal(err)
	}
	if conn.ManagementIPv4Read == nil || conn.ManagementIPv4Plan != nil || conn.VLANWrite != nil {
		t.Fatalf("unexpected draft capabilities: %+v", conn.Services)
	}
	ipv4, err := conn.ManagementIPv4Read.ManagementIPv4(t.Context())
	if err != nil || ipv4.Mode != switches.IPv4Static || ipv4.Interface != "vlan1" ||
		ipv4.Configured == nil || ipv4.Configured.Gateway != "192.0.2.1" ||
		len(ipv4.NameServers) != 1 || ipv4.NameServers[0] != "192.0.2.53" {
		t.Fatalf("read draft management IPv4: %+v, %v", ipv4, err)
	}
}

func TestTRENDnet3182RejectsPVIDDriftBeforeWrite(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	f := newDraftRPCFixture(t)
	f.driftPVIDAt = 3 // Initial state and preflight match; the native row changes before apply.
	server := httptest.NewServer(f)
	defer server.Close()
	client, err := trendnet.New(trendnet.Config{Host: server.URL, Username: "fixture", Password: "test-only", AllowHTTP: true})
	if err != nil {
		t.Fatal(err)
	}

	pvid := 42
	_, err = client.SetInterface(t.Context(), trendnet.InterfaceIntent{Port: 7, PVID: &pvid})
	if !errors.Is(err, trendnet.ErrConflict) || f.writeCount() != 0 {
		t.Fatalf("changed native PVID row: err=%v, writes=%d", err, f.writeCount())
	}
}

func TestTRENDnetDraftRPCWrites(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ctx := context.Background()
	f := newDraftRPCFixture(t)
	server := httptest.NewServer(f)
	defer server.Close()

	conn, err := connectTRENDnet(ctx, server.URL, true, draftRPCCredentials)
	if err != nil {
		t.Fatal(err)
	}
	if conn.VLANWrite == nil || conn.InterfaceWrite == nil || conn.VLANEdit == nil || conn.PortEdit == nil ||
		conn.WriteCapabilityError != nil {
		t.Fatalf("missing guarded draft services: %+v; %v", conn.Services, conn.WriteCapabilityError)
	}
	client, err := trendnet.New(trendnet.Config{Host: server.URL, Username: "fixture", Password: "test-only", AllowHTTP: true})
	if err != nil {
		t.Fatal(err)
	}
	name := "Changed"
	vlan := switches.Mutation{Resource: "vlan", Action: "update", VLAN: &switches.VLANIntent{ID: 42, Name: &name}}
	if planned, err := conn.Mutate(ctx, vlan, false); err != nil || !planned.Changed || f.writeCount() != 0 {
		t.Fatalf("draft plan: %+v, %v, writes=%d", planned, err, f.writeCount())
	}
	applied, err := conn.Mutate(ctx, vlan, true)
	if row, ok := applied.After.(switches.VLAN); err != nil || !ok || row.Name != name || f.writeCount() != 1 {
		t.Fatalf("draft VLAN apply: %+v, %v, writes=%d", applied, err, f.writeCount())
	}
	description, pvid, enabled := "isolated test port", 42, false
	port := switches.Mutation{Resource: "interface", Action: "update",
		Interface: &switches.InterfaceIntent{Port: "7", Description: &description, PVID: &pvid, Enabled: &enabled}}
	change, err := conn.Mutate(ctx, port, true)
	row, ok := change.After.(switches.Interface)
	if err != nil || !ok || row.Description == nil || *row.Description != description ||
		row.PVID == nil || *row.PVID != 42 || row.Enabled == nil || *row.Enabled || f.writeCount() != 3 {
		t.Fatalf("draft port apply: %+v, %v, writes=%d", change, err, f.writeCount())
	}
	if err := client.DeleteVLAN(ctx, 42); !errors.Is(err, trendnet.ErrConflict) || f.writeCount() != 3 {
		t.Fatalf("draft delete must protect existing PVID: %v, writes=%d", err, f.writeCount())
	}
	for _, port := range []int{1, 17, 19} {
		if _, err := client.SetInterface(ctx, trendnet.InterfaceIntent{Port: port, Description: &description}); err == nil || f.writeCount() != 3 {
			t.Fatalf("draft write accepted protected or out-of-range port %d: %v", port, err)
		}
	}
}

func TestTRENDnet3182DraftDiagnostics(t *testing.T) {
	f := newDraftRPCFixture(t)
	server := httptest.NewServer(f)
	defer server.Close()
	ctx := context.Background()

	conn, err := connectTRENDnet(ctx, server.URL, true, draftRPCCredentials)
	if err != nil {
		t.Fatal(err)
	}
	if conn.Counters == nil || conn.STP == nil || conn.LLDP == nil || conn.IGMP == nil || conn.Loop == nil {
		t.Fatalf("missing draft diagnostic service: %+v", conn.Services)
	}
	counters, err := conn.Counters.PortCounters(ctx)
	if err != nil || len(counters) != 18 || counters[17].Port != "18" || counters[17].RXGood != 8 || counters[17].TXBad != 2 {
		t.Fatalf("18-port counters: %+v, %v", counters, err)
	}
	stp, err := conn.STP.SpanningTree(ctx)
	if err != nil || len(stp.Ports) != 18 || stp.Ports[17].Port != "18" || stp.Version != "RSTP" {
		t.Fatalf("18-port STP: %+v, %v", stp, err)
	}
	neighbors, err := conn.LLDP.LLDPNeighbors(ctx)
	if err != nil || neighbors == nil || len(neighbors) != 0 {
		t.Fatalf("empty native LLDP summary: %+v, %v", neighbors, err)
	}
	f.mu.Lock()
	f.lldpPort = "18"
	f.mu.Unlock()
	neighbors, err = conn.LLDP.LLDPNeighbors(ctx)
	if err != nil || len(neighbors) != 1 || neighbors[0].LocalPort != "18" || neighbors[0].RemotePort != "fixture-port" {
		t.Fatalf("physical LLDP neighbor: %+v, %v", neighbors, err)
	}
	f.mu.Lock()
	f.lldpPort = "19"
	f.mu.Unlock()
	if neighbors, err := conn.LLDP.LLDPNeighbors(ctx); err == nil {
		t.Fatalf("LLDP accepted nonphysical port 19: %+v", neighbors)
	}
	if igmp, err := conn.IGMP.IGMPSnooping(ctx); err != nil || igmp.Enabled || !igmp.GroupsUnavailable {
		t.Fatalf("draft IGMP: %+v, %v", igmp, err)
	}
	if loop, err := conn.Loop.LoopProtection(ctx); err != nil || loop.Mode != "Disabled" || loop.Interval != "2" || loop.Recovery != "60" {
		t.Fatalf("draft loop detection: %+v, %v", loop, err)
	}
}

func TestTRENDnet3182DraftNativeBackup(t *testing.T) {
	f := newDraftRPCFixture(t)
	server := httptest.NewServer(f)
	defer server.Close()
	ctx := context.Background()

	conn, err := connectTRENDnet(ctx, server.URL, true, draftRPCCredentials)
	if err != nil {
		t.Fatal(err)
	}
	if conn.Backup == nil {
		t.Fatal("draft startup backup service was not bound")
	}
	valid := make([]byte, 56)
	copy(valid, "TEG-3182WS")
	copy(valid[48:], "CKSUM:\x1c\x25")
	image, err := conn.Backup.NativeBackup(ctx)
	if err != nil || !bytes.Equal(image, valid) || f.writeCount() != 0 {
		t.Fatalf("validated export: %d bytes, %v; writes=%d", len(image), err, f.writeCount())
	}
	if err := trendnet.ValidateStartupBackup(image); err == nil {
		t.Fatal("the stock offline validator accepted a draft startup image")
	}
	f.mu.Lock()
	f.backupModel = "TEG-3284WS"
	f.mu.Unlock()
	if image, err := conn.Backup.NativeBackup(ctx); err == nil || image != nil {
		t.Fatalf("export accepted stock marker: %d bytes; %v", len(image), err)
	}
	f.mu.Lock()
	f.backupModel, f.corruptBackup = "TEG-3182WS", true
	f.mu.Unlock()
	if image, err := conn.Backup.NativeBackup(ctx); err == nil || image != nil {
		t.Fatalf("export accepted corrupt checksum: %d bytes; %v", len(image), err)
	}
}

func TestTRENDnetDraftRPCRejectsWrongPhysicalLayout(t *testing.T) {
	for _, tc := range []struct {
		name   string
		copper int
		bitmap string
	}{
		{"unexpected-media-map", 17, "ff:ff:c0:00:00:00:00:00"},
		{"out-of-range-bitmap", 16, "ff:ff:e0:00:00:00:00:00"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDraftRPCFixture(t)
			f.copper, f.bitmap = tc.copper, tc.bitmap
			server := httptest.NewServer(f)
			defer server.Close()
			conn, err := connectTRENDnet(context.Background(), server.URL, true, draftRPCCredentials)
			if conn != nil || err == nil || errors.Is(err, switches.ErrNoMatch) || f.writeCount() != 0 {
				t.Fatalf("bad authenticated layout: %v, %v, writes=%d", conn, err, f.writeCount())
			}
		})
	}
}

func TestTRENDnetDraftRPCRevalidatesWriteQualification(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	f := newDraftRPCFixture(t)
	server := httptest.NewServer(f)
	defer server.Close()
	ctx := context.Background()

	client, _, err := trendnet.Discover(ctx, server.URL, true, func() (string, string, error) { return draftRPCCredentials(true) })
	if err != nil {
		t.Fatal(err)
	}
	intent := trendnet.VLANIntent{ID: 42, Name: "Changed"}
	f.mu.Lock()
	f.qualifiedUI = false
	f.mu.Unlock()
	if _, err := client.ChangeVLAN(ctx, intent, "update", true); !errors.Is(err, trendnet.ErrUnsupportedProfile) || f.writeCount() != 0 {
		t.Fatalf("apply on changed UI: %v, writes=%d", err, f.writeCount())
	}
	f.mu.Lock()
	f.qualifiedUI = true
	f.backupModel = "TEG-3284WS"
	f.mu.Unlock()
	if _, err := client.ChangeVLAN(ctx, intent, "update", true); err == nil || f.writeCount() != 0 {
		t.Fatalf("apply with stock image on draft: %v, writes=%d", err, f.writeCount())
	}
	f.mu.Lock()
	f.backupModel = "TEG-3182WS"
	f.ignoreWrite = true
	f.mu.Unlock()
	var uncertain *trendnet.AttemptedError
	if _, err := client.ChangeVLAN(ctx, intent, "update", true); !errors.As(err, &uncertain) || f.writeCount() != 1 {
		t.Fatalf("acknowledged but unapplied mutation: %v, writes=%d", err, f.writeCount())
	}
}

func TestTRENDnetDraftRPCCreatesAndDeletesVLAN(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	f := newDraftRPCFixture(t)
	server := httptest.NewServer(f)
	defer server.Close()
	ctx := context.Background()

	client, err := trendnet.New(trendnet.Config{Host: server.URL, Username: "fixture", Password: "test-only", AllowHTTP: true})
	if err != nil {
		t.Fatal(err)
	}
	created, err := client.SetVLAN(ctx, trendnet.VLANIntent{ID: 100, Name: "New", Tagged: &[]int{16}}, true)
	if err != nil || created.ID != 100 || len(created.Tagged) != 1 || created.Tagged[0] != 16 || f.writeCount() != 2 {
		t.Fatalf("reserve and activate draft VLAN: %+v, %v, writes=%d", created, err, f.writeCount())
	}
	if err := client.DeleteVLAN(ctx, 100); err != nil || f.writeCount() != 3 {
		t.Fatalf("delete draft VLAN: %v, writes=%d", err, f.writeCount())
	}
	if err := client.DeleteVLAN(ctx, 100); err != nil || f.writeCount() != 3 {
		t.Fatalf("delete already-absent draft VLAN: %v, writes=%d", err, f.writeCount())
	}
}

type draftRPCFixture struct {
	mu                         sync.Mutex
	key                        []byte
	model, firmware, boot, oid string
	ports, copper, lags        int
	bitmap, name, backupModel  string
	description                string
	writes                     int
	pvidReads, driftPVIDAt     int
	qualifiedUI, ignoreWrite   bool
	pvidChanged, adminDisabled bool
	combo                      bool
	vlanReserved, vlanCreated  bool
	lldpPort                   string
	corruptBackup              bool
	ipv4Mode                   string
	extraIPv4                  bool
	negotiatedFixture          bool
}

func draftRPCCredentials(required bool) (string, string, error) {
	if !required {
		return "", "", errors.New("fixture expected username")
	}
	return "fixture", "test-only", nil
}

func newDraftRPCFixture(t *testing.T) *draftRPCFixture {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	public, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return &draftRPCFixture{
		key:   pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: public}),
		model: "TEG-3182WS", firmware: "1.00.003", boot: "2.00.001", oid: "1.3.6.1.4.1.28866.2.56",
		ports: 18, copper: 16, lags: 8, bitmap: "ff:ff:c0:00:00:00:00:00",
		name: "Lab", backupModel: "TEG-3182WS", qualifiedUI: true,
	}
}

func (f *draftRPCFixture) writeCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.writes
}

func (f *draftRPCFixture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	result := func(data any) {
		json.NewEncoder(w).Encode(map[string]any{"error": map[string]int{"code": 0}, "result": data})
	}
	switch r.URL.Path {
	case "/iss/specific/web_pub_key_data.js":
		w.Write(f.key)
	case "/iss/specific/web_login_data.js":
		if r.URL.Query().Get("pelican") == "" || r.URL.Query().Get("pinkpanther") == "" {
			http.Error(w, "missing encrypted credentials", http.StatusForbidden)
			return
		}
		io.WriteString(w, `{"error":{"code":0},"gambit":"fixture-token"}`)
	case "/wmi/logout":
		io.WriteString(w, "OK")
	case "/main.html":
		bundle := "app.unknown.gzip.js"
		if f.qualifiedUI {
			bundle = "app.d38fe595.gzip.js"
		}
		fmt.Fprintf(w, `<script src="/static/js/%s"></script>`, bundle)
	case "/iss1.conf":
		image := make([]byte, 56)
		copy(image, f.backupModel)
		copy(image[48:], "CKSUM:\x1c\x25")
		if f.corruptBackup {
			image[55] ^= 1
		}
		w.Write(image)
	case "/iss/specific/phyInfEntry.js":
		rows := make([]map[string]string, 0, f.ports)
		for i := 1; i <= f.ports; i++ {
			media, admin, description := "1", "1", ""
			if i > f.copper && !f.combo {
				media = "2"
			}
			if i == 7 {
				description = f.description
				if f.adminDisabled {
					admin = "2"
				}
			}
			row := map[string]string{"phyInfIndex": strconv.Itoa(i), "phyInfMediaType": media, "phyInfAdminStatus": admin,
				"phyInfLinkStatus": "2", "phyInfportDescription": description}
			if f.negotiatedFixture {
				row["phyInfMode"], row["phyInfSpeed"] = "1", "5"
				switch i {
				case 1:
					row["phyInfLinkStatus"] = "1"
				case 3:
					row["phyInfLinkStatus"], row["phyInfMode"], row["phyInfSpeed"] = "1", "2", "3"
				case 4:
					row["phyInfLinkStatus"], row["phyInfSpeed"] = "1", "99"
				case 25:
					row["phyInfLinkStatus"], row["phyInfSpeed"] = "1", "4"
				}
			}
			rows = append(rows, row)
			if f.combo && i > f.copper {
				link := "2"
				if i == f.ports {
					link = "1"
				}
				rows = append(rows, map[string]string{"phyInfIndex": strconv.Itoa(i), "phyInfMediaType": "2", "phyInfAdminStatus": "2",
					"phyInfLinkStatus": link, "phyInfportDescription": "fiber"})
			}
		}
		result(rows)
	case "/iss/specific/rpc.js":
		raw, _ := io.ReadAll(r.Body)
		form, err := url.ParseQuery(string(raw))
		var rpc struct {
			Method string
			Params json.RawMessage
		}
		if err != nil || form.Get("Gambit") != "fixture-token" || json.Unmarshal([]byte(form.Get("RPC")), &rpc) != nil {
			http.Error(w, "invalid RPC", http.StatusBadRequest)
			return
		}
		switch rpc.Method {
		case "CommonGet":
			if data := f.read(rpc.Params); data != nil {
				result(data)
				return
			}
		case "BatchPost":
			f.writes++
			if f.write(rpc.Params) {
				result(nil)
				return
			}
		}
		http.Error(w, "unhandled RPC", http.StatusBadRequest)
	default:
		http.NotFound(w, r)
	}
}

func (f *draftRPCFixture) read(raw json.RawMessage) any {
	var p struct {
		Template string
		From, To int
	}
	json.Unmarshal(raw, &p)
	switch p.Template {
	case "sysSystemInfo":
		return map[string]string{"sysInfoDescr": f.model, "sysInfoFirmwareVersion": f.firmware, "sysInfoBootloaderVersion": f.boot, "sysInfoObjectID": f.oid}
	case "sysConfig":
		return map[string]int{"configCurrStartUpConfigID": 1}
	case "stpProtocolSetting":
		return map[string]string{"stpStatus": "2", "stpVersion": "2", "stpBridgePriority": "32768",
			"stpBridgeHelloTime": "2", "stpBridgeMaxAge": "20", "stpBridgeForwardDelay": "15"}
	case "stpPortConfigurationEntry":
		rows := make([]map[string]string, 0, f.ports)
		for i := 1; i <= f.ports; i++ {
			rows = append(rows, map[string]string{"stpPort": strconv.Itoa(i), "stpPortState": "0", "stpPortRole": "0", "stpPortPriority": "128",
				"stpPortPathCost": "200000000", "stpPortAdminP2P": "2", "stpPortEdge": "2"})
		}
		return rows
	case "statisticsChartEntry":
		rows := make([]map[string]string, 0, f.ports)
		for i := 1; i <= f.ports; i++ {
			rows = append(rows, map[string]string{"statisIndex": strconv.Itoa(i), "statisInUcastPkts": "5", "statisInNUcastPkts": "3",
				"statisInErrors": "1", "statisOutUcastPkts": "4", "statisOutNUcastPkts": "0", "statisOutErrors": "2",
				"statisInOctets": "4294967295", "statisOutOctets": "4294967296",
				"statisInDiscards": "0", "statisOutDiscards": "8"})
		}
		return rows
	case "lldpRemEntry":
		if f.lldpPort == "" {
			return map[string]int{"Count": 0, "UnActiveCount": 0}
		}
		return []map[string]string{{"lldpRemLocalPortNum": f.lldpPort, "lldpRemChassisId": "fixture-chassis",
			"lldpRemPortId": "fixture-port", "lldpRemSysName": "fixture-switch"}}
	case "igsSystem":
		return map[string]string{"igsStatus": "2"}
	case "lbdGlobal":
		return map[string]string{"lbdStatus": "2", "lbdInterval": "2", "lbdRecoverTime": "60"}
	case "multiIfMainEntry":
		row := func(id, name string) map[string]string {
			return map[string]string{"multiIfIpBindVlanId": id, "multiIfMainIndex": id, "multiL3VlanIfName": name,
				"multiIfMainAdminStatus": "1", "multiIfMainRowStatus": "1", "multiIfMainOperStatus": "1"}
		}
		rows := []map[string]string{row("1", "vlan1")}
		if f.extraIPv4 {
			rows = append(rows, row("42", "vlan42"))
		}
		return rows
	case "multiIfIpEntry":
		row := func(id, address string) map[string]string {
			return map[string]string{"multiIfIpIndex": id, "multiIfIpAddrAllocMethod": f.ipv4Mode,
				"multiIfIpAddr": address, "multiIfIpSubnetMask": "255.255.255.0"}
		}
		rows := []map[string]string{row("1", "192.0.2.8")}
		if f.extraIPv4 {
			rows = append(rows, row("42", "198.51.100.8"))
		}
		return rows
	case "multiRouteConfigEntry":
		return []map[string]string{{"multiRouteConfigIfIndex": "1", "multiRouteConfigBackupState": "1",
			"multiRouteConfigDest": "0.0.0.0", "multiRouteConfigMask": "0.0.0.0", "multiRouteConfigStatus": "1",
			"multiRouteConfigNextHop": "192.0.2.1"}}
	case "dnsGlobal":
		return map[string]string{"dnsNameServerIPv4Addr": "c0:00:02:35"}
	case "dot1qVlanStaticEntry":
		if p.From != 1 || p.To != 25 {
			return nil
		}
		member := "02" + strings.Repeat(":00", strings.Count(f.bitmap, ":"))
		count := "2"
		if f.vlanCreated {
			count = "3"
		}
		row := func(id, name, egress, untagged string) map[string]string {
			return map[string]string{"Count": count, "dot1qVlanStaticVlanId": id, "dot1qVlanStaticName": name,
				"dot1qVlanStaticEgressPorts": egress, "dot1qVlanStaticUntaggedPorts": untagged}
		}
		rows := []map[string]string{row("1", "DefaultVLAN", f.bitmap, f.bitmap), row("42", f.name, member, member)}
		if f.vlanCreated {
			rows = append(rows, row("100", "New", "00:01:00:00:00:00:00:00", "00:00:00:00:00:00:00:00"))
		}
		return rows
	case "dot1qPortVlanEntry":
		f.pvidReads++
		rows := make([]map[string]string, 0, f.ports)
		for i := 1; i <= f.ports; i++ {
			pvid := "1"
			if i == 7 && (f.pvidChanged || f.driftPVIDAt > 0 && f.pvidReads >= f.driftPVIDAt) {
				pvid = "42"
			}
			rows = append(rows, map[string]string{"dot1qPortIndex": strconv.Itoa(i), "dot1qPvid": pvid,
				"dot1qPortAcceptableFrameTypes": "1", "dot1qPortIngressFiltering": "1"})
		}
		return rows
	case "laPortChannelEntry":
		rows := make([]map[string]string, 0, f.lags)
		for i := 1; i <= f.lags; i++ {
			rows = append(rows, map[string]string{"laPortChannelIfIndex": strconv.Itoa(i + f.ports), "laPortChannelMemberList": "00:00:00:00:00:00:00:00"})
		}
		return rows
	}
	return nil
}

func (f *draftRPCFixture) write(raw json.RawMessage) bool {
	var rows []map[string]string
	if json.Unmarshal(raw, &rows) != nil || len(rows) != 1 {
		var request map[string]string
		if json.Unmarshal(raw, &request) != nil || request["FuncName"] != "TaggedVLAN_Del" ||
			request["dot1qVlanStaticVlanId"] != "100" || !f.vlanCreated {
			return false
		}
		f.vlanCreated, f.vlanReserved = false, false
		return true
	}
	row := rows[0]
	switch row["FuncName"] {
	case "CreateVlanAndWait":
		if row["dot1qVlanStaticVlanId"] != "100" || f.vlanReserved {
			return false
		}
		f.vlanReserved = true
	case "TaggedVLAN_Add":
		if !f.vlanReserved || f.vlanCreated || row["dot1qVlanStaticVlanId"] != "100" || row["dot1qVlanStaticName"] != "New" ||
			row["dot1qVlanStaticEgressPorts"] != "0001000000000000" || row["dot1qVlanStaticUntaggedPorts"] != "0000000000000000" {
			return false
		}
		f.vlanCreated = true
	case "TaggedVLAN_Mod":
		if row["dot1qVlanStaticVlanId"] != "42" || row["dot1qVlanStaticEgressPorts"] != "0200000000000000" ||
			row["dot1qVlanStaticUntaggedPorts"] != "0200000000000000" {
			return false
		}
		if !f.ignoreWrite {
			f.name = row["dot1qVlanStaticName"]
		}
	case "TaggedVLAN_PVID":
		if row["dot1qPortIndex"] != "7" || row["dot1qPvid"] != "42" || row["dot1qPortAcceptableFrameTypes"] != "1" ||
			row["dot1qPortIngressFiltering"] != "1" {
			return false
		}
		f.pvidChanged = true
	case "Port_Set":
		if row["phyInfIndex"] != "7" || row["phyInfAdminStatus"] != "2" || row["phyInfMediaType"] != "1" {
			return false
		}
		f.description, f.adminDisabled = row["phyInfportDescription"], true
	default:
		return false
	}
	return true
}
