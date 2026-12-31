package trendnetrest

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const (
	loginPage     = `<html><link rel="icon" href="/faviconTrendnet.ico"><div id="app"></div><script>this["webpackJsonpswitch-new-gui"]</script></html>`
	modelMarker   = `{'modelName': 'TEG-3102WS'}`
	fixtureBundle = `// synthetic TRENDnet web UI fixture`
	loginReply    = `{"restful_res":{"errCode":0,"message":"Success","token":"fixture-token","timeout":300}}`
	deviceInfo    = `{"restful_res":{"errCode":0,"systemInfo":{"modelName":"TEG-3102WS","hardwareVersion":"v1.0R","firmwareVersion":"v1.00.16","protocolVersion":"v3.01.347","totalPorts":10,"fiberPortCount":2}}}`
	deviceVLANs   = `{"restful_res":{"errCode":0,"vlanConfs":[
		{"vlanID":50,"vlanName":"fixture","tagged_ports":"3,9-10,t1-t2","untagged_ports":"2","forbidden_ports":"8","advertise_state":true},
		{"vlanID":1,"vlanName":"default","tagged_ports":"","untagged_ports":"1,3-10","forbidden_ports":"","advertise_state":true}
	]}}`
)

type fixture struct {
	overrides map[string]string
	login     atomic.Int32
	logout    atomic.Int32
	portReads atomic.Int32
}

// Apply locks are shared by the account. Unique synthetic identities keep
// separate test processes from contending for the same fixture's lock.
func fixtureDeviceMAC(kind byte) string {
	pid := uint32(os.Getpid())
	return fmt.Sprintf("02:%02x:%02x:%02x:%02x:%02x", byte(pid>>24), byte(pid>>16), byte(pid>>8), byte(pid), kind)
}

func newFixture(t *testing.T, overrides map[string]string, routes ...func(http.ResponseWriter, *http.Request) bool) (string, *fixture) {
	t.Helper()
	handler, f := newFixtureHandler(t, overrides, routes...)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server.URL, f
}

func newFixtureHandler(t *testing.T, overrides map[string]string, routes ...func(http.ResponseWriter, *http.Request) bool) (http.Handler, *fixture) {
	t.Helper()
	f := &fixture{overrides: overrides}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, route := range routes {
			if route(w, r) {
				return
			}
		}
		path := r.URL.Path
		method, auth := http.MethodGet, ""
		var reply string
		switch path {
		case "/":
			reply = loginPage
		case "/static/js/module_name.js":
			reply = modelMarker
		case writeBundle:
			reply = fixtureBundle
		case "/api/system/login":
			method, reply = http.MethodPatch, loginReply
			f.login.Add(1)
			var request map[string]string
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil ||
				!reflect.DeepEqual(request, map[string]string{"user": "fixture-user", "password": `synthetic"\secret`}) ||
				r.Header.Get("Content-Type") != "text/plain;charset=UTF-8" {
				t.Error("login request does not match native JSON request")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
		case "/api/system/status":
			auth, reply = "Bearer fixture-token", deviceInfo
		case "/api/ports/portprofile":
			auth, reply = "Bearer fixture-token", portProfileReply(t)
		case "/api/customize_vlan":
			auth, reply = "Bearer fixture-token", deviceVLANs
		case "/api/ports":
			f.portReads.Add(1)
			auth, reply = "Bearer fixture-token", portReply(t, nil)
		case "/api/ports/sfpinfomation/9", "/api/ports/sfpinfomation/10":
			auth, reply = "Bearer fixture-token", `{"restful_res":{"errCode":0,"SFPInformation":{"SFP":{"Present":false,"ConnectorType":"N/A"}}}}`
		case "/api/system/settings/mgmtinterface":
			auth, reply = "Bearer fixture-token", managementReply
		case "/api/system/logout":
			f.logout.Add(1)
			method, auth, reply = http.MethodPatch, "Bearer fixture-token", `{"restful_res":{"errCode":0}}`
			if r.ContentLength != 0 {
				t.Error("unexpected logout payload")
			}
		default:
			t.Errorf("unexpected request %s %s", r.Method, path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Method != method || r.Header.Get("Authorization") != auth {
			t.Errorf("unexpected request method or authorization for %s", path)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if override, ok := f.overrides[path]; ok {
			reply = override
		}
		_, _ = w.Write([]byte(reply))
	}), f
}

func portProfileReply(t *testing.T) string {
	var rows []map[string]any
	for i := 10; i >= 1; i-- {
		media := "Copper"
		if i > 8 {
			media = "Fiber"
		}
		rows = append(rows, map[string]any{"portNo": i, "portMediaType": media})
	}
	return tableReply(t, "portProfile", rows)
}

func portReply(t *testing.T, change func([]map[string]any) []map[string]any) string {
	return portReplyWithCount(t, 10, change)
}

func portReplyWithCount(t *testing.T, total int, change func([]map[string]any) []map[string]any) string {
	var rows []map[string]any
	for i := total; i >= 1; i-- {
		row := map[string]any{
			"portID": strconv.Itoa(i), "pvid": 1, "enable": true, "description": "", "linkSpeed": "Disabled",
			"linkSpeedConf": "Auto", "acceptFrameType": "acceptAll", "flowControl": true,
			"802_1p": 0, "isolation": false, "ingressFilter": true, "mtu": 1522,
			"portSecMaxCount": 0, "tagged_vlans": "", "untagged_vlans": "1",
		}
		if i == 2 {
			row["pvid"], row["linkSpeed"], row["acceptFrameType"] = 50, "2_5G", "untaggedOnly"
			row["description"], row["untagged_vlans"] = "fixture uplink", "50"
		}
		if i == 3 || i >= 9 {
			row["tagged_vlans"] = "50"
		}
		if i == 9 {
			row["enable"], row["flowControl"], row["acceptFrameType"] = false, false, "taggedOnly"
		}
		rows = append(rows, row)
		if i <= 8 {
			rows = append(rows, map[string]any{"portID": "t" + strconv.Itoa(i), "pvid": 1, "enable": true,
				"description": "", "linkSpeed": "Disabled", "linkSpeedConf": "Auto", "acceptFrameType": "acceptAll"})
		}
	}
	if change != nil {
		rows = change(rows)
	}
	return tableReply(t, "portConfs", rows)
}

func tableReply(t *testing.T, name string, rows []map[string]any) string {
	t.Helper()
	data, err := json.Marshal(map[string]any{"restful_res": map[string]any{"errCode": 0, name: rows}})
	if err != nil {
		t.Error(err)
	}
	return string(data)
}

func credentials(t *testing.T) switches.Credentials {
	return func(usernameRequired bool) (string, string, error) {
		if !usernameRequired {
			t.Error("the native login requires a username")
		}
		return "fixture-user", `synthetic"\secret`, nil
	}
}

func TestQualifiedWriteUI(t *testing.T) {
	target, _ := newFixture(t, map[string]string{
		"/":                  strings.Replace(loginPage, "</html>", `<script src="/static/js/main.3a004a2c.chunk.js"></script></html>`, 1),
		"/api/system/status": strings.Replace(deviceInfo, `"modelName":`, `"macAddr":"02:00:00:00:03:10","modelName":`, 1),
	})
	conn, err := connect(t.Context(), target, true, credentials(t), []profile{withFixtureWriteDigest(profiles[0])})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if conn.VLANWrite == nil || conn.InterfaceWrite == nil {
		t.Fatal("qualified firmware UI did not enable the write services")
	}
	unverified, err := Connect(t.Context(), target, true, credentials(t))
	if err != nil {
		t.Fatal(err)
	}
	defer unverified.Close()
	if unverified.VLANWrite != nil || unverified.InterfaceWrite != nil {
		t.Fatal("a matching asset name alone must not qualify writes")
	}
}

func TestWriteBundleProbeFailureKeepsDirectReads(t *testing.T) {
	target, _ := newFixture(t, map[string]string{
		"/":                  strings.Replace(loginPage, "</html>", `<script src="/static/js/main.3a004a2c.chunk.js"></script></html>`, 1),
		"/api/system/status": strings.Replace(deviceInfo, `"modelName":`, `"macAddr":"02:00:00:00:03:10","modelName":`, 1),
	}, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != writeBundle {
			return false
		}
		http.Error(w, "fixture UI unavailable", http.StatusServiceUnavailable)
		return true
	})
	conn, err := Connect(t.Context(), target, true, credentials(t))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if conn.WriteCapabilityError == nil || conn.VLANWrite != nil || conn.InterfaceWrite != nil {
		t.Fatal("a failed asset probe did not report uncertain write capabilities")
	}
	if vlans, err := conn.VLAN.VLANs(t.Context()); err != nil || len(vlans) == 0 {
		t.Fatalf("direct inventory was blocked by the asset probe: %v", err)
	}
}

func TestPortStatusReadsSFPModuleMedia(t *testing.T) {
	const fiber = `{"restful_res":{"errCode":0,"SFPInformation":{"SFP":{"Present":true,"ConnectorType":"LC  [ 0x07 ]"}}}}`
	for _, test := range []struct {
		name, reply string
		module      switches.SFPModule
	}{
		{"rj45", `{"SFP":{"Present":true,"ConnectorType":"RJ45  [ 0x22 ]"}}`, switches.SFPModuleRJ45},
		{"dac", `{"SFP":{"Present":true,"ConnectorType":"Copper Pigtail  [ 0x21 ]"}}`, switches.SFPModuleDAC},
		{"empty cage", `{"SFP":{"Present":false,"ConnectorType":"LC  [ 0x07 ]"}}`, switches.SFPModuleEmpty},
		{"no presence reading", `{"SFP":{"ConnectorType":"LC  [ 0x07 ]"}}`, switches.SFPModuleUnknown},
		{"no separable connector", `{"SFP":{"Present":true,"ConnectorType":"No separable connector  [ 0x23 ]"}}`, switches.SFPModuleUnknown},
		{"malformed response", `{"SFP":"unexpected"}`, switches.SFPModuleUnknown},
	} {
		t.Run(test.name, func(t *testing.T) {
			target, _ := newFixture(t, map[string]string{
				"/api/ports/sfpinfomation/9":  fiber,
				"/api/ports/sfpinfomation/10": `{"restful_res":{"errCode":0,"SFPInformation":` + test.reply + `}}`,
			})
			conn, err := Connect(t.Context(), target, true, credentials(t))
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			rows, err := conn.Status.PortStatus(t.Context())
			if err != nil || len(rows) != 10 {
				t.Fatalf("port status: %v, %v", rows, err)
			}
			if rows[8].Port != "9" || rows[8].SFPModule != switches.SFPModuleFiber ||
				rows[9].Port != "10" || rows[9].SFPModule != test.module {
				t.Errorf("SFP ports: %+v, %+v", rows[8], rows[9])
			}
			for _, row := range rows[:8] {
				if row.SFPModule != switches.SFPModuleUnknown {
					t.Errorf("unexpected module at copper port %s: %v", row.Port, row.SFPModule)
				}
			}
		})
	}
}

func TestPortStatusKeepsResponsiveSFPWhenPeerTimesOut(t *testing.T) {
	target, _ := newFixture(t, nil, func(w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case "/api/ports/sfpinfomation/9":
			<-r.Context().Done()
		case "/api/ports/sfpinfomation/10":
			if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer fixture-token" {
				t.Error("SFP diagnostics did not use an authenticated GET")
			}
			fmt.Fprint(w, `{"restful_res":{"errCode":0,"SFPInformation":{"SFP":{"Present":true,"ConnectorType":"LC  [ 0x07 ]"}}}}`)
		default:
			return false
		}
		return true
	})
	conn, err := Connect(t.Context(), target, true, credentials(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	rows, err := conn.Status.PortStatus(t.Context())
	if err != nil || len(rows) != 10 {
		t.Fatalf("port status: %v, %v", rows, err)
	}
	if rows[8].SFPModule != switches.SFPModuleUnknown || rows[9].SFPModule != switches.SFPModuleFiber {
		t.Fatalf("SFP modules: port 9 = %v, port 10 = %v", rows[8].SFPModule, rows[9].SFPModule)
	}
}

func TestConnectAndRead(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	target, fixture := newFixture(t, nil)
	conn, err := Connect(ctx, target, true, credentials(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	want := switches.Identity{Brand: "TRENDnet", Model: "TEG-3102WS", Hardware: "v1.0R", Firmware: "v1.00.16"}
	if got := conn.Identity(); got != want {
		t.Fatalf("identity = %+v, want %+v", got, want)
	}
	services := conn.Services
	if services != (switches.Services{
		VLAN: services.VLAN, PortVLAN: services.PortVLAN, Status: services.Status, Inventory: services.Inventory,
		Counters: services.Counters, TrafficCounters: services.Counters, CounterDiscards: true, MAC: services.MAC, LLDP: services.LLDP,
		STP: services.STP, IGMP: services.IGMP, Loop: services.Loop, ManagementIPv4Read: services.ManagementIPv4Read,
		ManagementUplink: services.ManagementUplink,
	}) || services.VLAN == nil || services.PortVLAN == nil || services.Status == nil || services.Inventory == nil {
		t.Fatal("expected read-only inventory and diagnostics")
	}

	vlans, err := conn.VLAN.VLANs(ctx)
	wantVLANs := []switches.VLAN{
		{ID: 1, Name: "default", Tagged: []string{}, Untagged: []string{"1", "3", "4", "5", "6", "7", "8", "9", "10"}},
		{ID: 50, Name: "fixture", Tagged: []string{"3", "9", "10", "t1", "t2"}, Untagged: []string{"2"}},
	}
	if err != nil || !reflect.DeepEqual(vlans, wantVLANs) {
		t.Fatalf("VLANs = %+v, %v; want %+v", vlans, err, wantVLANs)
	}
	ports, err := conn.PortVLAN.PortVLANs(ctx)
	isolated := false
	if err != nil || len(ports) != 10 ||
		!reflect.DeepEqual(ports[1], switches.PortVLAN{Port: "2", PVID: 50, Admission: "Untagged Only", Isolated: &isolated}) ||
		!reflect.DeepEqual(ports[8], switches.PortVLAN{Port: "9", PVID: 1, Admission: "Tagged Only", Isolated: &isolated}) ||
		!reflect.DeepEqual(ports[9], switches.PortVLAN{Port: "10", PVID: 1, Admission: "All", Isolated: &isolated}) {
		t.Fatalf("port VLANs = %+v, %v", ports, err)
	}
	status, err := conn.Status.PortStatus(ctx)
	if err != nil || len(status) != 10 {
		t.Fatalf("port status = %+v, %v", status, err)
	}
	checkStatus := func(row switches.PortStatus, enabled, up bool, negotiated, description string) {
		t.Helper()
		if row.Enabled == nil || *row.Enabled != enabled || row.LinkUp == nil || *row.LinkUp != up ||
			row.Description == nil || *row.Description != description ||
			row.Speed != "Auto" || row.Negotiated != negotiated {
			t.Errorf("unexpected status for port %s: %+v", row.Port, row)
		}
	}
	checkStatus(status[0], true, false, "", "")
	checkStatus(status[1], true, true, "2.5Gbps Full", "fixture uplink")
	checkStatus(status[8], false, false, "", "")
	beforeSnapshot := fixture.portReads.Load()
	inventory, err := conn.Inventory.Inventory(ctx)
	if err != nil || !reflect.DeepEqual(inventory.VLANs, vlans) || len(inventory.Interfaces) != 10 ||
		inventory.LAGs == nil || len(inventory.LAGs) != 0 || fixture.portReads.Load() != beforeSnapshot+1 {
		t.Fatalf("inventory = %+v, %v", inventory, err)
	}
	for i := range ports {
		want := switches.InterfaceFromPort(ports[i], status[i])
		if !reflect.DeepEqual(inventory.Interfaces[i], want) {
			t.Errorf("inventory port %d = %+v; want %+v", i+1, inventory.Interfaces[i], want)
		}
	}
	if inventory.Interfaces[1].Admission != "untagged-only" || inventory.Interfaces[8].Admission != "tagged-only" {
		t.Fatalf("unexpected normalized admissions: %+v", inventory.Interfaces)
	}
	cancel()
	conn.Close()
	conn.Close()
	if fixture.login.Load() != 1 || fixture.logout.Load() != 1 {
		t.Fatalf("requests: login %d, logout %d", fixture.login.Load(), fixture.logout.Load())
	}
	if _, err := conn.VLAN.VLANs(context.Background()); err == nil {
		t.Fatal("read succeeded after session close")
	}
}

func TestDiagnosticTables(t *testing.T) {
	target, _ := newFixture(t, nil, func(w http.ResponseWriter, r *http.Request) bool {
		replies := map[string]string{
			"/api/macaddr":     `{"restful_res":{"errCode":0,"macaddrConfs":{"macAddrTable":[{"macAddr":"02:00:00:00:00:0A","vlanID":50,"mode":"Dynamic","portID":"2"}]}}}`,
			"/api/lldp/remote": `{"restful_res":{"errCode":0,"lldpRemoteInfo":[{"portNo":2,"chassisID":"02:00:00:00:00:0A","remoteID":"7","sysName":"Peer","sysDescption":"Fixture router","remoteIp":"192.0.2.12","capaSupport":{"bridge":true,"router":true},"capaEnable":{"router":true}}]}}`,
			"/api/igmp":        `{"restful_res":{"errCode":0,"igmpConfs":{"enable":true,"vlan":[{"vlanID":50,"groupList":[{"groupIpAddr":"239.0.0.7","groupMember":"2-3"}]}]}}}`,
		}
		body, ok := replies[r.URL.Path]
		if !ok {
			return false
		}
		if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer fixture-token" {
			t.Error("diagnostic did not use an authenticated GET")
		}
		_, _ = w.Write([]byte(body))
		return true
	})
	conn, err := Connect(t.Context(), target, true, credentials(t))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if conn.MAC == nil || conn.LLDP == nil || conn.IGMP == nil {
		t.Fatal("diagnostics missing on the qualified profile")
	}
	macs, err := conn.MAC.MACTable(t.Context())
	if err != nil || !reflect.DeepEqual(macs, []switches.MACEntry{{VLAN: 50, Address: "02:00:00:00:00:0a", Type: "Dynamic", Port: "2"}}) {
		t.Fatalf("MAC table = %v, %v", macs, err)
	}
	neighbors, err := conn.LLDP.LLDPNeighbors(t.Context())
	if err != nil || !reflect.DeepEqual(neighbors, []switches.Neighbor{{
		LocalPort: "2", RemotePort: "7", ChassisID: "02:00:00:00:00:0A", SystemName: "Peer",
		SystemDescription: "Fixture router", ManagementAddresses: []string{"192.0.2.12"},
		SupportedCapabilities: []string{"bridge", "router"}, EnabledCapabilities: []string{"router"},
	}}) {
		t.Fatalf("neighbors = %v, %v", neighbors, err)
	}
	igmp, err := conn.IGMP.IGMPSnooping(t.Context())
	if err != nil || !igmp.Enabled || len(igmp.Groups) != 2 || igmp.Groups[1].Port != "3" {
		t.Fatalf("IGMP = %v, %v", igmp, err)
	}
}

func TestNativeBackupUsesOnlyQualifiedDownload(t *testing.T) {
	for _, path := range []string{"backup/fixture.cfg", "http://example.invalid/backup/fixture.cfg", "backup/../api/system/status", "backup/fixture.cfg?other=1"} {
		t.Run(path, func(t *testing.T) {
			var downloads atomic.Int32
			const native = "fixture configuration\x00\xab\xcd"
			target, _ := newFixture(t, map[string]string{
				"/": strings.Replace(loginPage, "</html>", `<script src="`+writeBundle+`"></script></html>`, 1),
			}, func(w http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path != "/api/system/config/backup" && r.URL.Path != "/backup/fixture.cfg" {
					return false
				}
				if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer fixture-token" {
					t.Error("backup did not use an authenticated GET")
				}
				if r.URL.Path == "/api/system/config/backup" {
					fmt.Fprintf(w, `{"restful_res":{"errCode":0,"configBackup":{"backupURL":%q,"fileName":"fixture.cfg"}}}`, path)
				} else {
					downloads.Add(1)
					_, _ = w.Write([]byte(native))
				}
				return true
			})
			conn, err := connect(t.Context(), target, true, credentials(t), []profile{withFixtureWriteDigest(profiles[0])})
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if conn.Backup == nil {
				t.Fatal("qualified TRENDnet REST profile cannot export configuration")
			}
			data, err := conn.Backup.NativeBackup(t.Context())
			if path == "backup/fixture.cfg" {
				if err != nil || string(data) != native || downloads.Load() != 1 {
					t.Fatalf("backup was not faithfully exported: downloads=%d err=%v", downloads.Load(), err)
				}
			} else if err == nil || downloads.Load() != 0 {
				t.Fatalf("unqualified backup URL was accepted: downloads=%d err=%v", downloads.Load(), err)
			}
		})
	}
}

func withFixtureWriteDigest(p profile) profile {
	p.writeBundle.digest = fmt.Sprintf("%x", sha256.Sum256([]byte(fixtureBundle)))
	return p
}

func TestConnectRequiresBothPublicFingerprints(t *testing.T) {
	for _, overrides := range []map[string]string{
		{"/": `<html><div id="app"></div><script>this["webpackJsonpswitch-new-gui"]</script></html>`},
		{"/static/js/module_name.js": `{'modelName': 'another-model'}`},
		{"/static/js/module_name.js": strings.Repeat("x", 4096)},
	} {
		target, fixture := newFixture(t, overrides)
		called := false
		conn, err := Connect(t.Context(), target, true, func(bool) (string, string, error) {
			called = true
			return "", "", nil
		})
		if conn != nil || !errors.Is(err, switches.ErrNoMatch) || called || fixture.login.Load() != 0 {
			t.Fatalf("unrecognized login: connection %v, error %v, credentials requested %t", conn, err, called)
		}
	}
}

func TestConnectDoesNotForwardLoginRedirect(t *testing.T) {
	var redirected atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		redirected.Store(true)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer other.Close()
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			_, _ = w.Write([]byte(loginPage))
		case "/static/js/module_name.js":
			_, _ = w.Write([]byte(modelMarker))
		case "/api/system/login":
			http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer target.Close()
	conn, err := Connect(t.Context(), target.URL, true, credentials(t))
	if conn != nil || err == nil || errors.Is(err, switches.ErrNoMatch) || redirected.Load() {
		t.Fatalf("redirected login: connection %v, error %v, redirect followed %t", conn, err, redirected.Load())
	}
}

func TestConnectRejectsUnqualifiedSession(t *testing.T) {
	for _, tc := range []struct {
		name, path, reply string
		unsupported       bool
		logout            int32
	}{
		{"native auth error", "/api/system/login", `{"restful_res":{"errCode":2606,"message":"fixture-secret"}}`, false, 0},
		{"missing token", "/api/system/login", `{"restful_res":{"errCode":0}}`, false, 0},
		{"first login", "/api/system/login", strings.Replace(loginReply, `"timeout":300`, `"forceChangePassword":1`, 1), true, 1},
		{"model", "/api/system/status", strings.Replace(deviceInfo, "TEG-3102WS", "TEG-other", 1), true, 1},
		{"hardware", "/api/system/status", strings.Replace(deviceInfo, "v1.0R", "v2.0R", 1), true, 1},
		{"firmware", "/api/system/status", strings.Replace(deviceInfo, "v1.00.16", "v1.00.17", 1), true, 1},
		{"protocol", "/api/system/status", strings.Replace(deviceInfo, "v3.01.347", "v4.00.000", 1), true, 1},
		{"port count", "/api/system/status", strings.Replace(deviceInfo, `"totalPorts":10`, `"totalPorts":12`, 1), true, 1},
		{"port layout", "/api/ports/portprofile", strings.Replace(portProfileReply(t), "Fiber", "Copper", 1), true, 1},
		{"invalid identity payload", "/api/system/status", `{"restful_res":{"errCode":0,"systemInfo":"fixture-secret"}}`, false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target, fixture := newFixture(t, map[string]string{tc.path: tc.reply})
			conn, err := Connect(t.Context(), target, true, credentials(t))
			if conn != nil || err == nil || errors.Is(err, switches.ErrNoMatch) ||
				errors.Is(err, switches.ErrUnsupported) != tc.unsupported ||
				strings.Contains(err.Error(), "fixture-secret") || fixture.logout.Load() != tc.logout {
				t.Fatalf("connection %v, error %v, logout requests %d", conn, err, fixture.logout.Load())
			}
		})
	}
}

func TestMalformedReads(t *testing.T) {
	for _, tc := range []struct {
		name, path, reply string
	}{
		{"missing envelope code", "/api/customize_vlan", strings.Replace(deviceVLANs, `"errCode":0,`, "", 1)},
		{"missing membership", "/api/customize_vlan", strings.Replace(deviceVLANs, `"tagged_ports":"",`, "", 1)},
		{"overlapping membership", "/api/customize_vlan", strings.Replace(deviceVLANs, `"untagged_ports":"2"`, `"untagged_ports":"9"`, 1)},
		{"unknown member", "/api/customize_vlan", strings.Replace(deviceVLANs, "9-10", "9-11", 1)},
		{"mixed range", "/api/customize_vlan", strings.Replace(deviceVLANs, "9-10", "9-t3", 1)},
		{"missing physical port", "/api/ports", portReply(t, func(rows []map[string]any) []map[string]any { return rows[1:] })},
		{"duplicate physical port", "/api/ports", portReply(t, func(rows []map[string]any) []map[string]any { return append(rows, rows[0]) })},
		{"missing enable", "/api/ports", portReply(t, func(rows []map[string]any) []map[string]any {
			delete(rows[0], "enable")
			return rows
		})},
		{"unknown admission", "/api/ports", portReply(t, func(rows []map[string]any) []map[string]any {
			rows[0]["acceptFrameType"] = "futureMode"
			return rows
		})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target, _ := newFixture(t, map[string]string{tc.path: tc.reply})
			conn, err := Connect(t.Context(), target, true, credentials(t))
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if _, err := conn.Inventory.Inventory(t.Context()); err == nil {
				t.Fatal("malformed native table was accepted")
			}
		})
	}
}

func TestVLANsRejectsMissingDefaultVLAN(t *testing.T) {
	target, _ := newFixture(t, map[string]string{
		"/api/customize_vlan": strings.Replace(deviceVLANs, `"vlanID":1,`, `"vlanID":2,`, 1),
	})
	conn, err := Connect(t.Context(), target, true, credentials(t))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	if rows, err := conn.VLAN.VLANs(t.Context()); rows != nil || err == nil || !strings.Contains(err.Error(), "VLAN 1") {
		t.Fatalf("VLAN read = %+v, %v; want an error for missing VLAN 1", rows, err)
	}
}

func TestInventoryRejectsPhysicalPVIDMissingFromVLANs(t *testing.T) {
	target, _ := newFixture(t, map[string]string{
		"/api/customize_vlan": strings.Replace(deviceVLANs, `"vlanID":50,`, `"vlanID":51,`, 1),
	})
	conn, err := Connect(t.Context(), target, true, credentials(t))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	inventory, err := conn.Inventory.Inventory(t.Context())
	if inventory.VLANs != nil || inventory.Interfaces != nil || err == nil ||
		!strings.Contains(err.Error(), "port 2") || !strings.Contains(err.Error(), "PVID 50") {
		t.Fatalf("inventory = %+v, %v; want an error for port 2's unresolved PVID 50", inventory, err)
	}
}
