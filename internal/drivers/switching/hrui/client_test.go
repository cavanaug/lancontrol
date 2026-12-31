package hrui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const loginForm = `<title>SL-SWTGW218AS</title>
<form method="post" name="login" action="login.cgi">
  <input name="username"><input type="password" name="password">
  <input type="hidden" name="language" value="EN"><input type="hidden" name="Response">
</form>`

const systemPage = `<table>
<tr><th>Device Model:</th><td>SL-SWTGW218AS</td></tr>
<tr><th>Hardware Version:</th><td><input value="V1.1"></td></tr>
<tr><th>Firmware Version:</th><td>V1.9</td></tr>
<tr><th>MAC Address:</th><td>00:11:22:33:44:55</td></tr>
</table>`

const vlanPage = `<form name="formVlanStatus"><table>
<tr><th>VLAN</th><th>VLAN Name</th><th>Member Ports</th><th>Tagged Ports</th><th>Untagged Ports</th><th>Delete</th></tr>
<tr><td><a href="/vlan.cgi?page=getVlanEntry&amp;pickVlanId=120">120</a></td>
<td>Lab &amp; Test</td><td>1-2,9,Trunk2</td><td>9,Trunk2</td><td>1-2</td><td></td></tr>
</table></form>`

func portPage(omitLast bool) string {
	var page strings.Builder
	page.WriteString(`<table><tr><th>Port</th><th>PVID</th><th>Accepted Frame Type</th></tr>
<tr><td><select><option>Port 1</option></select></td><td><input name="pvid"></td><td>All</td></tr></table>
<table><tr><th>Port</th><th>PVID</th><th>Accepted Frame Type</th></tr>`)
	for port := 1; port <= 9; port++ {
		if port == 9 && omitLast {
			continue
		}
		fmt.Fprintf(&page, "<tr><td>Port %d</td><td>120</td><td>All</td></tr>", port)
	}
	page.WriteString("<tr><td>Trunk2</td><td>120</td><td>Tag-only</td></tr></table>")
	return page.String()
}

func switchFixture(t *testing.T, system, vlans, ports string, managementPage ...string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/login.cgi" && r.Method == http.MethodGet:
			io.WriteString(w, loginForm)
			return
		case r.URL.Path == "/login.cgi" && r.Method == http.MethodPost:
			form, err := io.ReadAll(r.Body)
			const digest = "40375c87d3635d22b0fbae6c057f7394"
			const expected = "username=lab-admin&password=demo%26%3D%2B%23&language=EN&Response=" + digest
			cookie, cookieErr := r.Cookie("admin")
			if err != nil || string(form) != expected || cookieErr != nil || cookie.Value != digest ||
				r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
				http.Error(w, "login rejected by fixture", http.StatusUnauthorized)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "session", Value: "signed-in", Path: "/"})
			io.WriteString(w, "<html>Signed in</html>")
			return
		}
		session, err := r.Cookie("session")
		admin, adminErr := r.Cookie("admin")
		if err != nil || session.Value != "signed-in" || adminErr != nil ||
			admin.Value != "40375c87d3635d22b0fbae6c057f7394" || r.Referer() != "http://"+r.Host+"/" {
			http.Error(w, "session or referer missing", http.StatusUnauthorized)
			return
		}
		if r.Method != http.MethodGet {
			t.Errorf("unexpected method %s after login", r.Method)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		switch r.URL.RequestURI() {
		case "/info.cgi":
			io.WriteString(w, system)
		case "/vlan.cgi?page=static":
			io.WriteString(w, vlans)
		case "/vlan.cgi?page=port_based":
			io.WriteString(w, ports)
		case "/ip.cgi":
			if len(managementPage) == 1 {
				io.WriteString(w, managementPage[0])
			} else {
				t.Error("unexpected management IPv4 read")
				http.NotFound(w, r)
			}
		default:
			t.Errorf("unexpected path %s", r.URL.RequestURI())
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func TestSODOLAManagementIPv4Read(t *testing.T) {
	const staticForm = `<form method="post" action="ip.cgi">
<select id="dhcp_state" name="dhcp_state">
  <option value="0" selected>Disable</option><option value="1">Enable</option>
</select>
<input type="text" name="ip" id="ip" value="192.0.2.21">
<input type="text" name="netmask" id="netmask" value="255.255.255.0">
<input type="text" name="gateway" id="gateway" value="192.0.2.1">
<input type="hidden" name="cmd" value="ip">
</form>`
	const dhcpForm = `<form method="post" action="ip.cgi">
<select id="dhcp_state" name="dhcp_state">
  <option value="0">Disable</option><option value="1" selected>Enable</option>
</select>
<input type="text" name="ip" id="ip" value="192.0.2.21" disabled>
<input type="text" name="netmask" id="netmask" value="255.255.255.0" disabled>
<input type="text" name="gateway" id="gateway" value="192.0.2.1" disabled>
<input type="hidden" name="cmd" value="ip">
</form>`
	for _, tc := range []struct {
		name, page, mode string
		want             *switches.IPv4Network
	}{
		{"static address", staticForm, switches.IPv4Static, &switches.IPv4Network{Address: "192.0.2.21/24", Gateway: "192.0.2.1"}},
		{"DHCP without proven lease fields", dhcpForm, switches.IPv4DHCP, nil},
		{"non-contiguous netmask", strings.Replace(staticForm, "255.255.255.0", "255.0.255.0", 1), "", nil},
		{"ambiguous mode", strings.Replace(staticForm, `value="1"`, `value="1" selected`, 1), "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := switchFixture(t, systemPage, vlanPage, portPage(false), tc.page)
			conn, err := Connect(t.Context(), server.URL, true, func(bool) (string, string, error) {
				return "lab-admin", "demo&=+#", nil
			})
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Session.Close()
			if conn.Services.ManagementIPv4Read == nil {
				t.Fatal("expected qualified management IPv4 read")
			}
			got, err := conn.Services.ManagementIPv4Read.ManagementIPv4(t.Context())
			if tc.mode == "" {
				if err == nil {
					t.Errorf("invalid management page was accepted: %+v", got)
				}
				return
			}
			if err != nil || got.Mode != tc.mode || !reflect.DeepEqual(got.Configured, tc.want) ||
				got.Effective != nil || got.DNSEnabled || !reflect.DeepEqual(got.NameServers, []string{}) {
				t.Fatalf("management IPv4 = %+v, %v; want %s and configured %+v", got, err, tc.mode, tc.want)
			}
		})
	}
}

func TestConnectAndReadSwitch(t *testing.T) {
	server := switchFixture(t, systemPage, vlanPage, portPage(false))
	ctx := context.Background()
	device, err := Open(ctx, server.URL, "lab-admin", "demo&=+#", true)
	if err != nil {
		t.Fatal(err)
	}
	defer device.Close()
	if got := device.Identity(); got.Model != "SL-SWTGW218AS" || got.Hardware != "V1.1" || got.Firmware != "V1.9" {
		t.Errorf("wrong identity: %+v", got)
	}

	vlans, err := device.VLANs(ctx)
	want := []VLAN{{ID: 120, Name: "Lab & Test", Tagged: []string{"9", "Trunk2"}, Untagged: []string{"1", "2"}}}
	if err != nil || !reflect.DeepEqual(vlans, want) {
		t.Fatalf("VLANs = %+v, %v; want %+v", vlans, err, want)
	}

	ports, err := device.PortVLANs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(ports) != 10 || ports[8].Port != "9" || ports[8].PVID != 120 ||
		ports[9].Port != "Trunk2" || ports[9].Admission != "Tag-only" {
		t.Errorf("unexpected port VLANs: %+v", ports)
	}
}

func TestHostnameResolvesOncePerQualifiedSession(t *testing.T) {
	for _, profile := range append([]writeFixtureProfile{sodolaWriteFixture}, draftWriteFixtures...) {
		t.Run(profile.model, func(t *testing.T) {
			state := &writeSwitch{profile: profile, pvid: 1, admission: "All"}
			var requests []string
			var requestsMu sync.Mutex
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requestsMu.Lock()
				requests = append(requests, r.Method+" "+r.URL.RequestURI())
				requestsMu.Unlock()
				state.serve(w, r)
			}))
			t.Cleanup(server.Close)

			var lookups atomic.Int32
			ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{
				DNSStart: func(httptrace.DNSStartInfo) { lookups.Add(1) },
			})
			credentials := func(bool) (string, string, error) { return "lab-admin", "demo", nil }
			target := strings.Replace(server.URL, "127.0.0.1", "localhost", 1)
			conn, err := Connect(ctx, target, true, credentials)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(conn.Close)
			device := conn.Session.(*Device)
			if device.mac == "" || device.Identity().Hardware != profile.hardware || device.Identity().Firmware != profile.firmware {
				t.Fatalf("session did not qualify the expected identity: %+v", device.Identity())
			}

			ports, err := conn.Status.PortStatus(ctx)
			if err != nil || len(ports) != profile.ports || ports[profile.ports-1].Negotiated != "10GFull" {
				t.Fatalf("status did not report the qualified port layout: %+v, %v", ports, err)
			}
			want := []string{"GET /login.cgi", "POST /login.cgi", "GET /info.cgi"}
			if conn.Draft {
				want = append(want, "GET /vlan.cgi?page=port_based")
			}
			want = append(want, "GET /port.cgi")
			requestsMu.Lock()
			got := append([]string(nil), requests...)
			requestsMu.Unlock()
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("startup and status requests = %v; want %v", got, want)
			}
			if got := lookups.Load(); got != 1 {
				t.Errorf("hostname lookups = %d; want one for the public probe", got)
			}

			state.mu.Lock()
			state.replacedMAC = true
			state.mu.Unlock()
			if err := device.RenewSession(ctx, credentials); !errors.Is(err, switches.ErrConflict) {
				t.Fatalf("renewal must reject a different chassis, got %v", err)
			}
			if got := lookups.Load(); got != 2 {
				t.Errorf("hostname lookups after renewal = %d; want one more for the new public probe", got)
			}
		})
	}
}

func TestRejectUnrecognizedLoginBeforePostingCredentials(t *testing.T) {
	for _, tc := range []struct{ name, title string }{{"wrong model", "Other model"}, {"plaintext opt-in missing", "SL-SWTGW218AS"}} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.name == "plaintext opt-in missing" || r.Method != http.MethodGet {
					t.Errorf("unexpected HTTP request: %s", r.Method)
				}
				io.WriteString(w, strings.Replace(loginForm, "SL-SWTGW218AS", tc.title, 1))
			}))
			defer server.Close()
			_, err := Open(context.Background(), server.URL, "lab-admin", "demo&=+#", tc.name == "wrong model")
			if err == nil {
				t.Fatal("unexpected connection")
			}
		})
	}
}

func TestLoginNeverFollowsRedirectOrLogsResponse(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("redirect was followed: %s", r.Method)
	}))
	defer other.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			io.WriteString(w, loginForm)
			return
		}
		w.Header().Set("Location", other.URL)
		w.WriteHeader(http.StatusTemporaryRedirect)
		io.WriteString(w, "private-response")
	}))
	defer server.Close()
	_, err := Open(context.Background(), server.URL, "lab-admin", "demo&=+#", true)
	if err == nil || strings.Contains(err.Error(), "private-response") {
		t.Fatalf("expected sanitized redirect error, got %v", err)
	}
}

func TestMalformedLoginRedirectErrorDoesNotIncludeHeaderContents(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			io.WriteString(w, loginForm)
			return
		}
		w.Header().Set("Location", "/invalid%zz-private-header-value")
		w.WriteHeader(http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	_, err := Open(context.Background(), server.URL, "lab-admin", "demo&=+#", true)
	if err == nil || strings.Contains(err.Error(), "private-header-value") {
		t.Fatalf("expected a sanitized request error, got %v", err)
	}
}

func TestLoginPostRejectionStopsBeforeReadingSystemInfo(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost:
			io.WriteString(w, `<script>window.top.location.replace("/login.cgi");</script>`)
		case r.URL.Path == "/login.cgi":
			io.WriteString(w, loginForm)
		default:
			t.Error("connection continued after login was rejected")
			io.WriteString(w, systemPage)
		}
	}))
	defer server.Close()
	_, err := Open(context.Background(), server.URL, "lab-admin", "demo&=+#", true)
	if err == nil || !strings.Contains(err.Error(), "rejected") {
		t.Fatalf("expected login rejection, got %v", err)
	}
}

func TestRejectUnqualifiedFirmware(t *testing.T) {
	server := switchFixture(t, strings.Replace(systemPage, "V1.9", "V2.1", 1), vlanPage, portPage(false))
	_, err := Open(context.Background(), server.URL, "lab-admin", "demo&=+#", true)
	if err == nil || errors.Is(err, switches.ErrNoMatch) || !strings.Contains(err.Error(), "firmware") {
		t.Fatalf("expected firmware error, got %v", err)
	}
}

func TestMissingLoginPageIsAnUnauthenticatedFamilyMiss(t *testing.T) {
	for _, code := range []int{http.StatusNotFound, http.StatusBadRequest} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.Header.Get("Cookie") != "" {
					t.Error("family probe sent credentials")
				}
				w.WriteHeader(code)
			}))
			defer server.Close()
			_, err := Connect(context.Background(), server.URL, true, func(bool) (string, string, error) {
				t.Error("unrecognized family requested credentials")
				return "", "", nil
			})
			if !errors.Is(err, switches.ErrNoMatch) {
				t.Fatalf("expected a family miss before authentication, got %v", err)
			}
		})
	}
}

func TestDuplicateProfileCannotSilentlySelectServices(t *testing.T) {
	profile := profiles[0]
	duplicate := profile
	duplicate.title = strings.ToLower(duplicate.title)
	duplicate.services = func(*Device) switches.Services { return switches.Services{} }
	match, err := matchProfile([]modelProfile{profile, duplicate}, profile.title, profile.identity)
	if match != nil || err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("ambiguous profile resolved: %v", err)
	}
}

func TestReadRejectsInconsistentVLANAndIncompletePortTable(t *testing.T) {
	vlanWithMissingMember := strings.Replace(vlanPage, "1-2,9,Trunk2", "1-2,Trunk2", 1)
	server := switchFixture(t, systemPage, vlanWithMissingMember, portPage(true))
	ctx := context.Background()
	device, err := Open(ctx, server.URL, "lab-admin", "demo&=+#", true)
	if err != nil {
		t.Fatal(err)
	}
	defer device.Close()
	if rows, err := device.VLANs(ctx); err == nil || rows != nil {
		t.Errorf("expected invalid VLAN error without partial result, got %+v, %v", rows, err)
	}
	if rows, err := device.PortVLANs(ctx); err == nil || rows != nil {
		t.Errorf("expected incomplete PVID error without partial result, got %+v, %v", rows, err)
	}
}

func TestReadRejectsExpiredSession(t *testing.T) {
	server := switchFixture(t, systemPage, loginForm, portPage(false))
	ctx := context.Background()
	device, err := Open(ctx, server.URL, "lab-admin", "demo&=+#", true)
	if err != nil {
		t.Fatal(err)
	}
	defer device.Close()
	if rows, err := device.VLANs(ctx); err == nil || rows != nil {
		t.Errorf("expected an expired session error, got %+v, %v", rows, err)
	}
}

func TestReadRejectsReorderedVLANColumns(t *testing.T) {
	reordered := strings.Replace(vlanPage, "<th>Tagged Ports</th><th>Untagged Ports</th>",
		"<th>Untagged Ports</th><th>Tagged Ports</th>", 1)
	server := switchFixture(t, systemPage, reordered, portPage(false))
	ctx := context.Background()
	device, err := Open(ctx, server.URL, "lab-admin", "demo&=+#", true)
	if err != nil {
		t.Fatal(err)
	}
	defer device.Close()
	if rows, err := device.VLANs(ctx); err == nil || rows != nil {
		t.Errorf("expected unrecognized column order error, got %+v, %v", rows, err)
	}
}
