package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cavanaug/switchctl/internal/switches"
)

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
			t.Setenv("SWITCHCTL_PASSWORD", password)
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
			t.Setenv("SWITCHCTL_PASSWORD", "not-the-session-password")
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
