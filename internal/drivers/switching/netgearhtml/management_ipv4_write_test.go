package netgearhtml

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const (
	ipv4Original = "192.0.2.24"
	ipv4Proposed = "192.0.2.25"
	ipv4Serial   = "FixtureIPv4Serial"
)

func TestGS324TStaticIPv4NativeApply(t *testing.T) {
	for _, tc := range []struct {
		name           string
		movedSerial    string
		movedBoot      string
		leaveUnchanged bool
		dropResponse   bool
		changeDNS      bool
		loseReadback   bool
		wantErr        error
	}{
		{name: "verified reconnect"},
		{name: "verified without original response", dropResponse: true},
		{name: "wrong serial", movedSerial: "OtherSerial", wantErr: switches.ErrApplyUncertain},
		{name: "different bootloader", movedBoot: "B1.0.0.6", wantErr: switches.ErrApplyUncertain},
		{name: "address unchanged", leaveUnchanged: true, wantErr: switches.ErrApplyUncertain},
		{name: "DNS changed", changeDNS: true, wantErr: switches.ErrApplyUncertain},
		{name: "acknowledged without readback", loseReadback: true, wantErr: switches.ErrApplyUncertain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := &ipv4WriteFixture{
				movedSerial: tc.movedSerial, movedBoot: tc.movedBoot, leaveUnchanged: tc.leaveUnchanged, changeDNS: tc.changeDNS,
				dropResponse: tc.dropResponse, loseReadback: tc.loseReadback,
			}
			conn := fixture.connect(t, t.Context())
			if conn.ManagementIPv4Plan == nil || conn.ManagementIPv4Write == nil {
				t.Fatal("the exact GS324T profile did not expose typed management IPv4 plan and apply")
			}
			cidr := ipv4Proposed + "/24"
			intent := switches.ManagementIPv4Intent{Address: &cidr}
			plan, err := conn.ManagementIPv4Plan.PlanManagementIPv4(t.Context(), intent)
			if err != nil || !plan.Changed || fixture.posts.Load() != 0 {
				t.Fatalf("plan = %+v, %v; writes = %d", plan, err, fixture.posts.Load())
			}
			before, after := plan.Before.(switches.ManagementIPv4), plan.After.(switches.ManagementIPv4)
			if before.Configured.Address != ipv4Original+"/24" || after.Configured.Address != cidr ||
				after.Effective != nil || after.Interface != "Vlan42" || after.Configured.Gateway != "192.0.2.1" {
				t.Fatalf("unexpected static IPv4 preview: %+v", plan)
			}
			intent.Expected = &before
			got, err := conn.ManagementIPv4Write.ApplyManagementIPv4(t.Context(), intent)
			if !errors.Is(err, tc.wantErr) || fixture.posts.Load() != 1 || fixture.movedLogins.Load() != 1 {
				t.Fatalf("apply = %+v, %v; writes = %d; fresh logins = %d", got, err, fixture.posts.Load(), fixture.movedLogins.Load())
			}
			if tc.wantErr == nil {
				state := got.After.(switches.ManagementIPv4)
				if !got.Changed || got.Verification != switches.IPv4Verified || !state.SameConfiguration(after) ||
					state.Effective.Address != cidr || !state.DNSEnabled || !reflect.DeepEqual(state.NameServers, []string{"192.0.2.53"}) {
					t.Fatalf("incorrect verified result: %+v", got)
				}
			}
		})
	}
}

func TestGS324TStaticIPv4RefusesUnqualifiedChanges(t *testing.T) {
	for _, tc := range []struct {
		name         string
		mode         string
		address      string
		gateway      string
		liveProtocol string
		formVLAN     string
		wantErr      error
	}{
		{name: "no-op", address: ipv4Original + "/24"},
		{name: "DHCP request", mode: switches.IPv4DHCP, wantErr: switches.ErrUnsupported},
		{name: "switch currently on DHCP", address: ipv4Proposed + "/24", liveProtocol: "DHCP", wantErr: switches.ErrUnsupported},
		{name: "switch currently on BOOTP", address: ipv4Proposed + "/24", liveProtocol: "Bootp", wantErr: switches.ErrUnsupported},
		{name: "different subnet", address: "192.0.3.2/24", wantErr: switches.ErrUnsupported},
		{name: "different prefix", address: ipv4Proposed + "/25", wantErr: switches.ErrUnsupported},
		{name: "different gateway", address: ipv4Proposed + "/24", gateway: "192.0.2.2", wantErr: switches.ErrUnsupported},
		{name: "destination configured as DNS", address: "192.0.2.53/24", wantErr: switches.ErrConflict},
		{name: "mismatched VLAN controls", address: ipv4Proposed + "/24", formVLAN: "43", wantErr: switches.ErrConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := &ipv4WriteFixture{liveProtocol: tc.liveProtocol, formVLAN: tc.formVLAN}
			conn := fixture.connect(t, t.Context())
			if conn.ManagementIPv4Plan == nil || conn.ManagementIPv4Write == nil {
				t.Fatal("missing management IPv4 plan or apply")
			}
			var intent switches.ManagementIPv4Intent
			if tc.mode != "" {
				intent.Mode = &tc.mode
			}
			if tc.address != "" {
				intent.Address = &tc.address
			}
			if tc.gateway != "" {
				intent.Gateway = &tc.gateway
			}
			for _, operation := range []func(context.Context, switches.ManagementIPv4Intent) (switches.Result, error){
				conn.ManagementIPv4Plan.PlanManagementIPv4, conn.ManagementIPv4Write.ApplyManagementIPv4,
			} {
				result, err := operation(t.Context(), intent)
				if !errors.Is(err, tc.wantErr) || result.Changed || fixture.posts.Load() != 0 {
					t.Fatalf("result = %+v, %v; want %v and no write", result, err, tc.wantErr)
				}
			}
		})
	}
}

func TestGS324TStaticIPv4ApplyRejectsStaleAndLockedState(t *testing.T) {
	fixture := &ipv4WriteFixture{}
	conn := fixture.connect(t, t.Context())
	if conn.ManagementIPv4Write == nil {
		t.Fatal("missing management IPv4 apply")
	}
	baseline, err := conn.ManagementIPv4Read.ManagementIPv4(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	stale := baseline
	stale.NameServers = []string{"192.0.2.99"}
	cidr := ipv4Proposed + "/24"
	intent := switches.ManagementIPv4Intent{Address: &cidr, Expected: &stale}
	if _, err := conn.ManagementIPv4Write.ApplyManagementIPv4(t.Context(), intent); !errors.Is(err, switches.ErrConflict) ||
		fixture.posts.Load() != 0 {
		t.Fatalf("stale apply returned %v; writes = %d", err, fixture.posts.Load())
	}
	lock, err := lockWrite(ipv4Serial)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	intent.Expected = &baseline
	if _, err := conn.ManagementIPv4Write.ApplyManagementIPv4(t.Context(), intent); !errors.Is(err, switches.ErrConflict) ||
		fixture.posts.Load() != 0 {
		t.Fatalf("blocked apply returned %v; writes = %d", err, fixture.posts.Load())
	}
}

func TestGS324TStaticIPv4WriteBinding(t *testing.T) {
	for _, tc := range []struct {
		name, boot string
		missing    bool
		verified   bool
		available  bool
	}{
		{name: "different bootloader", boot: "B1.0.0.6"},
		{name: "missing serial", missing: true},
		{name: "verified only", verified: true, available: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			if tc.verified {
				ctx = webmgmt.WithVerifiedOnly(ctx)
			}
			conn := (&ipv4WriteFixture{boot: tc.boot, missingSerial: tc.missing}).connect(t, ctx)
			if conn.ManagementIPv4Read == nil || (conn.ManagementIPv4Plan != nil) != tc.available ||
				(conn.ManagementIPv4Write != nil) != tc.available {
				t.Fatalf("management IPv4 write available = %t, want %t", conn.ManagementIPv4Write != nil, tc.available)
			}
		})
	}
}

type ipv4WriteFixture struct {
	boot, movedBoot, movedSerial, liveProtocol, formVLAN string
	missingSerial, leaveUnchanged, changeDNS             bool
	dropResponse, loseReadback                           bool
	posts, movedLogins                                   atomic.Int32
	changed                                              atomic.Bool
}

func (f *ipv4WriteFixture) connect(t *testing.T, ctx context.Context) *switches.Connection {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.serve(t, w, r)
	}))
	t.Cleanup(server.Close)
	conn, err := Connect(ctx, server.URL, true, func(bool) (string, string, error) {
		return "", "fixture-password", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	d := conn.Session.(*device)
	d.client.Transport = ipv4FixtureTransport{transport: d.client.Transport, endpoint: d.origin.Host}
	return conn
}

func (f *ipv4WriteFixture) serve(t *testing.T, w http.ResponseWriter, r *http.Request) {
	host, _, _ := net.SplitHostPort(r.Host)
	moved := host == ipv4Proposed
	switch r.Method + " " + r.URL.Path {
	case "GET /":
		io.WriteString(w, `<title>NETGEAR GS324T</title><form id="login-form" action="/base/cheetah_login.html" method="post">
<input type="password" name="pwd"><input type="hidden" name="CSRFToken" value="login-token"></form>`)
		return
	case "POST /base/cheetah_login.html":
		if r.FormValue("pwd") != "fixture-password" || r.FormValue("CSRFToken") != "login-token" {
			t.Error("invalid fixture login")
			http.Error(w, "bad login", http.StatusForbidden)
			return
		}
		if moved {
			f.movedLogins.Add(1)
		}
		http.SetCookie(w, &http.Cookie{Name: "SID", Value: "fixture-session", Path: "/"})
		io.WriteString(w, `<iframe name="maincontent"></iframe>`)
		return
	}
	if cookie, err := r.Cookie("SID"); err != nil || cookie.Value != "fixture-session" {
		http.Error(w, "fixture login required", http.StatusForbidden)
		return
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /base/system/management/sysInfo.html":
		boot, serial := f.boot, ipv4Serial
		if boot == "" {
			boot = "B1.0.0.5"
		}
		if f.missingSerial {
			serial = ""
		}
		if moved && f.movedSerial != "" {
			serial = f.movedSerial
		}
		if moved && f.movedBoot != "" {
			boot = f.movedBoot
		}
		fmt.Fprintf(w, `<table><tr><td aid="1_10_1_left">Serial Number</td><td aid="1_10_1_right">%s</td></tr>
<tr><td>Model Name</td><td>Boot Version</td><td>Software Version</td></tr>
<tr><td>GS324T</td><td>%s</td><td>1.0.0.43</td></tr></table>`, serial, boot)
	case "GET /ipConfiguration.html":
		if moved && f.loseReadback {
			http.Error(w, "readback unavailable", http.StatusServiceUnavailable)
			return
		}
		f.ipForm(w)
	case "GET /dnsConfiguration.html":
		server := "192.0.2.53"
		if moved && f.changeDNS {
			server = "192.0.2.99"
		}
		fmt.Fprintf(w, `<form method="post" action="/dnsConfiguration.html/a1">
<input type="hidden" name="err_flag" value="0"><input type="hidden" name="err_msg" value="">
<input type="hidden" name="v_1_1_1" value="Enable">
<table><tr><td id="3_3_2">DNS Server</td></tr><tr><td id="3_3_2">
<input type="hidden" name="1.0.1.v_3_3_2" value="%s"></td></tr></table></form>`, server)
	case "POST /ipConfiguration.html/a1":
		f.posts.Add(1)
		want := url.Values{
			"CSRFToken": {"fixture-form-token"}, "submit_flag": {"8"}, "submit_target": {"ipConfiguration.html"},
			"err_flag": {"0"}, "err_msg": {""}, "clazz_information": {"ipConfiguration.html"},
			"v_1_18_1": {"None"}, "v_1_4_1": {"None", "None"}, "v_1_34_2": {""},
			"v_1_1_1": {ipv4Proposed, ipv4Proposed}, "v_1_2_1": {"255.255.255.0", "255.255.255.0"},
			"v_1_3_1": {"192.0.2.1", "192.0.2.1"}, "v_2_1_1": {"42", "42"}, "v_2_1_2": {"42"}, "v_3_1_1": {"Apply"},
		}
		if err := r.ParseForm(); err != nil || !reflect.DeepEqual(r.PostForm, want) || moved ||
			r.Referer() != "http://"+r.Host+"/ipConfiguration.html" {
			t.Errorf("unexpected stock IPv4 Apply form: %v, %v", r.PostForm, err)
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		if !f.leaveUnchanged {
			f.changed.Store(true)
		}
		if f.dropResponse {
			http.Error(w, "write reply unavailable", http.StatusServiceUnavailable)
			return
		}
		f.ipForm(w)
	case "GET /base/status.html":
		io.WriteString(w, `<form method="post" action="/base/status.html"><input type="hidden" name="CSRFToken" value="logout-token"></form>`)
	case "POST /base/status.html":
		w.WriteHeader(http.StatusNoContent)
	default:
		t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		http.NotFound(w, r)
	}
}

func (f *ipv4WriteFixture) ipForm(w io.Writer) {
	address, mode, formVLAN := ipv4Original, f.liveProtocol, f.formVLAN
	if mode == "" {
		mode = "None"
	}
	if formVLAN == "" {
		formVLAN = "42"
	}
	if f.changed.Load() {
		address = ipv4Proposed
	}
	fmt.Fprintf(w, `<form method="post" action="/ipConfiguration.html/a1">
<input type="hidden" name="CSRFToken" value="fixture-form-token">
<input type="hidden" name="v_1_18_1" value="%s"><input type="hidden" name="v_1_4_1" value="%s">
<input type="hidden" name="v_1_34_2" value="">
<input type="hidden" name="v_1_1_1" value="%s"><input type="hidden" name="v_1_2_1" value="255.255.255.0">
<input type="hidden" name="v_1_3_1" value="192.0.2.1">
<input type="hidden" name="v_2_1_1" value="42"><input type="hidden" name="v_2_1_2" value="%s">
<input type="hidden" name="submit_flag" value="0"><input type="hidden" name="submit_target" value="ipConfiguration.html">
<input type="hidden" name="err_flag" value="0"><input type="hidden" name="err_msg" value="">
<input type="hidden" name="clazz_information" value="ipConfiguration.html">
<input type="hidden" name="v_3_1_2" value="Cancel" disabled>
<input type="hidden" name="v_3_1_1" value="Apply" disabled></form>`, mode, mode, address, formVLAN)
}

type ipv4FixtureTransport struct {
	transport http.RoundTripper
	endpoint  string
}

func (f ipv4FixtureTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	_, port, err := net.SplitHostPort(f.endpoint)
	if err != nil || r.URL.Host != f.endpoint && r.URL.Host != net.JoinHostPort(ipv4Proposed, port) {
		return nil, errors.New("readback did not use the new address or preserve the port")
	}
	r = r.Clone(r.Context())
	r.URL.Host = f.endpoint
	return f.transport.RoundTrip(r)
}
