package snmpdaemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gosnmp/gosnmp"

	"github.com/cavanaug/lancontrol/internal/snmpadapter"
	"github.com/cavanaug/lancontrol/internal/snmpadapter/config"
	"github.com/cavanaug/lancontrol/internal/switchclient"
)

const (
	uptimeOID   = ".1.3.6.1.2.1.1.3.0"
	unknownOID  = ".1.3.6.1.2.1.1.2.0"
	portCount   = ".1.3.6.1.2.1.2.1.0"
	sysNameBase = ".1.3.6.1.2.1.1.5"
)

type readObserver struct {
	views  atomic.Int32
	demand atomic.Uint32
}

func (o *readObserver) View() snmpadapter.View {
	o.views.Add(1)
	return snmpadapter.View{}
}

func (o *readObserver) Demand(groups snmpadapter.Group) { o.demand.Or(uint32(groups)) }

func fixtureEndpoint(t *testing.T, stateDir, targetID, community string, user config.User, source readSource) *endpoint {
	t.Helper()
	target := config.Target{
		ID: targetID, Listen: netip.MustParseAddrPort("127.0.0.1:0"),
		SNMP: config.SNMP{Community: community}, Refresh: snmpadapter.DefaultRefreshOptions(),
	}
	if user.Name != "" {
		target.SNMP.Users = []config.User{user}
	}
	ep, err := openEndpoint(t.Context(), stateDir, 32473, target, source) // RFC 5612 example PEN, loopback only.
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
	return ep
}

func initClient(t *testing.T, ep *endpoint, client *gosnmp.GoSNMP) {
	t.Helper()
	addr := ep.server.Address().(*net.UDPAddr)
	client.Target, client.Port = addr.IP.String(), uint16(addr.Port)
	client.Timeout = 250 * time.Millisecond
	if err := client.Connect(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Conn.Close() })
}

func monitorUser() config.User {
	return config.User{Name: "monitor", AuthPassphrase: "fixture-sha256", PrivacyPassphrase: "fixture-aes128"}
}

func authPriv(user config.User) *gosnmp.GoSNMP {
	return &gosnmp.GoSNMP{
		Version: gosnmp.Version3, MsgFlags: gosnmp.AuthPriv, SecurityModel: gosnmp.UserSecurityModel,
		SecurityParameters: &gosnmp.UsmSecurityParameters{
			UserName: user.Name, AuthenticationProtocol: gosnmp.SHA256,
			AuthenticationPassphrase: user.AuthPassphrase, PrivacyProtocol: gosnmp.AES,
			PrivacyPassphrase: user.PrivacyPassphrase,
		},
	}
}

func TestEndpointGETPinsOneViewAndRequestsOnlyNeededGroups(t *testing.T) {
	source := new(readObserver)
	ep := fixtureEndpoint(t, t.TempDir(), "east", "east-read", monitorUser(), source)
	client := &gosnmp.GoSNMP{Version: gosnmp.Version2c, Community: "east-read"}
	initClient(t, ep, client)

	reply, err := client.Get([]string{sysNameBase, unknownOID, uptimeOID})
	if err != nil || reply.Error != gosnmp.NoError || len(reply.Variables) != 3 {
		t.Fatalf("mixed GET = %+v, %v", reply, err)
	}
	if response := reply.Variables; response[0].Type != gosnmp.NoSuchInstance ||
		response[1].Type != gosnmp.NoSuchObject || response[2].Type != gosnmp.TimeTicks {
		t.Fatalf("unexpected bindings: %+v", response)
	}
	if source.views.Load() != 1 || source.demand.Load() != 0 {
		t.Fatalf("mixed GET opened %d views and demanded %d", source.views.Load(), source.demand.Load())
	}

	reply, err = client.Get([]string{sysNameBase + ".0", portCount})
	if err != nil || reply.Error != gosnmp.GenErr || reply.ErrorIndex != 1 {
		t.Fatalf("cold system and port inventory = %+v, %v; want genErr at binding 1", reply, err)
	}
	if got := snmpadapter.Group(source.demand.Load()); got != snmpadapter.PortGroup|snmpadapter.SystemGroup {
		t.Fatalf("mixed GET demanded %d; want ports and system settings", got)
	}
}

func TestEndpointAuthPrivDiscoveryDoesNotReadSwitch(t *testing.T) {
	source := new(readObserver)
	user := monitorUser()
	ep := fixtureEndpoint(t, t.TempDir(), "east", "", user, source)
	client := authPriv(user)
	initClient(t, ep, client)
	reply, err := client.Get([]string{uptimeOID})
	if err != nil || reply.Error != gosnmp.NoError || len(reply.Variables) != 1 || reply.Variables[0].Type != gosnmp.TimeTicks {
		t.Fatalf("authPriv GET after discovery = %+v, %v", reply, err)
	}
	if source.views.Load() != 1 || source.demand.Load() != 0 {
		t.Fatalf("discovery dispatched a read: views=%d demand=%d", source.views.Load(), source.demand.Load())
	}
}

func TestEndpointAuthPrivDiscoversSameEngineAfterRestart(t *testing.T) {
	dir := t.TempDir()
	user := monitorUser()
	getEngine := func(ep *endpoint) *gosnmp.UsmSecurityParameters {
		t.Helper()
		client := authPriv(user)
		initClient(t, ep, client)
		reply, err := client.Get([]string{uptimeOID})
		if err != nil || reply.Error != gosnmp.NoError {
			t.Fatalf("authPriv GET: %+v, %v", reply, err)
		}
		return reply.SecurityParameters.(*gosnmp.UsmSecurityParameters)
	}
	first := fixtureEndpoint(t, dir, "east", "", user, new(readObserver))
	before := getEngine(first)
	if err := first.close(); err != nil {
		t.Fatal(err)
	}
	after := getEngine(fixtureEndpoint(t, dir, "east", "", user, new(readObserver)))
	if after.AuthoritativeEngineID == "" || after.AuthoritativeEngineID != before.AuthoritativeEngineID ||
		after.AuthoritativeEngineBoots != before.AuthoritativeEngineBoots+1 {
		t.Fatal("engine identity was not retained with an advanced boots count")
	}
}

func TestEndpointAuthPrivServesFromPreviousEngineMarker(t *testing.T) {
	dir := t.TempDir()
	const id = "80007ed9050123456789abcdef0123456789abcdef"
	for _, ext := range []string{".state", ".pending"} {
		path := filepath.Join(dir, "snmp-engine-65617374"+ext)
		data := "switchctl-snmp-engine-v1\n65617374\n" + id + "\n4\n"
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	user := monitorUser()
	ep := fixtureEndpoint(t, dir, "east", "", user, new(readObserver))
	client := authPriv(user)
	initClient(t, ep, client)
	reply, err := client.Get([]string{uptimeOID})
	if err != nil || reply.Error != gosnmp.NoError {
		t.Fatalf("authPriv GET after upgrade: %+v, %v", reply, err)
	}
	params := reply.SecurityParameters.(*gosnmp.UsmSecurityParameters)
	if fmt.Sprintf("%x", params.AuthoritativeEngineID) != id || params.AuthoritativeEngineBoots != 5 {
		t.Fatalf("wire engine identity or boots changed unexpectedly: %x, %d", params.AuthoritativeEngineID, params.AuthoritativeEngineBoots)
	}
}

func switchBackend(t *testing.T, sfpStatus string) (switchclient.Config, *atomic.Int32) {
	return switchBackendWithPortRead(t, sfpStatus, nil)
}

func switchBackendWithPortRead(t *testing.T, sfpStatus string, portRead func(context.Context)) (switchclient.Config, *atomic.Int32) {
	t.Helper()
	reads := new(atomic.Int32)
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.RequestURI() {
		case "GET /login.cgi":
			io.WriteString(w, `<title>SL-SWTGW218AS</title>
<form name="login" method="post" action="login.cgi"><input name="username"><input name="password"><input name="Response"></form>`)
		case "POST /login.cgi":
			if err := r.ParseForm(); err != nil || r.Form.Get("username") != "fixture" || r.Form.Get("password") != "demo-only" {
				http.Error(w, "fixture credentials missing", http.StatusUnauthorized)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "session", Value: "fixture", Path: "/"})
			io.WriteString(w, "<html>Signed in</html>")
		case "GET /info.cgi":
			if _, err := r.Cookie("session"); err != nil {
				http.Error(w, "fixture needs login", http.StatusUnauthorized)
				return
			}
			io.WriteString(w, `<table>
<tr><th>Device Model:</th><td>SL-SWTGW218AS</td></tr>
<tr><th>Hardware Version:</th><td><input value="V1.1"></td></tr>
<tr><th>Firmware Version:</th><td>V1.9</td></tr>
<tr><th>MAC Address:</th><td>02:00:00:00:00:01</td></tr></table>`)
		case "GET /port.cgi":
			if _, err := r.Cookie("session"); err != nil {
				http.Error(w, "fixture needs login", http.StatusUnauthorized)
				return
			}
			reads.Add(1)
			if portRead != nil {
				portRead(r.Context())
			}
			io.WriteString(w, `<table><tr><th>Port</th><th>State</th><th colspan="2">Speed/Duplex</th><th>Config</th><th>Actual</th></tr>
<tr><th>Config</th><th>Actual</th></tr>`)
			for port := 1; port <= 9; port++ {
				state := "Link Down"
				if port == 9 {
					state = sfpStatus
				}
				fmt.Fprintf(w, `<tr><td>Port %d</td><td>Enable</td><td>Auto</td><td>%s</td><td>Enable</td><td>Disable</td></tr>`, port, state)
			}
			io.WriteString(w, "</table>")
		case "GET /vlan.cgi?page=port_based":
			if _, err := r.Cookie("session"); err != nil {
				http.Error(w, "fixture needs login", http.StatusUnauthorized)
				return
			}
			io.WriteString(w, `<table><tr><th>Port</th><th>PVID</th><th>Accepted Frame Type</th></tr>`)
			for port := 1; port <= 9; port++ {
				fmt.Fprintf(w, "<tr><td>Port %d</td><td>%d</td><td>All</td></tr>", port, 100+port)
			}
			io.WriteString(w, "</table>")
		default:
			t.Errorf("unexpected request to switch fixture: %s %s", r.Method, r.URL.RequestURI())
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(httpServer.Close)
	return switchclient.Config{
		Host: httpServer.URL, Username: "fixture", Password: "demo-only", AllowHTTP: true, VerifiedOnly: true,
	}, reads
}

func switchFixture(t *testing.T, stateDir, targetID, sfpStatus string) (*snmpadapter.Target, *atomic.Int32) {
	t.Helper()
	backend, reads := switchBackend(t, sfpStatus)
	worker, err := snmpadapter.NewSwitchTarget(targetID, filepath.Join(stateDir, targetID+".ifindex.json"),
		backend, snmpadapter.DefaultRefreshOptions(), false)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- worker.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	return worker, reads
}

func waitForPacket(t *testing.T, client *gosnmp.GoSNMP, oid string) gosnmp.SnmpPDU {
	t.Helper()
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		packet, err := client.Get([]string{oid})
		if err == nil && packet.Error == gosnmp.NoError && len(packet.Variables) == 1 {
			return packet.Variables[0]
		}
		select {
		case <-tick.C:
		case <-deadline.C:
			t.Fatalf("OID %s unavailable: %+v, %v", oid, packet, err)
		}
	}
}

func TestColdIFMIBWalkReturnsAllPortsOnFirstAttempt(t *testing.T) {
	dir := t.TempDir()
	user := monitorUser()
	worker, reads := switchFixture(t, dir, "cold", "10GFull")
	ep := fixtureEndpoint(t, dir, "cold", "", user, worker)
	client := authPriv(user)
	initClient(t, ep, client)
	if reads.Load() != 0 {
		t.Fatal("starting the endpoint polled the idle switch")
	}

	for _, table := range []struct {
		root, column string
	}{
		{".1.3.6.1.2.1.2", ".1.3.6.1.2.1.2.2.1.8."},
		{".1.3.6.1.2.1.31.1.1", ".1.3.6.1.2.1.31.1.1.1.1."},
	} {
		rows, err := client.BulkWalkAll(table.root)
		if err != nil {
			t.Fatal(err)
		}
		count := 0
		for _, row := range rows {
			if strings.HasPrefix(row.Name, table.column) {
				count++
			}
		}
		if count != 9 {
			t.Fatalf("first walk of %s returned %d of 9 expected port rows", table.root, count)
		}
	}
	if reads.Load() != 1 {
		t.Fatalf("first scrape performed %d backend port reads, want 1", reads.Load())
	}
}

func TestColdReadDoesNotBlockAgentUptime(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	backend, _ := switchBackendWithPortRead(t, "10GFull", func(ctx context.Context) {
		close(started)
		select {
		case <-release:
		case <-ctx.Done():
		}
	})
	defer close(release)
	user := monitorUser()
	cfg := config.Config{StateDir: t.TempDir(), EngineEnterprise: 32473, Targets: []config.Target{{
		ID: "cold", Listen: netip.MustParseAddrPort("127.0.0.1:0"), Switch: backend,
		Refresh: snmpadapter.DefaultRefreshOptions(), SNMP: config.SNMP{Users: []config.User{user}},
	}}}
	address := netip.MustParseAddrPort(strings.TrimPrefix(startFixtureDaemon(t, cfg)["cold"], "udp:"))
	connect := func(timeout time.Duration) *gosnmp.GoSNMP {
		client := authPriv(user)
		client.Target, client.Port, client.Timeout = address.Addr().String(), address.Port(), timeout
		if err := client.Connect(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { client.Conn.Close() })
		return client
	}
	cold, other := connect(3*time.Second), connect(250*time.Millisecond)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = cold.Get([]string{portCount})
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("cold read did not reach the switch")
	}
	reply, err := other.Get([]string{uptimeOID})
	if err != nil || reply.Error != gosnmp.NoError || len(reply.Variables) != 1 || reply.Variables[0].Type != gosnmp.TimeTicks {
		t.Fatalf("uptime read while switch read was stalled: %+v, %v", reply, err)
	}
	select {
	case <-done:
		t.Fatal("cold port read unexpectedly finished")
	default:
	}
}

func TestTwoLoopbackSwitchAgents(t *testing.T) {
	dir := t.TempDir()
	eastUser := monitorUser()
	westUser := config.User{Name: "monitor", AuthPassphrase: "west-fixture-sha256", PrivacyPassphrase: "west-fixture-aes128"}
	east, eastReads := switchFixture(t, dir, "east", "10GFull")
	west, westReads := switchFixture(t, dir, "west", "Link Down")
	epA := fixtureEndpoint(t, dir, "east", "", eastUser, east)
	epB := fixtureEndpoint(t, dir, "west", "west-fixture", westUser, west)

	a, b := authPriv(eastUser), authPriv(westUser)
	initClient(t, epA, a)
	initClient(t, epB, b)
	legacy := &gosnmp.GoSNMP{Version: gosnmp.Version2c, Community: "west-fixture"}
	initClient(t, epB, legacy)
	oper9 := ".1.3.6.1.2.1.2.2.1.8.9"

	if got := waitForPacket(t, a, oper9); got.Type != gosnmp.Integer || got.Value != 1 {
		t.Fatalf("east operational state = %+v; want up", got)
	}
	if westReads.Load() != 0 {
		t.Fatal("east query refreshed west")
	}
	if got := waitForPacket(t, b, oper9); got.Type != gosnmp.Integer || got.Value != 2 {
		t.Fatalf("west operational state = %+v; want down", got)
	}
	idA := a.SecurityParameters.(*gosnmp.UsmSecurityParameters).AuthoritativeEngineID
	idB := b.SecurityParameters.(*gosnmp.UsmSecurityParameters).AuthoritativeEngineID
	if idA == "" || idB == "" || idA == idB {
		t.Fatal("the two SNMPv3 targets did not discover distinct engine IDs")
	}
	speed := ".1.3.6.1.2.1.31.1.1.1.15.9"
	if got := waitForPacket(t, a, speed); got.Type != gosnmp.Gauge32 || got.Value != uint(10000) {
		t.Fatalf("east ifHighSpeed.9 = %+v; want 10000 Mbps", got)
	}
	assertWalk := func(run func(string, gosnmp.WalkFunc) error) {
		t.Helper()
		var order []string
		prefix := ".1.3.6.1.2.1.2.2.1.1"
		if err := run(prefix, func(pdu gosnmp.SnmpPDU) error {
			order = append(order, pdu.Name)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if len(order) != 9 || order[0] != prefix+".1" || order[8] != prefix+".9" {
			t.Fatalf("walk ifIndex = %v", order)
		}
	}
	a.MaxRepetitions = 1
	assertWalk(a.BulkWalk)
	assertWalk(legacy.Walk)
	if got := waitForPacket(t, a, ".1.3.6.1.2.1.31.1.1.1.6.9"); got.Type != gosnmp.NoSuchInstance {
		t.Fatalf("generic packet totals did not leave ifHCInOctets absent: %+v", got)
	}
	if eastReads.Load() != 1 || westReads.Load() != 1 {
		t.Fatalf("walks made extra backend reads: east=%d west=%d", eastReads.Load(), westReads.Load())
	}
}

func trafficCounterBackend(t *testing.T) (switchclient.Config, *atomic.Int32) {
	t.Helper()
	var statsReads atomic.Int32
	device := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			io.WriteString(w, `<link rel="icon" href="/faviconTrendnet.ico"><div id="app"></div><script>this["webpackJsonpswitch-new-gui"]</script>`)
		case "/static/js/module_name.js":
			io.WriteString(w, `{'modelName': 'TEG-3102WS'}`)
		case "/api/system/login":
			io.WriteString(w, `{"restful_res":{"errCode":0,"message":"Success","token":"fixture-token","timeout":300}}`)
		case "/api/system/status":
			io.WriteString(w, `{"restful_res":{"errCode":0,"systemInfo":{"modelName":"TEG-3102WS","hardwareVersion":"v1.0R","firmwareVersion":"v1.00.16","protocolVersion":"v3.01.347","totalPorts":10,"fiberPortCount":2}}}`)
		case "/api/system/logout":
			io.WriteString(w, `{"restful_res":{"errCode":0}}`)
		case "/login.cgi", "/cgi/get.cgi":
			http.NotFound(w, r) // Read-only probes for other families.
		case "/api/ports/portprofile":
			var ports []map[string]any
			for id := 1; id <= 10; id++ {
				media := "Copper"
				if id > 8 {
					media = "Fiber"
				}
				ports = append(ports, map[string]any{"portNo": id, "portMediaType": media})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"restful_res": map[string]any{"errCode": 0, "portProfile": ports}})
		case "/api/ports/sfpinfomation/9", "/api/ports/sfpinfomation/10":
			io.WriteString(w, `{"restful_res":{"errCode":0,"SFPInformation":{"SFP":{"Present":false,"ConnectorType":"N/A"}}}}`)
		case "/api/ports":
			var ports []map[string]any
			for id := 1; id <= 10; id++ {
				ports = append(ports, map[string]any{
					"portID": fmt.Sprint(id), "pvid": 1, "enable": true, "description": "",
					"linkSpeed": "Disabled", "linkSpeedConf": "Auto", "acceptFrameType": "acceptAll", "flowControl": true,
				})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"restful_res": map[string]any{"errCode": 0, "portConfs": ports}})
		case "/api/ports/statistics/":
			statsReads.Add(1)
			var ports []map[string]any
			for id := 1; id <= 10; id++ {
				ports = append(ports, map[string]any{
					"portNo": id, "rx_64_octets": "4294967303", "rx_discard_frames": "0",
					"rx_unicast_frames": "3", "rx_non_unicast_frames": "2", "rx_error_frames": "1",
					"tx_unicast_frames": "5", "tx_non_unicast_frames": "0", "tx_error_frames": "0",
				})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"restful_res": map[string]any{"errCode": 0, "portStats": ports}})
		default:
			t.Errorf("unexpected fixture URL: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(device.Close)
	return switchclient.Config{
		Host: device.URL, Username: "fixture", Password: "fixture-only", AllowHTTP: true, VerifiedOnly: true,
	}, &statsReads
}

func TestEndpointPublishesTypedTrafficCounters(t *testing.T) {
	backend, statsReads := trafficCounterBackend(t)
	user := monitorUser()
	cfg := config.Config{StateDir: t.TempDir(), EngineEnterprise: 32473, Targets: []config.Target{{
		ID: "traffic", Listen: netip.MustParseAddrPort("127.0.0.1:0"),
		Switch:  backend,
		Refresh: snmpadapter.DefaultRefreshOptions(), SNMP: config.SNMP{Users: []config.User{user}},
	}}}
	address := startFixtureDaemon(t, cfg)["traffic"]
	addr, err := net.ResolveUDPAddr("udp", strings.TrimPrefix(address, "udp:"))
	if err != nil {
		t.Fatal(err)
	}
	client := authPriv(user)
	client.Target, client.Port, client.Timeout = "127.0.0.1", uint16(addr.Port), 250*time.Millisecond
	if err := client.Connect(); err != nil {
		t.Fatal(err)
	}
	defer client.Conn.Close()
	if got := waitForPacket(t, client, portCount); got.Type != gosnmp.Integer || got.Value != 10 {
		t.Fatalf("port count = %+v", got)
	}
	if statsReads.Load() != 0 {
		t.Fatal("reading inventory triggered a statistics poll")
	}
	if got := waitForPacket(t, client, ".1.3.6.1.2.1.31.1.1.1.6.10"); got.Type != gosnmp.Counter64 || got.Value != uint64(4294967303) {
		t.Fatalf("ifHCInOctets.10 = %+v", got)
	}
	if got := waitForPacket(t, client, ".1.3.6.1.2.1.2.2.1.13.10"); got.Type != gosnmp.Counter32 || got.Value != uint(0) {
		t.Fatalf("ifInDiscards.10 = %+v", got)
	}
	if os.Getenv("LANCONTROL_SNMPD_NETSNMP") == "1" {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "snmpget", "-m", "", "-On", "-r", "0", "-t", "1", "-v3", "-l", "authPriv",
			"-u", user.Name, "-a", "SHA-256", "-A", user.AuthPassphrase, "-x", "AES", "-X", user.PrivacyPassphrase,
			address, ".1.3.6.1.2.1.31.1.1.1.6.10", ".1.3.6.1.2.1.2.2.1.13.10")
		cmd.Env = append(os.Environ(), "SNMPCONFPATH="+cfg.StateDir)
		reply, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(reply), "Counter64: 4294967303") ||
			!strings.Contains(string(reply), "Counter32: 0") {
			t.Fatalf("independent counter GET: %v\n%s", err, reply)
		}
	}
	if statsReads.Load() != 1 {
		t.Fatalf("expected one statistics poll, got %d", statsReads.Load())
	}
}

func TestEndpointCounterRequestsDemandCounterGroup(t *testing.T) {
	source := new(readObserver)
	ep := fixtureEndpoint(t, t.TempDir(), "counters", "counters-read", monitorUser(), source)
	client := &gosnmp.GoSNMP{Version: gosnmp.Version2c, Community: "counters-read"}
	initClient(t, ep, client)

	for _, tc := range []struct {
		name string
		run  func() (*gosnmp.SnmpPacket, error)
	}{
		{"GET ifInOctets.1", func() (*gosnmp.SnmpPacket, error) {
			return client.Get([]string{".1.3.6.1.2.1.2.2.1.10.1"})
		}},
		{"GETNEXT ifInOctets", func() (*gosnmp.SnmpPacket, error) {
			return client.GetNext([]string{".1.3.6.1.2.1.2.2.1.10"})
		}},
		{"GETNEXT ifInUcastPkts", func() (*gosnmp.SnmpPacket, error) {
			return client.GetNext([]string{".1.3.6.1.2.1.2.2.1.11"})
		}},
		{"GETNEXT ifHCInOctets", func() (*gosnmp.SnmpPacket, error) {
			return client.GetNext([]string{".1.3.6.1.2.1.31.1.1.1.6"})
		}},
		{"GETBULK ifInOctets", func() (*gosnmp.SnmpPacket, error) {
			return client.GetBulk([]string{".1.3.6.1.2.1.2.2.1.10"}, 0, 5)
		}},
		{"GETBULK ifInUcastPkts", func() (*gosnmp.SnmpPacket, error) {
			return client.GetBulk([]string{".1.3.6.1.2.1.2.2.1.11"}, 0, 5)
		}},
		{"GETBULK ifHCInOctets", func() (*gosnmp.SnmpPacket, error) {
			return client.GetBulk([]string{".1.3.6.1.2.1.31.1.1.1.6"}, 0, 5)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source.demand.Store(0)
			reply, err := tc.run()
			if err != nil || reply.Error != gosnmp.GenErr {
				t.Fatalf("%s = %+v, %v; want genErr on cold view", tc.name, reply, err)
			}
			if got := snmpadapter.Group(source.demand.Load()); got != snmpadapter.CounterGroup {
				t.Fatalf("%s demanded %d, want CounterGroup (%d)", tc.name, got, snmpadapter.CounterGroup)
			}
		})
	}
}

func TestColdCounterWalkPopulatesTrafficCountersOnFirstAttempt(t *testing.T) {
	backend, statsReads := trafficCounterBackend(t)
	user := monitorUser()
	cfg := config.Config{StateDir: t.TempDir(), EngineEnterprise: 32473, Targets: []config.Target{{
		ID: "traffic-walk", Listen: netip.MustParseAddrPort("127.0.0.1:0"),
		Switch:  backend,
		Refresh: snmpadapter.DefaultRefreshOptions(), SNMP: config.SNMP{Users: []config.User{user}},
	}}}
	address := startFixtureDaemon(t, cfg)["traffic-walk"]
	addr, err := net.ResolveUDPAddr("udp", strings.TrimPrefix(address, "udp:"))
	if err != nil {
		t.Fatal(err)
	}
	client := authPriv(user)
	client.Target, client.Port, client.Timeout = "127.0.0.1", uint16(addr.Port), 2*time.Second
	if err := client.Connect(); err != nil {
		t.Fatal(err)
	}
	defer client.Conn.Close()

	// Cold BulkWalkAll on ifInOctets must lazily demand PortGroup+CounterGroup and
	// return all 10 port rows on the first attempt without pre-warming.
	for _, tc := range []struct {
		root  string
		kind  gosnmp.Asn1BER
		value any
	}{
		{".1.3.6.1.2.1.2.2.1.10", gosnmp.Counter32, uint(7)},
		{".1.3.6.1.2.1.2.2.1.11", gosnmp.Counter32, uint(3)},
		{".1.3.6.1.2.1.2.2.1.17", gosnmp.Counter32, uint(5)},
		{".1.3.6.1.2.1.31.1.1.1.6", gosnmp.Counter64, uint64(4294967303)},
	} {
		rows, err := client.BulkWalkAll(tc.root)
		if err != nil {
			t.Fatalf("BulkWalkAll(%s): %v", tc.root, err)
		}
		if len(rows) != 10 {
			t.Fatalf("BulkWalkAll(%s) returned %d rows, want 10", tc.root, len(rows))
		}
		for i, row := range rows {
			wantOID := fmt.Sprintf("%s.%d", tc.root, i+1)
			if row.Name != wantOID || row.Type != tc.kind || row.Value != tc.value {
				t.Fatalf("row %d of %s = %+v, want %s (%v=%v)", i, tc.root, row, wantOID, tc.kind, tc.value)
			}
		}
	}
	// Unreported outbound octets stay absent even when outbound packet counters are present.
	for _, omitted := range []string{".1.3.6.1.2.1.2.2.1.16", ".1.3.6.1.2.1.31.1.1.1.10"} {
		rows, err := client.BulkWalkAll(omitted)
		if err != nil || len(rows) != 0 {
			t.Fatalf("BulkWalkAll(%s) = %d rows, %v; want 0 omitted rows", omitted, len(rows), err)
		}
	}
	next, err := client.GetNext([]string{".1.3.6.1.2.1.2.2.1.10"})
	if err != nil || next.Error != gosnmp.NoError || len(next.Variables) != 1 ||
		next.Variables[0].Name != ".1.3.6.1.2.1.2.2.1.10.1" || next.Variables[0].Value != uint(7) {
		t.Fatalf("GetNext(ifInOctets) = %+v, %v", next, err)
	}
	if statsReads.Load() != 1 {
		t.Fatalf("expected one statistics poll across all counter walks, got %d", statsReads.Load())
	}
}

func TestLegacyPacketOnlySwitchOmitsUnqualifiedCounterSubtrees(t *testing.T) {
	dir := t.TempDir()
	user := monitorUser()
	worker, reads := switchFixture(t, dir, "sodola", "10GFull")
	ep := fixtureEndpoint(t, dir, "sodola", "", user, worker)
	client := authPriv(user)
	initClient(t, ep, client)
	client.Timeout = 2 * time.Second
	// Limit repetitions to one so a walk past empty counter columns stops at
	// dot3Duplex/ifHighSpeed instead of spilling into unmocked STP/FDB pages.
	client.MaxRepetitions = 1

	for _, root := range []string{
		".1.3.6.1.2.1.2.2.1.10",
		".1.3.6.1.2.1.2.2.1.11",
		".1.3.6.1.2.1.31.1.1.1.6",
	} {
		rows, err := client.BulkWalkAll(root)
		if err != nil {
			t.Fatalf("BulkWalkAll(%s): %v", root, err)
		}
		if len(rows) != 0 {
			t.Fatalf("BulkWalkAll(%s) on legacy packet-only switch returned %d rows (%+v), want 0", root, len(rows), rows)
		}
	}
	// GetNext advances cleanly past empty counter columns to the next populated MIB object.
	next, err := client.GetNext([]string{".1.3.6.1.2.1.2.2.1.10"})
	if err != nil || next.Error != gosnmp.NoError || len(next.Variables) != 1 ||
		next.Variables[0].Name != ".1.3.6.1.2.1.10.7.2.1.19.9" {
		t.Fatalf("GetNext(ifInOctets) = %+v, %v; want dot3Duplex.9", next, err)
	}
	// Inventory and PVID subtrees still populate normally.
	for _, tc := range []struct {
		root string
		want int
	}{
		{".1.3.6.1.2.1.2.2.1.2", 9},        // ifDescr
		{".1.3.6.1.2.1.2.2.1.8", 9},        // ifOperStatus
		{".1.3.6.1.2.1.17.7.1.4.5.1.1", 9}, // dot1qPvid
	} {
		rows, err := client.BulkWalkAll(tc.root)
		if err != nil || len(rows) != tc.want {
			t.Fatalf("BulkWalkAll(%s) = %d rows, %v; want %d", tc.root, len(rows), err, tc.want)
		}
	}
	if reads.Load() != 1 {
		t.Fatalf("expected one backend port read, got %d", reads.Load())
	}
}

func TestNetSNMPInteroperability(t *testing.T) {
	if os.Getenv("LANCONTROL_SNMPD_NETSNMP") != "1" {
		t.Skip("set LANCONTROL_SNMPD_NETSNMP=1 to run the independent loopback client")
	}
	dir := t.TempDir()
	eastUser := monitorUser()
	westUser := config.User{Name: "monitor", AuthPassphrase: "west-fixture-sha256", PrivacyPassphrase: "west-fixture-aes128"}
	east, eastReads := switchBackend(t, "10GFull")
	west, westReads := switchBackend(t, "Link Down")
	cfg := config.Config{StateDir: dir, EngineEnterprise: 32473, Targets: []config.Target{
		{
			ID: "east", Listen: netip.MustParseAddrPort("127.0.0.1:0"), Switch: east,
			Refresh: snmpadapter.DefaultRefreshOptions(), SNMP: config.SNMP{Users: []config.User{eastUser}},
		},
		{
			ID: "west", Listen: netip.MustParseAddrPort("127.0.0.1:0"), Switch: west,
			Refresh: snmpadapter.DefaultRefreshOptions(), SNMP: config.SNMP{Community: "west-fixture-ro", Users: []config.User{westUser}},
		},
	}}
	addresses := startFixtureDaemon(t, cfg)
	command := func(name string, args ...string) (string, error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Env = append(os.Environ(), "MIBS=", "SNMPCONFPATH="+dir)
		output, err := cmd.CombinedOutput()
		return string(output), err
	}
	v3 := func(user config.User) []string {
		return []string{"-On", "-r", "0", "-t", "1", "-v3", "-l", "authPriv", "-u", user.Name,
			"-a", "SHA-256", "-A", user.AuthPassphrase, "-x", "AES", "-X", user.PrivacyPassphrase}
	}
	warm := func(targetID string, user config.User, oid, want string) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for {
			out, err := command("snmpget", append(v3(user), addresses[targetID], oid)...)
			if err == nil && strings.Contains(out, want) {
				return
			}
			if err == nil || !strings.Contains(out, "genError") || time.Now().After(deadline) {
				t.Fatalf("Net-SNMP GET %s %s: %v\n%s", targetID, oid, err, out)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	oper9 := ".1.3.6.1.2.1.2.2.1.8.9"
	warm("east", eastUser, oper9, "INTEGER: 1")
	if westReads.Load() != 0 {
		t.Fatal("polling east sent traffic to the idle west switch")
	}
	warm("west", westUser, oper9, "INTEGER: 2")
	warm("east", eastUser, ".1.3.6.1.2.1.10.7.2.1.19.9", "INTEGER: 3")
	warm("east", eastUser, ".1.3.6.1.2.1.17.7.1.4.5.1.1.9", "Gauge32: 109")

	out, err := command("snmpget", append(v3(eastUser), addresses["east"], unknownOID, portCount)...)
	if err != nil || !strings.Contains(out, "No Such Object") || !strings.Contains(out, "INTEGER: 9") {
		t.Fatalf("mixed Net-SNMP GET: %v\n%s", err, out)
	}
	index := ".1.3.6.1.2.1.2.2.1.1"
	// Use a repetition count of one so the final successor is in the same
	// IF table; reaching unrelated cold groups is tested separately.
	out, err = command("snmpbulkwalk", append(v3(eastUser), "-Cr1", addresses["east"], index)...)
	if err != nil || !strings.Contains(out, index+".9 = INTEGER: 9") {
		t.Fatalf("Net-SNMP GETBULK walk: %v\n%s", err, out)
	}
	out, err = command("snmpwalk", "-On", "-r", "0", "-t", "1", "-v2c", "-c", "west-fixture-ro", addresses["west"], index)
	if err != nil || !strings.Contains(out, index+".1 = INTEGER: 1") {
		t.Fatalf("Net-SNMP v2c walk: %v\n%s", err, out)
	}
	if eastReads.Load() != 1 || westReads.Load() != 1 {
		t.Fatalf("independent client made %d east and %d west port reads; want one each", eastReads.Load(), westReads.Load())
	}
}

type readyListener struct {
	Message string `json:"msg"`
	Target  string `json:"target"`
	Listen  string `json:"listen"`
}

type readiness struct {
	listeners chan readyListener
}

func (r readiness) Write(p []byte) (int, error) {
	var event readyListener
	if json.Unmarshal(p, &event) == nil && event.Message == "SNMP listener ready" {
		r.listeners <- event
	}
	return len(p), nil
}

func startFixtureDaemon(t *testing.T, cfg config.Config) map[string]string {
	t.Helper()
	listeners := make(chan readyListener, len(cfg.Targets))
	logger := slog.New(slog.NewJSONHandler(readiness{listeners}, nil))
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	var runErr error
	go func() {
		defer close(stopped)
		runErr = Run(ctx, cfg, logger)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-stopped:
			if runErr != nil {
				t.Error(runErr)
			}
		case <-time.After(5 * time.Second):
			t.Error("daemon did not shut down")
		}
	})
	addresses := make(map[string]string)
	for range cfg.Targets {
		select {
		case listener := <-listeners:
			addresses[listener.Target] = "udp:" + listener.Listen
		case <-stopped:
			t.Fatalf("daemon stopped during startup: %v", runErr)
		case <-time.After(5 * time.Second):
			t.Fatal("daemon startup timed out")
		}
	}
	return addresses
}

func TestEndpointCommunitiesAreScopedToTarget(t *testing.T) {
	dir := t.TempDir()
	east, west := new(readObserver), new(readObserver)
	epA := fixtureEndpoint(t, dir, "east", "east-read", monitorUser(), east)
	epB := fixtureEndpoint(t, dir, "west", "west-read", monitorUser(), west)
	client := &gosnmp.GoSNMP{Version: gosnmp.Version2c, Community: "east-read"}
	initClient(t, epB, client)
	if reply, err := client.Get([]string{portCount}); err == nil {
		t.Fatalf("wrong-target community got a response: %+v", reply)
	}
	if east.views.Load() != 0 || west.views.Load() != 0 {
		t.Fatal("an unauthorized request opened a view")
	}
	client = &gosnmp.GoSNMP{Version: gosnmp.Version2c, Community: "east-read"}
	initClient(t, epA, client)
	if reply, err := client.Get([]string{uptimeOID}); err != nil || reply.Error != gosnmp.NoError {
		t.Fatalf("authorized request failed: %+v, %v", reply, err)
	}
}

func TestV2cOnlyEndpointDoesNotReserveAV3Engine(t *testing.T) {
	dir := t.TempDir()
	ep := fixtureEndpoint(t, dir, "east", "legacy-read", config.User{}, new(readObserver))
	client := &gosnmp.GoSNMP{Version: gosnmp.Version2c, Community: "legacy-read"}
	initClient(t, ep, client)
	if reply, err := client.Get([]string{uptimeOID}); err != nil || reply.Error != gosnmp.NoError {
		t.Fatalf("v2c GET: %+v, %v", reply, err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("v2c-only server wrote engine state: %v, %v", entries, err)
	}
}
