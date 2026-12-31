package trendnetrest

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

type draftFixtureModel struct {
	model, hardware, firmware string
	copper, total             int
	protocol                  string
}

var draftFixtureModels = []draftFixtureModel{
	{"TEG-3524S", "v1.0R", "v1.00.08", 48, 52, "v3.01.326"},
	{"TPE-3524S", "v1.0R", "v1.00.08", 48, 52, "v3.01.326"},
	{"TPE-3524SF", "v1.0R", "v1.00.08", 48, 52, "v3.01.326"},
	{"TEG-7124WS", "v2.00.04", "v2.00.05", 8, 12, ""},
	{"TPE-7124SBF", "v2.0.0", "v1.00.07", 8, 12, ""},
	{"TPE-3102WS", "v1.0R", "v1.00.16", 8, 10, "v3.01.347"},
	{"TEG-7124WS", "v2.0R", "v2.00.12", 8, 12, "v3.01.372"},
}

const managementReply = `{"restful_res":{"errCode":0,"mgmtInterface":{"vlanID":1,"configuration":"static","IP":"192.0.2.20","submask":"255.255.255.0","defaultGateway":"192.0.2.1","dns1IP":"192.0.2.53","dns2IP":"0.0.0.0","uplinkPort":"1","dhcpOption43":""}}}`

func Test3102ManagementUplink(t *testing.T) {
	for _, tc := range []struct{ fields, want string }{
		{`"uplinkPort":"8"`, "8"},
		{`"uplinkPort":"0"`, ""},
		{`"uplinkPort":"t1"`, ""},
		{`"uplinkPort":"11"`, ""},
		{`"vlanID":1`, ""},
	} {
		t.Run(tc.fields, func(t *testing.T) {
			target, _ := newFixture(t, map[string]string{
				managementIPv4Path: `{"restful_res":{"errCode":0,"mgmtInterface":{` + tc.fields + `}}}`,
			})
			conn, err := Connect(t.Context(), target, true, credentials(t))
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if conn.ManagementUplink == nil {
				t.Fatal("3102WS has no management uplink reader")
			}
			if port, err := conn.ManagementUplink.ManagementUplink(t.Context()); err != nil || port != tc.want {
				t.Fatalf("management uplink = %q, %v; want %q", port, err, tc.want)
			}
		})
	}
}

func (m draftFixtureModel) overrides(t *testing.T) map[string]string {
	t.Helper()
	var media, ports []map[string]any
	for i := m.total; i >= 1; i-- {
		kind := "Copper"
		if i > m.copper {
			kind = "Fiber"
		}
		media = append(media, map[string]any{"portNo": i, "portMediaType": kind})
		ports = append(ports, map[string]any{
			"portID": strconv.Itoa(i), "pvid": 1, "enable": true, "description": "fixture port",
			"linkSpeed": "Disconnected", "linkSpeedConf": "Auto", "acceptFrameType": "acceptAll", "flowControl": true,
		})
	}
	system := fmt.Sprintf(`{"restful_res":{"errCode":0,"systemInfo":{"modelName":%q,"hardwareVersion":%q,"firmwareVersion":%q,"totalPorts":%d,"fiberPortCount":%d,"macAddr":%q}}}`, m.model, m.hardware, m.firmware, m.total, m.total-m.copper, fixtureDeviceMAC(0x31))
	if m.protocol != "" {
		system = strings.Replace(system, `"modelName":`, fmt.Sprintf(`"protocolVersion":%q,"modelName":`, m.protocol), 1)
	}
	return map[string]string{
		"/static/js/module_name.js":          fmt.Sprintf(`{'modelName': %q}`, m.model),
		"/api/system/status":                 system,
		"/api/ports/portprofile":             tableReply(t, "portProfile", media),
		"/api/ports":                         tableReply(t, "portConfs", ports),
		"/api/customize_vlan":                fmt.Sprintf(`{"restful_res":{"errCode":0,"vlanConfs":[{"vlanID":1,"vlanName":"Default","tagged_ports":"","untagged_ports":"1-%d","forbidden_ports":"","advertise_state":true},{"vlanID":50,"vlanName":"Fixture","tagged_ports":"%d,t8","untagged_ports":"","forbidden_ports":"","advertise_state":true}]}}`, m.total, m.total),
		"/api/system/settings/mgmtinterface": managementReply,
	}
}

func TestDraftProfilesRead(t *testing.T) {
	for _, m := range draftFixtureModels {
		t.Run(m.model+"/"+m.firmware, func(t *testing.T) {
			target, _ := newFixture(t, m.overrides(t), draftDiagnosticRoutes(t, m.total))
			conn, err := Connect(t.Context(), target, true, credentials(t))
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if !conn.Draft {
				t.Fatal("emulator-derived identity was not marked as a draft")
			}
			wantID := switches.Identity{Brand: "TRENDnet", Model: m.model, Hardware: m.hardware, Firmware: m.firmware}
			if got := conn.Identity(); got != wantID {
				t.Fatalf("identity = %+v, want %+v", got, wantID)
			}
			if conn.VLANWrite != nil || conn.InterfaceWrite != nil || conn.Backup != nil || conn.ManagementIPv4Plan != nil {
				t.Fatal("read-only draft unexpectedly exposed a write, backup or management plan")
			}
			if m.protocol == "" && (conn.MirroringRead != nil || conn.MirroringWrite != nil || conn.CableTest != nil ||
				conn.SyslogRead != nil || conn.SyslogWrite != nil || conn.LoopConfigWrite != nil || conn.LoopPortsRead != nil) {
				t.Fatal("demo-only identity exposed a stock capability")
			}
			last := strconv.Itoa(m.total)
			vlans, err := conn.VLAN.VLANs(t.Context())
			if err != nil || len(vlans) != 2 || !reflect.DeepEqual(vlans[1].Tagged, []string{last, "t8"}) {
				t.Fatalf("VLANs = %+v, %v", vlans, err)
			}
			inventory, err := conn.Inventory.Inventory(t.Context())
			if err != nil || !reflect.DeepEqual(inventory.VLANs, vlans) || len(inventory.Interfaces) != m.total ||
				inventory.Interfaces[m.total-1].Port != last || *inventory.Interfaces[m.total-1].Description != "fixture port" {
				t.Fatalf("inventory = %+v, %v", inventory, err)
			}
			checkFixtureManagement(t, conn)
			// The fixtures with a protocol version represent matched stock builds.
			checkFixtureDiagnostics(t, conn, m.total, m.protocol != "")
		})
	}
}

func draftDiagnosticRoutes(t *testing.T, total int) func(http.ResponseWriter, *http.Request) bool {
	t.Helper()
	counters := make([]map[string]any, 0, total+8)
	stp := make([]map[string]any, 0, total)
	for i := 1; i <= total; i++ {
		counters = append(counters, counterRow(i))
		stp = append(stp, map[string]any{
			"portID": strconv.Itoa(i), "portRole": "Disabled", "portState": "Disabled",
			"priority": 128, "pathCost": 20000, "p2PMacOper": "No", "edgePortOper": "No",
		})
	}
	for i := 53; i <= 60; i++ {
		counters = append(counters, counterRow(i))
	}
	replies := map[string]string{
		"/api/ports/statistics/": tableReply(t, "portStats", counters),
		"/api/stp/cist":          tableReply(t, "cistPortConfs", stp),
		"/api/stp":               `{"restful_res":{"errCode":0,"stpConfs":{"enable":true,"protocol":"mstp","globalStpSettings":{"priority":32768,"forwardDelay":15,"maximumAge":20,"helloTime":2}}}}`,
		"/api/macaddr":           fmt.Sprintf(`{"restful_res":{"errCode":0,"macaddrConfs":{"macAddrTable":[{"macAddr":"02:00:00:00:00:53","portID":"%d","vlanID":1,"mode":"Dynamic"}]}}}`, total),
		"/api/lldp/remote":       fmt.Sprintf(`{"restful_res":{"errCode":0,"lldpRemoteInfo":[{"portNo":%d,"chassisID":"02:00:00:00:00:53","remoteID":"Gi0/2"}]}}`, total),
		"/api/igmp":              fmt.Sprintf(`{"restful_res":{"errCode":0,"igmpConfs":{"enable":true,"vlan":[{"vlanID":1,"groupList":[{"groupIpAddr":"01:00:5e:00:00:04","groupMember":"%d,t8"}]}]}}}`, total),
		"/api/lbd":               `{"restful_res":{"errCode":0,"lbdConfs":{"enable":true}}}`,
	}
	return func(w http.ResponseWriter, r *http.Request) bool {
		reply, ok := replies[r.URL.Path]
		if !ok {
			return false
		}
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer fixture-token" {
			t.Error("diagnostic did not use an authenticated GET")
		}
		_, _ = w.Write([]byte(reply))
		return true
	}
}

func counterRow(id int) map[string]any {
	return map[string]any{
		"portNo": id, "rx_unicast_frames": "2", "rx_non_unicast_frames": "3", "rx_error_frames": "1",
		"tx_unicast_frames": "7", "tx_non_unicast_frames": "11", "tx_error_frames": "0",
	}
}

func TestStockTrafficCountersRetainHighCapacityAndDiscards(t *testing.T) {
	var rows []map[string]any
	for port := 10; port >= 1; port-- {
		rows = append(rows, counterRow(port))
	}
	rows[0]["rx_octets"], rows[0]["rx_64_octets"] = "7", "4294967303"
	rows[0]["tx_octets"], rows[0]["tx_64_octets"] = "4", "unavailable"
	rows[0]["rx_discard_frames"], rows[0]["tx_discard_frames"] = "0", "6"
	rows[0]["rx_multicast_frames"], rows[0]["rx_broadcast_frames"] = "1", "2"
	reply := tableReply(t, "portStats", rows)
	target, _ := newFixture(t, nil, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/api/ports/statistics/" {
			return false
		}
		_, _ = w.Write([]byte(reply))
		return true
	})
	conn, err := Connect(t.Context(), target, true, credentials(t))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	counters, err := conn.Counters.PortCounters(t.Context())
	if err != nil || len(counters) != 10 || counters[9].RXGood != 5 {
		t.Fatalf("legacy counters = %+v, %v", counters, err)
	}
	raw, err := json.Marshal(counters[9])
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"hc_octets":4294967303`, `"octets":4`, `"discards":0`, `"discards":6`, `"multicast_packets":1`, `"broadcast_packets":2`} {
		if !strings.Contains(string(raw), field) {
			t.Errorf("counter %s missing from %s", field, raw)
		}
	}
}

func checkFixtureDiagnostics(t *testing.T, conn *switches.Connection, total int, wantTraffic bool) {
	t.Helper()
	last := strconv.Itoa(total)
	counters, err := conn.Counters.PortCounters(t.Context())
	if err != nil || len(counters) != total {
		t.Fatalf("got %d counter rows, want %d: %v", len(counters), total, err)
	}
	want := switches.PortCounters{Port: last, Link: "Down", RXGood: 5, RXBad: 1, TXGood: 18}
	if wantTraffic {
		want.Traffic = &switches.TrafficCounters{
			In:  switches.TrafficDirection{Unicast: new(uint32(2)), NonUnicast: new(uint32(3)), Errors: new(uint32(1))},
			Out: switches.TrafficDirection{Unicast: new(uint32(7)), NonUnicast: new(uint32(11)), Errors: new(uint32(0))},
		}
	}
	if !reflect.DeepEqual(counters[total-1], want) {
		t.Errorf("last counter row = %+v, want %+v", counters[total-1], want)
	}
	if (conn.TrafficCounters != nil) != wantTraffic || conn.CounterDiscards != wantTraffic {
		t.Errorf("traffic reader enabled = %t, discard command enabled = %t, want both %t",
			conn.TrafficCounters != nil, conn.CounterDiscards, wantTraffic)
	}
	macs, err := conn.MAC.MACTable(t.Context())
	if err != nil || len(macs) != 1 || macs[0].Port != last {
		t.Fatalf("MAC table = %+v, %v", macs, err)
	}
	lldp, err := conn.LLDP.LLDPNeighbors(t.Context())
	if err != nil || len(lldp) != 1 || lldp[0].LocalPort != last {
		t.Fatalf("LLDP = %+v, %v", lldp, err)
	}
	stp, err := conn.STP.SpanningTree(t.Context())
	if err != nil || !stp.Enabled || len(stp.Ports) != total ||
		stp.Ports[total-1].Port != last || stp.Ports[total-1].PathCost != "20000" {
		t.Fatalf("spanning tree = %+v, %v", stp, err)
	}
	igmp, err := conn.IGMP.IGMPSnooping(t.Context())
	if err != nil || !igmp.Enabled || len(igmp.Groups) != 2 || igmp.Groups[0].Port != last || igmp.Groups[1].Port != "t8" {
		t.Fatalf("IGMP = %+v, %v", igmp, err)
	}
	loop, err := conn.Loop.LoopProtection(t.Context())
	if err != nil || loop.Mode != "Enabled" {
		t.Fatalf("loop protection = %+v, %v", loop, err)
	}
}

func TestDraftPublicBundleProbe(t *testing.T) {
	m := draftFixtureModels[0]
	p := profileForFixture(t, m)
	p.demoBundle.digest = fmt.Sprintf("%x", sha256.Sum256([]byte(fixtureBundle)))
	for _, tc := range []struct {
		name, asset string
		match       bool
	}{
		{"recognized demo", fixtureBundle, true},
		{"unknown demo contents", "// unqualified bundle", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m.protocol = ""
			overrides := m.overrides(t)
			overrides["/static/js/module_name.js"] = `<html><title>Not found</title></html>`
			overrides["/"] = strings.ReplaceAll(loginPage, `"/faviconTrendnet.ico"`, `"./faviconTrendnet.ico"`) +
				fmt.Sprintf(`<script src=".%s"></script>`, p.demoBundle.path)
			target, fixture := newFixture(t, overrides, func(w http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path != p.demoBundle.path {
					return false
				}
				if r.Method != http.MethodGet || r.Header.Get("Authorization") != "" {
					t.Error("demo fingerprint was not a public GET")
				}
				_, _ = w.Write([]byte(tc.asset))
				return true
			})
			var requested bool
			conn, err := connect(t.Context(), target, true, func(required bool) (string, string, error) {
				requested = true
				return credentials(t)(required)
			}, []profile{p})
			if tc.match {
				if err != nil || !requested || fixture.login.Load() != 1 {
					t.Fatalf("known demo bundle: connection %v, error %v, credentials %v", conn, err, requested)
				}
				conn.Close()
				if conn.VLANWrite != nil || conn.InterfaceWrite != nil {
					t.Fatal("demo-only profile exposed native writes")
				}
				if conn.MirroringRead != nil || conn.MirroringWrite != nil || conn.CableTest != nil ||
					conn.SyslogRead != nil || conn.SyslogWrite != nil || conn.LoopConfigWrite != nil || conn.LoopPortsRead != nil {
					t.Fatal("demo bundle qualified stock-only physical or logging services")
				}
			} else if conn != nil || !errors.Is(err, switches.ErrNoMatch) || requested || fixture.login.Load() != 0 {
				t.Fatalf("unknown demo bundle: connection %v, error %v, credentials %v", conn, err, requested)
			}
		})
	}
}

func TestDraftStockWriteBundleGate(t *testing.T) {
	m := draftFixtureModels[0]
	p := withFixtureWriteDigest(profileForFixture(t, m))
	for _, tc := range []struct {
		name, path, asset     string
		wantWrites, assetRead bool
	}{
		{"demo asset cannot enable native writes", p.demoBundle.path, fixtureBundle, false, false},
		{"asset digest must match", p.writeBundle.path, "mismatched", false, true},
		{"stock asset with exact protocol", p.writeBundle.path, fixtureBundle, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			overrides := m.overrides(t)
			overrides["/"] = loginPage + fmt.Sprintf(`<script src="%s"></script>`, tc.path)
			var assetRead atomic.Bool
			target, _ := newFixture(t, overrides, func(w http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path != tc.path {
					return false
				}
				assetRead.Store(true)
				_, _ = w.Write([]byte(tc.asset))
				return true
			})
			conn, err := connect(t.Context(), target, true, credentials(t), []profile{p})
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if (conn.VLANWrite != nil) != tc.wantWrites || (conn.InterfaceWrite != nil) != tc.wantWrites ||
				conn.Backup != nil || conn.WriteCapabilityError != nil || assetRead.Load() != tc.assetRead {
				t.Fatalf("services = %+v, asset read = %v", conn.Services, assetRead.Load())
			}
		})
	}
}

func TestTPE3102FirmwareAdmission(t *testing.T) {
	for _, tc := range []struct {
		hardware, running string
		wantWarning       bool
	}{
		{"v1.0R", "v1.00.09", true},
		{"v1.0R", "v1.00.17", false},
		{"v1.0R", "unknown", false},
		{"v2.0R", "v1.00.09", false},
	} {
		t.Run(tc.hardware+"/"+tc.running, func(t *testing.T) {
			model := draftFixtureModel{"TPE-3102WS", tc.hardware, tc.running, 8, 10, "v3.01.347"}
			target, fixture := newFixture(t, model.overrides(t))
			conn, err := Connect(t.Context(), target, true, credentials(t))
			if conn != nil {
				conn.Close()
			}
			if conn != nil || !errors.Is(err, switches.ErrUnsupported) || fixture.login.Load() != 1 || fixture.logout.Load() != 1 {
				t.Fatalf("connection %v, error %v, logins %d, logouts %d", conn, err, fixture.login.Load(), fixture.logout.Load())
			}
			if got := strings.Contains(err.Error(), "upgrade to"); got != tc.wantWarning {
				t.Fatalf("upgrade warning = %t: %v", got, err)
			}
			if tc.wantWarning && (!strings.Contains(err.Error(), tc.running) || !strings.Contains(err.Error(), "v1.00.16")) {
				t.Fatalf("missing firmware versions: %v", err)
			}
		})
	}
}

func TestDraftProfileAdmission(t *testing.T) {
	m := draftFixtureModels[0]
	overrides := m.overrides(t)
	target, fixture := newFixture(t, overrides)
	conn, err := Connect(webmgmt.WithVerifiedOnly(t.Context()), target, true, func(bool) (string, string, error) {
		t.Error("credentials requested for a disabled draft")
		return "", "", nil
	})
	if conn != nil || !errors.Is(err, switches.ErrNoMatch) || fixture.login.Load() != 0 {
		t.Fatalf("disabled draft: connection %v, error %v, logins %d", conn, err, fixture.login.Load())
	}

	for _, tc := range []struct{ path, from, to string }{
		{"/api/system/status", m.model, "TPE-3524S"},
		{"/api/system/status", m.firmware, "v1.00.09"},
		{"/api/system/status", `"totalPorts":52`, `"totalPorts":48`},
		{"/api/system/status", m.protocol, "unexpected"},
		{"/api/system/status", `"protocolVersion":"v3.01.326",`, ""},
		{"/api/ports/portprofile", "Fiber", "Copper"},
	} {
		changed := maps.Clone(overrides)
		changed[tc.path] = strings.Replace(changed[tc.path], tc.from, tc.to, 1)
		target, fixture := newFixture(t, changed)
		conn, err := Connect(t.Context(), target, true, credentials(t))
		if conn != nil || !errors.Is(err, switches.ErrUnsupported) || fixture.login.Load() != 1 || fixture.logout.Load() != 1 {
			t.Fatalf("%s at %s: connection %v, error %v, logins %d, logouts %d", tc.from, tc.path, conn, err, fixture.login.Load(), fixture.logout.Load())
		}
	}
}

func TestManagementIPv4(t *testing.T) {
	target, _ := newFixture(t, map[string]string{"/api/system/settings/mgmtinterface": managementReply})
	conn, err := Connect(webmgmt.WithVerifiedOnly(t.Context()), target, true, credentials(t))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	checkFixtureManagement(t, conn)
}

func TestManagementIPv4DHCPDoesNotReportRetainedStaticValues(t *testing.T) {
	target, _ := newFixture(t, map[string]string{
		"/api/system/settings/mgmtinterface": strings.Replace(managementReply, `"static"`, `"dhcp"`, 1),
	})
	conn, err := Connect(t.Context(), target, true, credentials(t))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	got, err := conn.ManagementIPv4Read.ManagementIPv4(t.Context())
	if err != nil || got.Mode != "dhcp" || got.Configured != nil || got.Effective != nil ||
		got.NameServers == nil || len(got.NameServers) != 0 {
		t.Fatalf("management IPv4 in DHCP mode = %+v, %v", got, err)
	}
}

func profileForFixture(t *testing.T, model draftFixtureModel) profile {
	t.Helper()
	for _, p := range profiles {
		if p.model == model.model && p.firmware == model.firmware {
			return p
		}
	}
	t.Fatalf("no profile for %s %s", model.model, model.firmware)
	return profile{}
}

func checkFixtureManagement(t *testing.T, conn *switches.Connection) {
	t.Helper()
	if conn.ManagementIPv4Read == nil {
		t.Fatal("management reader is missing")
	}
	got, err := conn.ManagementIPv4Read.ManagementIPv4(t.Context())
	network := &switches.IPv4Network{Address: "192.0.2.20/24", Gateway: "192.0.2.1"}
	want := switches.ManagementIPv4{Interface: "Vlan1", Mode: "static", Configured: network,
		Effective: network, NameServers: []string{"192.0.2.53"}, DNSEnabled: true}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("management IPv4 = %+v, %v; want %+v", got, err, want)
	}
}

func TestManagementIPv4RejectsIncompleteSettings(t *testing.T) {
	target, _ := newFixture(t, nil, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/api/system/settings/mgmtinterface" {
			return false
		}
		_, _ = w.Write([]byte(strings.Replace(managementReply, "255.255.255.0", "255.0.255.0", 1)))
		return true
	})
	conn, err := Connect(t.Context(), target, true, credentials(t))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if conn.ManagementIPv4Read == nil {
		t.Fatal("management reader is missing")
	}
	if _, err := conn.ManagementIPv4Read.ManagementIPv4(t.Context()); err == nil {
		t.Fatal("accepted a non-contiguous subnet mask")
	}
}
