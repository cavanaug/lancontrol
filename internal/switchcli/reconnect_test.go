package switchcli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestUsernameEnvironmentWebLogin(t *testing.T) {
	t.Setenv("LANCONTROL_PASSWORD", "fixture-password")
	in, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login.cgi":
			if r.Method == http.MethodGet {
				io.WriteString(w, `<title>SL-SWTGW218AS</title><form method="post" name="login" action="login.cgi">
					<input name="username"><input name="password"><input name="Response"></form>`)
			} else if r.FormValue("username") != "fixture-admin" || r.FormValue("password") != "fixture-password" {
				http.Error(w, "wrong credentials", http.StatusUnauthorized)
			} else {
				http.SetCookie(w, &http.Cookie{Name: "session", Value: "fixture", Path: "/"})
				io.WriteString(w, "<html>Signed in</html>")
			}
		case "/info.cgi":
			io.WriteString(w, `<table>
				<tr><th>Device Model:</th><td>SL-SWTGW218AS</td></tr>
				<tr><th>Hardware Version:</th><td>V1.1</td></tr>
				<tr><th>Firmware Version:</th><td>V1.9</td></tr>
				<tr><th>MAC Address:</th><td>02:00:00:00:00:01</td></tr></table>`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	config := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", config)
	if err := os.Mkdir(filepath.Join(config, "lancontrol"), 0700); err != nil {
		t.Fatal(err)
	}
	content := fmt.Sprintf("devices:\n  lab:\n    host: %s\n    username: fixture-admin\n  override:\n    host: %s\n    username: other-user\n", server.URL, server.URL)
	if err := os.WriteFile(filepath.Join(config, "lancontrol", "config.yaml"), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		args []string
	}{
		{"shell", []string{"connect", server.URL}},
		{"command", []string{"command", "--host", server.URL, "show", "version"}},
		{"api", []string{"api", "get", "/device", "--host", server.URL}},
		{"shell explicit override", []string{"connect", server.URL, "fixture-admin"}},
		{"command explicit override", []string{"command", "--host", server.URL, "--username", "fixture-admin", "show", "version"}},
		{"api explicit override", []string{"api", "get", "/device", "--host", server.URL, "--username", "fixture-admin"}},
		{"shell alias override", []string{"connect", "override", "fixture-admin"}},
		{"command alias", []string{"command", "--host", "lab", "show", "version"}},
		{"api alias override", []string{"api", "get", "/device", "--host", "override", "--username", "fixture-admin"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			user := "fixture-admin"
			if strings.Contains(tc.name, "override") || strings.Contains(tc.name, "alias") {
				user = "other-user"
			}
			t.Setenv("LANCONTROL_USERNAME", user)
			var out bytes.Buffer
			if err := run(t.Context(), tc.args, in, &out, io.Discard); err != nil || !strings.Contains(out.String(), "SL-SWTGW218AS") {
				t.Fatalf("device login failed: %v, %s", err, &out)
			}
		})
	}
}

func TestConsoleReauthenticatesSODOLAOnSessionExpiry(t *testing.T) {
	for _, tc := range []struct {
		name   string
		logins int32
		reads  int32
	}{
		{"recovers", 2, 2},
		{"bad password", 2, 1},
		{"expires again", 2, 2},
		{"permission denied", 1, 1},
		{"different device", 2, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const password = "fixture-password"
			t.Setenv("LANCONTROL_PASSWORD", password)
			const login = `<title>SL-SWTGW218AS</title><form method="post" name="login" action="login.cgi">
				<input name="username"><input name="password"><input name="Response"></form>`
			var logins, reads atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/login.cgi":
					if r.Method == http.MethodGet {
						io.WriteString(w, login)
						return
					}
					attempt := logins.Add(1)
					if r.FormValue("username") != "fixture-admin" || r.FormValue("password") != password {
						t.Error("reauthentication did not use the session credentials")
					}
					if tc.name == "bad password" && attempt > 1 {
						io.WriteString(w, login)
						return
					}
					http.SetCookie(w, &http.Cookie{Name: "session", Value: fmt.Sprint(attempt), Path: "/"})
					io.WriteString(w, "<html>Signed in</html>")
				case "/info.cgi":
					serial := 1
					if tc.name == "different device" {
						serial = int(logins.Load())
					}
					fmt.Fprintf(w, `<table>
						<tr><th>Device Model:</th><td>SL-SWTGW218AS</td></tr>
						<tr><th>Hardware Version:</th><td>V1.1</td></tr>
						<tr><th>Firmware Version:</th><td>V1.9</td></tr>
						<tr><th>MAC Address:</th><td>02:00:00:00:00:%02x</td></tr></table>`, serial)
				case "/vlan.cgi":
					reads.Add(1)
					if r.Method != http.MethodGet {
						t.Error("read recovery sent a configuration write")
					}
					if tc.name == "permission denied" {
						w.WriteHeader(http.StatusForbidden)
						return
					}
					cookie, _ := r.Cookie("session")
					if tc.name == "expires again" || cookie == nil || cookie.Value != "2" {
						io.WriteString(w, login)
						return
					}
					io.WriteString(w, `<form name="formVlanStatus"><table>
						<tr><th>VLAN</th><th>Name</th><th>Members</th><th>Tagged</th><th>Untagged</th></tr>
						<tr><td>42</td><td>Fixture VLAN</td><td>1</td><td>-</td><td>1</td></tr></table></form>`)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			var out bytes.Buffer
			c := console{out: &out}
			defer c.disconnect()
			if err := c.openDevice(t.Context(), []string{server.URL, "fixture-admin"}); err != nil {
				t.Fatal(err)
			}
			device, prompt := c.device, c.prompt()
			t.Setenv("LANCONTROL_PASSWORD", "not-the-session-password")
			err := c.execute(t.Context(), []string{"show", "vlan"})
			if tc.name == "recovers" {
				if err != nil || strings.Count(out.String(), "Fixture VLAN") != 1 {
					t.Fatalf("read after expiry: output %q, error %v", out.String(), err)
				}
			} else if err == nil || strings.Contains(err.Error(), password) || out.Len() != 0 {
				t.Fatalf("expected a safe terminal error: output %q, error %v", out.String(), err)
			}
			if logins.Load() != tc.logins || reads.Load() != tc.reads || c.device != device || c.prompt() != prompt {
				t.Fatalf("logins=%d reads=%d prompt=%q", logins.Load(), reads.Load(), c.prompt())
			}
		})
	}
}

func TestConsoleReauthenticatesTRENDnetRESTOnSessionExpiry(t *testing.T) {
	for _, tc := range []struct {
		name    string
		logins  int32
		reads   int32
		wantErr string
	}{
		{"recovers", 2, 2, ""},
		{"expires again", 2, 2, "HTTP status 401"},
		{"permission denied", 1, 1, "HTTP status 403"},
		{"different device", 2, 1, "original TRENDnet identity"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const password = "fixture-password"
			t.Setenv("LANCONTROL_PASSWORD", password)
			var logins, reads atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reply := func(key string, value any) {
					json.NewEncoder(w).Encode(map[string]any{"restful_res": map[string]any{"errCode": 0, key: value}})
				}
				switch r.URL.Path {
				case "/":
					io.WriteString(w, `<html><link href="/faviconTrendnet.ico"><div id="app"></div><script>this["webpackJsonpswitch-new-gui"]</script></html>`)
					return
				case "/static/js/module_name.js":
					io.WriteString(w, `{'modelName': 'TEG-3102WS'}`)
					return
				case "/api/system/login":
					var login struct{ User, Password string }
					if r.Method != http.MethodPatch || json.NewDecoder(r.Body).Decode(&login) != nil ||
						login.User != "fixture-admin" || login.Password != password {
						t.Error("reauthentication did not use the original credentials")
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					reply("token", fmt.Sprintf("fixture-token-%d", logins.Add(1)))
					return
				case "/api/system/logout":
					if r.Method != http.MethodPatch {
						t.Error("unexpected logout method")
					}
					reply("message", "logged out")
					return
				}
				if r.Method != http.MethodGet {
					t.Errorf("unexpected write to %s", r.URL.Path)
					w.WriteHeader(http.StatusMethodNotAllowed)
					return
				}
				if r.Header.Get("Authorization") != fmt.Sprintf("Bearer fixture-token-%d", logins.Load()) {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				switch r.URL.Path {
				case "/api/system/status":
					mac := "02:00:00:00:00:01"
					if tc.name == "different device" && logins.Load() > 1 {
						mac = "02:00:00:00:00:02"
					}
					reply("systemInfo", map[string]any{
						"modelName": "TEG-3102WS", "hardwareVersion": "v1.0R", "firmwareVersion": "v1.00.16",
						"protocolVersion": "v3.01.347", "totalPorts": 10, "fiberPortCount": 2, "macAddr": mac,
					})
				case "/api/ports/portprofile":
					var ports []map[string]any
					for i := 1; i <= 10; i++ {
						media := "Copper"
						if i > 8 {
							media = "Fiber"
						}
						ports = append(ports, map[string]any{"portNo": i, "portMediaType": media})
					}
					reply("portProfile", ports)
				case "/api/ports":
					reads.Add(1)
					if tc.name == "permission denied" {
						w.WriteHeader(http.StatusForbidden)
						return
					}
					if logins.Load() == 1 || tc.name == "expires again" {
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					var ports []map[string]any
					for i := 1; i <= 10; i++ {
						ports = append(ports, map[string]any{
							"portID": fmt.Sprint(i), "pvid": 1, "enable": true, "description": "fixture",
							"linkSpeed": "1G", "linkSpeedConf": "Auto", "acceptFrameType": "acceptAll", "flowControl": false,
						})
					}
					reply("portConfs", ports)
				case "/api/ports/sfpinfomation/9", "/api/ports/sfpinfomation/10":
					reply("SFPInformation", map[string]any{"SFP": map[string]bool{"Present": false}})
				case "/api/system/settings/mgmtinterface":
					reply("mgmtInterface", map[string]string{"uplinkPort": "2"})
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			var out bytes.Buffer
			c := console{out: &out}
			defer c.disconnect()
			if err := c.openDevice(t.Context(), []string{server.URL, "fixture-admin"}); err != nil {
				t.Fatal(err)
			}
			device, prompt := c.device, c.prompt()
			t.Setenv("LANCONTROL_PASSWORD", "not-the-session-password")
			err := c.execute(t.Context(), []string{"show", "visual"})
			if tc.wantErr == "" {
				if err != nil || strings.Count(out.String(), "╔") != 1 || !strings.Contains(out.String(), "02 ▲") {
					t.Fatalf("visual after expiry: output %q, error %v", out.String(), err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantErr) || out.Len() != 0 {
				t.Fatalf("expected %q: output %q, error %v", tc.wantErr, out.String(), err)
			}
			if logins.Load() != tc.logins || reads.Load() != tc.reads || c.device != device || c.prompt() != prompt {
				t.Fatalf("logins=%d reads=%d prompt=%q", logins.Load(), reads.Load(), c.prompt())
			}
		})
	}
}

type expiredCommit struct {
	testStagedVLAN
	attempted bool
}

func (p *expiredCommit) Apply(context.Context) (bool, error) {
	p.applies++
	if p.applies == 1 {
		return p.attempted, switches.ErrSessionExpired
	}
	return true, nil
}

type reconnectingFixture struct {
	testReadOnlySwitch
	renewals int
}

func (d *reconnectingFixture) RenewSession(context.Context, switches.Credentials) error {
	d.renewals++
	return nil
}

func TestCommitReauthenticatesOnlyBeforeAnyWriteAttempt(t *testing.T) {
	for _, attempted := range []bool{false, true} {
		t.Run(fmt.Sprint(attempted), func(t *testing.T) {
			d := &reconnectingFixture{}
			p := &expiredCommit{attempted: attempted}
			c := console{
				out: io.Discard, plan: p,
				device:      &switches.Connection{Session: d, Services: switches.Services{VLANEdit: p}},
				credentials: func(bool) (string, string, error) { return "", "fixture", nil },
			}
			err := c.execute(t.Context(), []string{"commit"})
			if attempted {
				if !errors.Is(err, switches.ErrApplyUncertain) || d.renewals != 0 || p.applies != 1 {
					t.Fatalf("attempted write was replayed or misreported: renewals=%d applies=%d err=%v", d.renewals, p.applies, err)
				}
			} else if err != nil || d.renewals != 1 || p.applies != 2 {
				t.Fatalf("pre-write expiry was not recovered: renewals=%d applies=%d err=%v", d.renewals, p.applies, err)
			}
			if c.pending() {
				t.Fatal("finished commit retained a mutable candidate")
			}
		})
	}
}
