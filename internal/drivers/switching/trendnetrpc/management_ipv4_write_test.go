package trendnetrpc

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

func TestRPCManagementIPv4Discovery(t *testing.T) {
	for _, tc := range []struct {
		name                              string
		boot, fault                       string
		verifiedOnly, wantPlan, wantApply bool
	}{
		{name: "exact stock", wantPlan: true, wantApply: true},
		{name: "verified only", verifiedOnly: true, wantPlan: true, wantApply: true},
		{name: "wrong boot", boot: "2.00.002"},
		{name: "wrong edit asset", fault: "wrong asset"},
		{name: "asset probe unavailable", fault: "asset unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture, client := newChangeSetFixture(t)
			fixture.mu.Lock()
			fixture.ipv4Fixture = &managementIPv4RPCFixture{t: t, fault: tc.fault}
			if tc.boot != "" {
				fixture.boot = tc.boot
			}
			fixture.mu.Unlock()
			ctx := t.Context()
			if tc.verifiedOnly {
				ctx = webmgmt.WithVerifiedOnly(ctx)
			}
			_, info, err := Discover(ctx, client.origin.String(), true, func() (string, string, error) {
				return "fixture", "test-only", nil
			})
			if err != nil || !info.ManagementIPv4 || info.ManagementIPv4Plan != tc.wantPlan ||
				info.ManagementIPv4Write != tc.wantApply {
				t.Fatalf("discovery: %+v, %v", info, err)
			}
		})
	}
}

func TestRPCManagementIPv4RoundTrip(t *testing.T) {
	fixture, client := newManagementIPv4RPCFixture(t, "")
	ctx := webmgmt.WithVerifiedOnly(t.Context())
	move := switches.ManagementIPv4Intent{Mode: new("static"), Address: new("192.0.2.20/24"), Gateway: new("192.0.2.1")}
	preview, err := client.PlanManagementIPv4(t.Context(), move)
	if err != nil || !preview.Changed || preview.After.(switches.ManagementIPv4).Configured.Address != *move.Address {
		t.Fatalf("preview: %+v, %v", preview, err)
	}
	move.Expected = new(preview.Before.(switches.ManagementIPv4))
	fixture.assertCalls(t, "CheckIPv4")
	result, err := client.ApplyManagementIPv4(ctx, move)
	assertManagementIPv4RPCResult(t, result, err, "192.0.2.20/24", switches.IPv4Verified)
	fixture.assertCalls(t, "CheckIPv4", "CheckIPv4", "IpAddrModify")

	next := *client.origin
	next.Host = net.JoinHostPort("192.0.2.20", next.Port())
	atNew := &Client{http: client.http, origin: &next, username: client.username, password: client.password}
	move.Expected = nil
	noOp, err := atNew.ApplyManagementIPv4(ctx, move)
	if err != nil || noOp.Changed {
		t.Fatalf("no-op: %+v, %v", noOp, err)
	}
	fixture.assertCalls(t, "CheckIPv4", "CheckIPv4", "IpAddrModify")
	result, err = atNew.ApplyManagementIPv4(ctx, switches.ManagementIPv4Intent{
		Mode: new("static"), Address: new("192.0.2.10/24"), Gateway: new("192.0.2.1"),
	})
	assertManagementIPv4RPCResult(t, result, err, "192.0.2.10/24", switches.IPv4Verified)
	fixture.assertCalls(t, "CheckIPv4", "CheckIPv4", "IpAddrModify", "CheckIPv4", "IpAddrModify")
}

func TestTRENDnetStockWritesShareChassisLockWithManagementIPv4(t *testing.T) {
	_, client := newManagementIPv4RPCFixture(t, "")
	lock, err := writeLockKey("mac-02:00:00:00:00:01")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	err = client.withWriteSession(t.Context(), true, func(*session) error {
		t.Error("unrelated write reached the operation despite a held chassis lock")
		return nil
	})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("write under a held chassis lock = %v, want conflict", err)
	}
}

func TestRPCManagementIPv4Preflight(t *testing.T) {
	for _, tc := range []struct {
		name, fault string
		intent      switches.ManagementIPv4Intent
		plan        bool
		wantErr     error
		calls       []string
	}{
		{name: "off subnet", intent: switches.ManagementIPv4Intent{Address: new("192.0.3.20/24")}, wantErr: switches.ErrUnsupported},
		{name: "different prefix", intent: switches.ManagementIPv4Intent{Address: new("192.0.2.20/25")}, wantErr: switches.ErrUnsupported},
		{name: "network address", intent: switches.ManagementIPv4Intent{Address: new("192.0.2.0/24")}, wantErr: switches.ErrInvalidRequest},
		{name: "DHCP", intent: switches.ManagementIPv4Intent{Mode: new("dhcp")}, wantErr: switches.ErrUnsupported},
		{name: "gateway", intent: switches.ManagementIPv4Intent{Gateway: new("192.0.2.2")}, wantErr: switches.ErrUnsupported},
		{name: "address and changed gateway", intent: switches.ManagementIPv4Intent{
			Address: new("192.0.2.20/24"), Gateway: new("192.0.2.2"),
		}, wantErr: switches.ErrUnsupported},
		{name: "DNS", intent: switches.ManagementIPv4Intent{NameServers: new([]string{"192.0.2.2"})}, wantErr: switches.ErrUnsupported},
		{name: "stale baseline", intent: switches.ManagementIPv4Intent{Address: new("192.0.2.20/24"), Expected: &switches.ManagementIPv4{}}, wantErr: switches.ErrConflict},
		{name: "native validation rejects preview", fault: "reject CheckIPv4", plan: true, wantErr: switches.ErrInvalidRequest, calls: []string{"CheckIPv4"}},
		{name: "native validation rejects apply", fault: "reject CheckIPv4", wantErr: switches.ErrInvalidRequest, calls: []string{"CheckIPv4"}},
		{name: "unknown binding", fault: "unknown VLAN", wantErr: switches.ErrConflict},
		{name: "duplicate management index", fault: "duplicate link index", wantErr: switches.ErrConflict},
		{name: "ambiguous current address", fault: "ambiguous address", wantErr: switches.ErrConflict},
		{name: "current address must match origin", fault: "wrong source", wantErr: switches.ErrConflict},
		{name: "destination already assigned", fault: "duplicate destination", wantErr: switches.ErrConflict},
		{name: "destination is a DNS server", fault: "destination is DNS", wantErr: switches.ErrConflict},
		{name: "destination is a non-default next hop", fault: "destination is route next hop", wantErr: switches.ErrConflict},
		{name: "cloud managed", fault: "cloud managed", wantErr: switches.ErrConflict},
		{name: "DHCP baseline", fault: "DHCP baseline", wantErr: switches.ErrUnsupported},
		{name: "source locked", fault: "source locked", wantErr: ErrConflict},
		{name: "destination locked", fault: "destination locked", wantErr: ErrConflict},
		{name: "same chassis locked through another interface", fault: "chassis locked", wantErr: ErrConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture, client := newManagementIPv4RPCFixture(t, tc.fault)
			ctx := t.Context()
			if tc.fault == "source locked" || tc.fault == "destination locked" {
				address := "192.0.2.20"
				if tc.fault == "source locked" {
					address = "192.0.2.10"
				}
				lock, err := writeLock(netip.MustParseAddr(address))
				if err != nil {
					t.Fatal(err)
				}
				defer lock.Close()
			}
			if tc.fault == "chassis locked" {
				home, err := os.UserHomeDir()
				if err != nil {
					t.Fatal(err)
				}
				dir := filepath.Join(home, stateDir)
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
				lock, err := lockDeviceFile(dir, "mac-02:00:00:00:00:01")
				if err != nil {
					t.Fatal(err)
				}
				defer lock.Close()
			}
			if tc.intent.Address == nil && tc.intent.Mode == nil && tc.intent.Gateway == nil && tc.intent.NameServers == nil {
				tc.intent.Address = new("192.0.2.20/24")
			}
			var err error
			if tc.plan {
				_, err = client.PlanManagementIPv4(ctx, tc.intent)
			} else {
				_, err = client.ApplyManagementIPv4(ctx, tc.intent)
			}
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("preflight error = %v, want %v", err, tc.wantErr)
			}
			fixture.assertCalls(t, tc.calls...)
		})
	}
}

func TestRPCManagementIPv4Outcomes(t *testing.T) {
	for _, tc := range []struct {
		fault, verification string
	}{
		{"missing acknowledgement", switches.IPv4Verified},
		{"malformed acknowledgement", switches.IPv4Verified},
		{"temporary login outage", switches.IPv4Verified},
		{"readback unavailable", switches.IPv4Acknowledged},
		{"no acknowledgement or readback", ""},
		{"wrong device", ""},
		{"wrong profile", ""},
		{"wrong VLAN", ""},
		{"unrelated link down", switches.IPv4Verified},
		{"management link down", ""},
		{"wrong VLAN and addresses unavailable", ""},
		{"wrong DNS", ""},
		{"wrong route", ""},
		{"unchanged address", ""},
	} {
		t.Run(tc.fault, func(t *testing.T) {
			fixture, client := newManagementIPv4RPCFixture(t, tc.fault)
			result, err := client.ApplyManagementIPv4(t.Context(), switches.ManagementIPv4Intent{Address: new("192.0.2.20/24")})
			if tc.verification != "" {
				assertManagementIPv4RPCResult(t, result, err, "192.0.2.20/24", tc.verification)
			} else if !errors.Is(err, switches.ErrApplyUncertain) {
				t.Fatalf("wanted uncertain outcome: %+v, %v", result, err)
			}
			fixture.assertCalls(t, "CheckIPv4", "IpAddrModify")
		})
	}
}

func TestRPCManagementIPv4ReadDoesNotRequireVLANBinding(t *testing.T) {
	_, client := newManagementIPv4RPCFixture(t, "unreported VLAN")
	got, err := client.ManagementIPv4(t.Context())
	if err != nil || got.Configured == nil || got.Configured.Address != "192.0.2.10/24" {
		t.Fatalf("management read: %+v, %v", got, err)
	}
}

func assertManagementIPv4RPCResult(t *testing.T, result switches.Result, err error, address, verification string) {
	t.Helper()
	if err != nil || !result.Changed || result.Verification != verification {
		t.Fatalf("apply result: %+v, %v", result, err)
	}
	if verification == switches.IPv4Acknowledged {
		if result.After != nil {
			t.Fatalf("acknowledgement claims readback: %+v", result)
		}
		return
	}
	after, ok := result.After.(switches.ManagementIPv4)
	if !ok || after.Interface != "System" || after.Mode != "static" || after.Configured == nil ||
		after.Configured.Address != address || after.Configured.Gateway != "192.0.2.1" ||
		!after.DNSEnabled || !reflect.DeepEqual(after.NameServers, []string{"192.0.2.53"}) {
		t.Fatalf("verified readback: %+v", result.After)
	}
}

type managementIPv4RPCFixture struct {
	t              *testing.T
	address, fault string
	calls          []string
	moveSent       bool
	loginDelayed   bool
	owner          *changeSetFixture
}

func newManagementIPv4RPCFixture(t *testing.T, fault string) (*managementIPv4RPCFixture, *Client) {
	t.Helper()
	fixture, client := newChangeSetFixture(t)
	ipv4 := &managementIPv4RPCFixture{t: t, address: "192.0.2.10", fault: fault, owner: fixture}
	fixture.mu.Lock()
	fixture.ipv4Fixture = ipv4
	fixture.mu.Unlock()
	// Give the two emulated origins usable IPv4 addresses, but send all HTTP
	// traffic to the same loopback fixture. HTTP Host distinguishes the origins.
	local := client.origin.Host
	client.origin.Host = net.JoinHostPort(ipv4.address, client.origin.Port())
	transport := client.http.Transport.(*http.Transport).Clone()
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, local)
	}
	client.http.Transport = transport
	return ipv4, client
}

func (f *managementIPv4RPCFixture) assertCalls(t *testing.T, want ...string) {
	t.Helper()
	f.owner.mu.Lock()
	defer f.owner.mu.Unlock()
	if !reflect.DeepEqual(f.calls, want) {
		t.Fatalf("native actions = %v, want %v", f.calls, want)
	}
}

func (f *managementIPv4RPCFixture) serve(w http.ResponseWriter, req *http.Request, reply func(any)) bool {
	host, _, _ := net.SplitHostPort(req.Host)
	if f.address != "" && host != f.address {
		http.Error(w, "no management service", http.StatusInternalServerError)
		return true
	}
	switch req.URL.Path {
	case loginPath:
		if f.moveSent && f.fault == "temporary login outage" && !f.loginDelayed {
			f.loginDelayed = true
			http.Error(w, "login not ready", http.StatusServiceUnavailable)
			return true
		}
	case "/main.html":
		_, _ = io.WriteString(w, `<script>var chunks={"chunk-56d1f948":"26d18b05"};</script><script src="/static/js/app.d38fe595.gzip.js"></script>`)
		return true
	case "/static/js/chunk-56d1f948.26d18b05.js":
		switch f.fault {
		case "wrong asset":
			_, _ = io.WriteString(w, "unrelated script")
		case "asset unavailable":
			http.Error(w, "asset unavailable", http.StatusInternalServerError)
		default:
			_, _ = io.WriteString(w, `{f3bf:function(){this.RpcGet("multiIfIpEntry");this.RpcGet("multiIfMainEntry");this.RpcFunc("CheckIPv4",o);this.RpcFunc("IpAddrModify",i,2e3);e["multiIfIpIndex"];e["multiIfIpAddrAllocMethod"];e["multiIfIpAddr"];e["multiIfIpSubnetMask"];}}`)
		}
		return true
	case rpcPath:
		body, _ := io.ReadAll(req.Body)
		req.Body = io.NopCloser(strings.NewReader(string(body)))
		form, _ := url.ParseQuery(string(body))
		var rpc struct {
			Method string
			Params json.RawMessage
		}
		if form.Get("Gambit") != "fixture-token" || json.Unmarshal([]byte(form.Get("RPC")), &rpc) != nil {
			return false
		}
		if rpc.Method == "BatchPost" {
			f.edit(w, rpc.Params, reply)
			return true
		}
		var get struct{ Template string }
		if rpc.Method == "CommonGet" && json.Unmarshal(rpc.Params, &get) == nil {
			if f.moveSent && get.Template == "multiIfIpEntry" &&
				(f.fault == "readback unavailable" || f.fault == "wrong VLAN and addresses unavailable") {
				http.Error(w, "readback unavailable", http.StatusInternalServerError)
				return true
			}
			if data := f.read(get.Template); data != nil {
				reply(data)
				return true
			}
		}
	}
	return false
}

func (f *managementIPv4RPCFixture) read(template string) any {
	switch template {
	case "sysSystemInfo":
		if f.moveSent && f.fault == "wrong profile" {
			return json.RawMessage(`{"sysInfoDescr":"TEG-3284WS","sysInfoFirmwareVersion":"1.00.003","sysInfoBootloaderVersion":"2.00.002","sysInfoObjectID":"1.3.6.1.4.1.28866.3.8"}`)
		}
	case "sysSystemCtrl":
		if f.moveSent && f.fault == "wrong device" {
			return json.RawMessage(`{"systemSwitchBaseMacAddress":"02-00-00-00-00-02"}`)
		}
	case "sysCloudCtrl":
		if f.fault == "cloud managed" {
			return json.RawMessage(`{"systemCloudMode":"1"}`)
		}
		return json.RawMessage(`{"systemCloudMode":"2"}`)
	case "multiIfMainEntry":
		vlan := "42"
		if f.fault == "unknown VLAN" {
			vlan = "0"
		}
		if f.fault == "unreported VLAN" {
			vlan = ""
		}
		if f.moveSent && (f.fault == "wrong VLAN" || f.fault == "wrong VLAN and addresses unavailable") {
			vlan = "43"
		}
		row := map[string]string{"multiIfMainIndex": "7", "multiIfIpBindVlanId": vlan, "multiL3VlanIfName": "System",
			"multiIfMainRowStatus": "1", "multiIfMainAdminStatus": "1", "multiIfMainOperStatus": "1"}
		if f.moveSent && f.fault == "management link down" {
			row["multiIfMainOperStatus"] = "2"
		}
		rows := []map[string]string{row}
		if f.fault == "duplicate link index" {
			other := maps.Clone(row)
			other["multiIfMainAdminStatus"], other["multiIfMainOperStatus"] = "2", "2"
			rows = append(rows, other)
		}
		if f.fault == "ambiguous address" || f.fault == "duplicate destination" || f.fault == "unrelated link down" {
			other := maps.Clone(row)
			other["multiIfMainIndex"], other["multiIfIpBindVlanId"], other["multiL3VlanIfName"] = "8", "43", "Other"
			if f.moveSent && f.fault == "unrelated link down" {
				other["multiIfMainOperStatus"] = "2"
			}
			rows = append(rows, other)
		}
		return rows
	case "multiIfIpEntry":
		address, mode := f.address, "1"
		if f.fault == "wrong source" || f.moveSent && f.fault == "unchanged address" {
			address = "192.0.2.99"
		}
		if f.fault == "DHCP baseline" {
			mode = "2"
		}
		row := map[string]string{"multiIfIpIndex": "7", "multiIfIpAddr": address,
			"multiIfIpAddrAllocMethod": mode, "multiIfIpSubnetMask": "255.255.255.0"}
		rows := []map[string]string{row}
		if f.fault == "ambiguous address" || f.fault == "duplicate destination" || f.fault == "unrelated link down" {
			other := maps.Clone(row)
			other["multiIfIpIndex"] = "8"
			if f.fault == "duplicate destination" {
				other["multiIfIpAddr"] = "192.0.2.20"
			}
			if f.fault == "unrelated link down" {
				other["multiIfIpAddr"] = "192.0.3.10"
			}
			rows = append(rows, other)
		}
		return rows
	case "multiRouteConfigEntry":
		nextHop := "192.0.2.1"
		if f.moveSent && f.fault == "wrong route" {
			nextHop = "192.0.2.2"
		}
		routes := []map[string]string{{"multiRouteConfigDest": "0.0.0.0", "multiRouteConfigMask": "0.0.0.0", "multiRouteConfigNextHop": nextHop,
			"multiRouteConfigIfIndex": "7", "multiRouteConfigStatus": "1", "multiRouteConfigBackupState": "1"}}
		if f.fault == "destination is route next hop" {
			routes = append(routes, map[string]string{"multiRouteConfigDest": "198.51.100.0", "multiRouteConfigMask": "255.255.255.0",
				"multiRouteConfigNextHop": "192.0.2.20", "multiRouteConfigIfIndex": "7", "multiRouteConfigStatus": "1",
				"multiRouteConfigBackupState": "1"})
		}
		return routes
	case "dnsGlobal":
		server := "c0:00:02:35"
		if f.moveSent && f.fault == "wrong DNS" {
			server = "c0:00:02:36"
		}
		if f.fault == "destination is DNS" {
			server = "c0:00:02:14"
		}
		return map[string]string{"dnsNameServerIPv4Addr": server}
	}
	return nil
}

func (f *managementIPv4RPCFixture) edit(w http.ResponseWriter, raw json.RawMessage, reply func(any)) {
	var params []map[string]string
	if err := json.Unmarshal(raw, &params); err != nil || len(params) != 1 {
		f.t.Errorf("bad action parameters: %s", raw)
		http.Error(w, "bad action", http.StatusBadRequest)
		return
	}
	destination := "192.0.2.20"
	if f.address == destination {
		destination = "192.0.2.10"
	}
	action := params[0]["FuncName"]
	f.calls = append(f.calls, action)
	want := map[string]string{"FuncName": "CheckIPv4", "Index": "7", "IPv4": destination, "Mask": "255.255.255.0"}
	if action == "IpAddrModify" {
		want = map[string]string{"FuncName": "IpAddrModify", "multiIfIpIndex": "7", "multiIfIpAddr": destination,
			"multiIfIpAddrAllocMethod": "1", "multiIfIpSubnetMask": "255.255.255.0"}
	}
	if !maps.Equal(params[0], want) {
		f.t.Errorf("native request: %v, want %v", params[0], want)
		http.Error(w, "unexpected parameters", http.StatusBadRequest)
		return
	}
	if action == "CheckIPv4" && f.fault == "reject CheckIPv4" {
		_, _ = io.WriteString(w, `{"error":{"code":1}}`)
		return
	}
	if action == "IpAddrModify" {
		f.moveSent = true
		if f.fault != "no acknowledgement or readback" {
			f.address = destination
		}
		switch f.fault {
		case "missing acknowledgement", "no acknowledgement or readback":
			http.Error(w, "response unavailable", http.StatusInternalServerError)
			return
		case "malformed acknowledgement":
			_, _ = io.WriteString(w, `{"result":null}`)
			return
		}
	}
	reply(nil)
}
