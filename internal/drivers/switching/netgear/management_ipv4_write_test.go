package netgear

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

func TestGS308TManagementIPv4UsesLatestFormToken(t *testing.T) {
	var mu sync.Mutex
	mode, subnet, gateway, writes := 2, "255.255.255.0", "192.0.2.1", 0
	homeReads := 0
	var latestToken string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method + " " + r.URL.Query().Get("cmd") {
		case "GET sys_info":
			fmt.Fprint(w, `{"data":{"txtVerModelName":"GS308T","txtSwVer":"1.0.5.12"}}`)
		case "GET home_home":
			homeReads++
			latestToken = fmt.Sprintf("fixture-token-%d", homeReads)
			fmt.Fprintf(w, `{"data":{"model":"GS308T","sysSN":"fixture-ipv4","xsrf":%q}}`, latestToken)
		case "GET sys_ip":
			fmt.Fprintf(w, `{"data":{"mode":%d,"ip":"192.0.2.10","subnet":%q,"gw":%q,"mgmtVid":42}}`, mode, subnet, gateway)
		case "GET sys_dnsConf":
			fmt.Fprint(w, `{"data":{"state":1,"maxLen":3,"dnss":[{"ip":"192.0.2.53"},{"ip":"2001:db8::53"}]}}`)
		case "POST sys_ip":
			var body map[string]json.RawMessage
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) != 1 {
				t.Errorf("invalid NETGEAR JSON form: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			var form url.Values
			for data := range body {
				var err error
				form, err = url.ParseQuery(data)
				if err != nil {
					t.Errorf("invalid NETGEAR form values: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
			}
			if form.Get("xsrf") != latestToken {
				t.Errorf("IPv4 form used %q; latest token is %q", form.Get("xsrf"), latestToken)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			writes++
			want := url.Values{"_ds": {"1"}, "_de": {"1"}, "xsrf": {latestToken}, "mode": {"2"}, "mgmtVid": {"42"}}
			mode, subnet, gateway = 2, "255.255.255.0", "192.0.2.1"
			if writes == 1 {
				mode, subnet, gateway = 0, "255.255.255.128", "192.0.2.2"
				want.Set("mode", "0")
				want.Set("ip", "192.0.2.10")
				want.Set("subnet", subnet)
				want.Set("gw", gateway)
			}
			if !reflect.DeepEqual(form, want) {
				t.Errorf("IPv4 form = %v; want %v", form, want)
			}
			fmt.Fprint(w, `{"status":"ok"}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	origin, client := managementIPv4FixtureOrigin(t, server, "192.0.2.10")
	d := &device{origin: origin, client: client, profile: profiles[0], serial: "fixture-ipv4"}
	connection := switches.Connection{Services: switches.Services{ManagementIPv4Plan: d, ManagementIPv4Write: d}}
	for _, intent := range []*switches.ManagementIPv4Intent{
		{Mode: new(switches.IPv4Static), Address: new("192.0.2.10/25"), Gateway: new("192.0.2.2")},
		{Mode: new(switches.IPv4DHCP)},
	} {
		result, err := connection.Mutate(t.Context(), switches.Mutation{
			Resource: "management_ipv4", Action: "update", ManagementIPv4: intent,
		}, true)
		if err != nil || result.Verification != "verified" || !result.Changed {
			t.Fatalf("apply %v: %+v, %v", *intent.Mode, result, err)
		}
		actual := result.After.(switches.ManagementIPv4)
		if actual.Interface != "Vlan42" || !reflect.DeepEqual(actual.NameServers, []string{"192.0.2.53"}) {
			t.Fatalf("management VLAN or DNS changed: %+v", actual)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if writes != 2 {
		t.Fatalf("writes = %d, want 2", writes)
	}
}

func TestGS308TVerifiedManagementIPv4Binding(t *testing.T) {
	conn, _ := openVLANBatchFixture(t, webmgmt.WithVerifiedOnly(t.Context()))
	if conn.ManagementIPv4Write == nil || conn.ManagementIPv4Plan == nil {
		t.Fatal("the exact GS308T should expose its qualified management IPv4 writer and planner")
	}
}

func TestGS308TVerifiedManagementIPv4Scope(t *testing.T) {
	static := func(address, gateway string) switches.ManagementIPv4Intent {
		return switches.ManagementIPv4Intent{Mode: new(switches.IPv4Static), Address: &address, Gateway: &gateway}
	}
	dhcp := func(address string) switches.ManagementIPv4Intent {
		return switches.ManagementIPv4Intent{Mode: new(switches.IPv4DHCP), VerifyAddress: address}
	}
	for _, tc := range []struct {
		name                       string
		mode                       int
		intent                     switches.ManagementIPv4Intent
		cachedFirmware, cachedBoot *string
		liveBoot                   *string
		wantPlan, wantApply        error
		wantChange, apply          bool
	}{
		{name: "DHCP to static preview", mode: 2, intent: static("192.0.2.84/24", "192.0.2.1"), wantChange: true},
		{name: "DHCP to static same address", mode: 2, intent: static("192.0.2.5/24", "192.0.2.1"), apply: true, wantPlan: switches.ErrUnsupported, wantApply: switches.ErrUnsupported},
		{name: "cross subnet", mode: 2, intent: static("198.51.100.84/24", "198.51.100.1"), apply: true, wantPlan: switches.ErrUnsupported, wantApply: switches.ErrUnsupported},
		{name: "prefix change", mode: 2, intent: static("192.0.2.84/25", "192.0.2.1"), apply: true, wantPlan: switches.ErrUnsupported, wantApply: switches.ErrUnsupported},
		{name: "gateway change", mode: 2, intent: static("192.0.2.84/24", "192.0.2.2"), apply: true, wantPlan: switches.ErrUnsupported, wantApply: switches.ErrUnsupported},
		{name: "BOOTP source", mode: 1, intent: static("192.0.2.84/24", "192.0.2.1"), apply: true, wantPlan: switches.ErrUnsupported, wantApply: switches.ErrUnsupported},
		{name: "DNS intent", mode: 2, intent: switches.ManagementIPv4Intent{NameServers: new([]string{"192.0.2.53"})}, apply: true, wantPlan: switches.ErrUnsupported, wantApply: switches.ErrUnsupported},
		{name: "static change", intent: static("192.0.2.84/24", "192.0.2.1"), apply: true, wantPlan: switches.ErrUnsupported, wantApply: switches.ErrUnsupported},
		{name: "static no-op", intent: static("192.0.2.5/24", "192.0.2.1"), apply: true},
		{name: "DHCP no-op", mode: 2, intent: dhcp(""), apply: true},
		{name: "static to DHCP preview", intent: dhcp("192.0.2.84"), wantChange: true},
		{name: "missing return address", intent: dhcp(""), wantChange: true, apply: true, wantApply: switches.ErrInvalidRequest},
		{name: "return address outside subnet", intent: dhcp("198.51.100.84"), apply: true, wantPlan: switches.ErrUnsupported, wantApply: switches.ErrUnsupported},
		{name: "return address equals static address", intent: dhcp("192.0.2.5"), apply: true, wantPlan: switches.ErrUnsupported, wantApply: switches.ErrUnsupported},
		{name: "return address equals broadcast", intent: dhcp("192.0.2.255"), apply: true, wantPlan: switches.ErrUnsupported, wantApply: switches.ErrUnsupported},
		{name: "different firmware", mode: 2, intent: static("192.0.2.84/24", "192.0.2.1"), cachedFirmware: new("1.0.5.11"), apply: true, wantPlan: switches.ErrUnsupported, wantApply: switches.ErrUnsupported},
		{name: "different bootloader", mode: 2, intent: static("192.0.2.84/24", "192.0.2.1"), cachedBoot: new("1.0.0.2"), apply: true, wantPlan: switches.ErrUnsupported, wantApply: switches.ErrUnsupported},
		{name: "missing bootloader", mode: 2, intent: static("192.0.2.84/24", "192.0.2.1"), cachedBoot: new(""), apply: true, wantPlan: switches.ErrUnsupported, wantApply: switches.ErrUnsupported},
		{name: "live bootloader changed", mode: 2, intent: static("192.0.2.84/24", "192.0.2.1"), liveBoot: new("1.0.0.2"), apply: true, wantPlan: switches.ErrUnsupported, wantApply: switches.ErrUnsupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var writes atomic.Int32
			boot := "1.0.0.1"
			if tc.liveBoot != nil {
				boot = *tc.liveBoot
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Query().Get("cmd") {
				case "GET sys_info":
					fmt.Fprintf(w, `{"data":{"txtVerModelName":"GS308T","txtSwVer":"1.0.5.12","txtBootVer":%q}}`, boot)
				case "GET home_home":
					fmt.Fprint(w, `{"data":{"model":"GS308T","sysSN":"fixture-scope","xsrf":"fixture-token"}}`)
				case "GET sys_ip":
					fmt.Fprintf(w, `{"data":{"mode":%d,"ip":"192.0.2.5","subnet":"255.255.255.0","gw":"192.0.2.1","mgmtVid":42}}`, tc.mode)
				case "GET sys_dnsConf":
					fmt.Fprint(w, `{"data":{"state":1,"maxLen":3,"dnss":[{"ip":"192.0.2.53"}]}}`)
				case "POST sys_ip":
					writes.Add(1)
					w.WriteHeader(http.StatusInternalServerError)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			origin, _ := url.Parse(server.URL)
			d := &device{origin: origin, client: server.Client(), profile: profiles[0], serial: "fixture-scope", verifiedOnly: true}
			d.profile.identity.Boot = "1.0.0.1"
			if tc.cachedBoot != nil {
				d.profile.identity.Boot = *tc.cachedBoot
			}
			if tc.cachedFirmware != nil {
				d.profile.identity.Firmware = *tc.cachedFirmware
			}
			plan, err := d.PlanManagementIPv4(t.Context(), tc.intent)
			if !errors.Is(err, tc.wantPlan) || plan.Changed != tc.wantChange {
				t.Errorf("plan = %+v, %v; want changed=%t, error=%v", plan, err, tc.wantChange, tc.wantPlan)
			}
			if tc.apply {
				result, err := d.ApplyManagementIPv4(t.Context(), tc.intent)
				if !errors.Is(err, tc.wantApply) || result.Changed {
					t.Errorf("apply = %+v, %v; want no change and error=%v", result, err, tc.wantApply)
				}
			}
			if got := writes.Load(); got != 0 {
				t.Errorf("out-of-scope, dry-run, or no-op request sent %d native writes", got)
			}
		})
	}
}

func TestGS308TVerifiedManagementIPv4DHCPReadback(t *testing.T) {
	for _, tc := range []struct {
		name, address, mask, gateway string
		wantErr                      error
	}{
		{name: "original subnet", address: "192.0.2.5", mask: "255.255.255.0", gateway: "192.0.2.1"},
		{name: "different address", address: "192.0.2.6", mask: "255.255.255.0", gateway: "192.0.2.1", wantErr: switches.ErrApplyUncertain},
		{name: "different prefix", address: "192.0.2.5", mask: "255.255.255.128", gateway: "192.0.2.1", wantErr: switches.ErrApplyUncertain},
		{name: "different gateway", address: "192.0.2.5", mask: "255.255.255.0", gateway: "192.0.2.2", wantErr: switches.ErrApplyUncertain},
		{name: "acknowledged without readback", wantErr: switches.ErrApplyUncertain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var writes, homeReads atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Query().Get("cmd") {
				case "GET sys_info":
					fmt.Fprint(w, `{"data":{"txtVerModelName":"GS308T","txtSwVer":"1.0.5.12","txtBootVer":"1.0.0.1"}}`)
				case "GET home_home":
					fmt.Fprintf(w, `{"data":{"model":"GS308T","sysSN":"fixture-return","xsrf":"fixture-token-%d"}}`, homeReads.Add(1))
				case "GET sys_ip":
					if writes.Load() == 0 {
						fmt.Fprint(w, `{"data":{"mode":0,"ip":"192.0.2.84","subnet":"255.255.255.0","gw":"192.0.2.1","mgmtVid":42}}`)
					} else if tc.address == "" {
						w.WriteHeader(http.StatusServiceUnavailable)
					} else {
						fmt.Fprintf(w, `{"data":{"mode":2,"ip":%q,"subnet":%q,"gw":%q,"mgmtVid":42}}`, tc.address, tc.mask, tc.gateway)
					}
				case "GET sys_dnsConf":
					fmt.Fprint(w, `{"data":{"state":1,"maxLen":3,"dnss":[{"ip":"192.0.2.53"}]}}`)
				case "POST sys_ip":
					writes.Add(1)
					var form map[string]json.RawMessage
					want := fmt.Sprintf("_ds=1&mgmtVid=42&mode=2&xsrf=fixture-token-%d&_de=1", homeReads.Load())
					if err := json.NewDecoder(r.Body).Decode(&form); err != nil || len(form) != 1 || string(form[want]) != "{}" {
						t.Errorf("write did not preserve management VLAN or use the latest token: %v, %v", form, err)
						w.WriteHeader(http.StatusInternalServerError)
						return
					}
					fmt.Fprint(w, `{"status":"ok"}`)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			origin, client := managementIPv4FixtureOrigin(t, server, "192.0.2.5")
			d := &device{origin: origin, client: client, profile: profiles[0], serial: "fixture-return"}
			d.profile.identity.Boot = "1.0.0.1"
			ctx := webmgmt.WithVerifiedOnly(t.Context())
			result, err := d.ApplyManagementIPv4(ctx, switches.ManagementIPv4Intent{
				Mode: new(switches.IPv4DHCP), VerifyAddress: "192.0.2.5",
			})
			if !errors.Is(err, tc.wantErr) || tc.wantErr == nil && (!result.Changed || result.Verification != switches.IPv4Verified) {
				t.Errorf("DHCP apply = %+v, %v; want verified success or error=%v", result, err, tc.wantErr)
			}
			if got := writes.Load(); got != 1 {
				t.Errorf("sent %d native writes; want 1", got)
			}
		})
	}
}

func managementIPv4FixtureOrigin(t *testing.T, server *httptest.Server, address string) (*url.URL, *http.Client) {
	t.Helper()
	origin, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	// Present a documentation address for readback checks while keeping all
	// fixture traffic on loopback.
	origin.Host = net.JoinHostPort(address, origin.Port())
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
		},
	}}
	t.Cleanup(client.CloseIdleConnections)
	return origin, client
}
