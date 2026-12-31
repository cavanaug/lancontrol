package trendnetrest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

func TestStockRebootVerifiesFreshAuthenticatedUptime(t *testing.T) {
	for _, tc := range []struct {
		name        string
		reply       string
		afterFields string
		afterMAC    string
		stallRead   bool
		uncertain   bool
	}{
		{name: "acknowledged", afterFields: `"serialNo":"FIXTURE-SERIAL","upTime":0,`},
		{name: "lost acknowledgement", reply: "disconnect", afterFields: `"serialNo":"FIXTURE-SERIAL","upTime":0,`},
		{name: "submission timeout", reply: "timeout", afterFields: `"serialNo":"FIXTURE-SERIAL","upTime":0,`},
		{name: "stalled readback is retried", afterFields: `"serialNo":"FIXTURE-SERIAL","upTime":0,`, stallRead: true},
		{name: "unchanged uptime", afterFields: `"serialNo":"FIXTURE-SERIAL","upTime":12345,`, uncertain: true},
		{name: "decrease inconsistent with elapsed time", afterFields: `"serialNo":"FIXTURE-SERIAL","upTime":100,`, uncertain: true},
		{name: "missing uptime", afterFields: `"serialNo":"FIXTURE-SERIAL",`, uncertain: true},
		{name: "replacement serial", afterFields: `"serialNo":"OTHER-SERIAL","upTime":0,`, uncertain: true},
		{name: "replacement MAC", afterFields: `"serialNo":"FIXTURE-SERIAL","upTime":0,`, afterMAC: "02:00:00:00:00:bb", uncertain: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mac := fixtureDeviceMAC(0x93)
			before := rebootFixtureStatus(`"serialNo":"FIXTURE-SERIAL","upTime":12345,`, mac)
			afterMAC := mac
			if tc.afterMAC != "" {
				afterMAC = tc.afterMAC
			}
			after := rebootFixtureStatus(tc.afterFields, afterMAC)
			var submissions, freshLogins, freshReads atomic.Int32
			target, _ := newFixture(t, rebootFixtureOverrides(), func(w http.ResponseWriter, r *http.Request) bool {
				const originalToken = "Bearer fixture-token"
				const freshToken = "Bearer fixture-fresh-token"
				switch r.URL.Path {
				case "/api/system/status", "/api/ports/portprofile":
					wantAuth := originalToken
					reply := before
					if submissions.Load() != 0 {
						wantAuth, reply = freshToken, after
					}
					if r.Method != http.MethodGet || r.Header.Get("Authorization") != wantAuth {
						t.Errorf("unexpected status/layout method or session for %s", r.URL.Path)
						w.WriteHeader(http.StatusUnauthorized)
						return true
					}
					if r.URL.Path == "/api/ports/portprofile" {
						reply = portProfileReply(t)
					} else if submissions.Load() != 0 {
						if freshReads.Add(1) == 1 && tc.stallRead {
							<-r.Context().Done()
							return true
						}
					}
					fmt.Fprint(w, reply)
				case "/api/system/reboot":
					submissions.Add(1)
					body, err := io.ReadAll(r.Body)
					if r.Method != http.MethodPost || r.Header.Get("Authorization") != originalToken ||
						r.Header.Get("Content-Type") != "text/plain;charset=UTF-8" ||
						err != nil || string(body) != `{"factoryReset":false}` {
						t.Errorf("incorrect normal reboot request: method=%s body=%s err=%v", r.Method, body, err)
					}
					switch tc.reply {
					case "disconnect":
						c, _, err := http.NewResponseController(w).Hijack()
						if err != nil {
							t.Errorf("closing the reboot response: %v", err)
							return true
						}
						_ = c.Close()
					case "timeout":
						<-r.Context().Done()
					default:
						fmt.Fprint(w, `{"restful_res":{"errCode":0}}`)
					}
				case "/api/system/login":
					if submissions.Load() == 0 {
						return false
					}
					freshLogins.Add(1)
					var login map[string]string
					if r.Method != http.MethodPatch || r.Header.Get("Authorization") != "" ||
						json.NewDecoder(r.Body).Decode(&login) != nil || login["user"] != "fixture-user" ||
						login["password"] != `synthetic"\secret` {
						t.Error("fresh authentication did not use the native login")
					}
					fmt.Fprint(w, strings.Replace(loginReply, "fixture-token", "fixture-fresh-token", 1))
				case "/api/system/logout":
					if r.Header.Get("Authorization") != freshToken {
						return false
					}
					fmt.Fprint(w, `{"restful_res":{"errCode":0}}`)
				default:
					return false
				}
				return true
			})
			conn := openRebootFixture(t, t.Context(), target)
			if conn.Reboot == nil {
				t.Fatal("exact stock profile with complete preflight did not bind reboot")
			}
			if tc.reply == "timeout" {
				conn.Session.(*device).client.Timeout = 100 * time.Millisecond
			}
			budget := 2 * time.Second
			if tc.uncertain {
				budget = 300 * time.Millisecond
			}
			if tc.stallRead {
				budget = 10 * time.Second
			}
			ctx, cancel := context.WithTimeout(t.Context(), budget)
			defer cancel()
			result, err := conn.Reboot.Reboot(ctx)
			if tc.uncertain {
				if !errors.Is(err, switches.ErrApplyUncertain) {
					t.Fatalf("unverified reboot returned result=%+v, error=%v", result, err)
				}
			} else {
				want := switches.RebootResult{UptimeBeforeSeconds: 12345, UptimeAfterSeconds: 0}
				if result != want || err != nil {
					t.Fatalf("reboot returned result=%+v, error=%v; want %+v", result, err, want)
				}
				if _, err := conn.Session.(*device).systemInfo(t.Context()); err != nil {
					t.Fatalf("session cannot read status after reboot: %v", err)
				}
			}
			if submissions.Load() != 1 || freshLogins.Load() == 0 || freshReads.Load() == 0 {
				t.Fatalf("submissions=%d, fresh logins=%d, fresh status reads=%d", submissions.Load(), freshLogins.Load(), freshReads.Load())
			}
			if tc.stallRead && (freshLogins.Load() < 2 || freshReads.Load() < 2) {
				t.Fatalf("stalled status request did not trigger fresh authentication and status read")
			}
		})
	}
}

func TestStockRebootOmitsUnqualifiedCapability(t *testing.T) {
	for _, tc := range []struct {
		name         string
		statusFields string
		bundle       string
		verifiedOnly bool
		available    bool
	}{
		{name: "default", statusFields: `"serialNo":"FIXTURE-SERIAL","upTime":12345,`, available: true},
		{name: "verified only", statusFields: `"serialNo":"FIXTURE-SERIAL","upTime":12345,`, verifiedOnly: true, available: true},
		{name: "unknown stock UI", statusFields: `"serialNo":"FIXTURE-SERIAL","upTime":12345,`, bundle: "unknown bundle"},
		{name: "missing uptime", statusFields: `"serialNo":"FIXTURE-SERIAL",`},
		{name: "malformed uptime", statusFields: `"serialNo":"FIXTURE-SERIAL","upTime":"12345",`},
		{name: "zero uptime baseline", statusFields: `"serialNo":"FIXTURE-SERIAL","upTime":0,`},
		{name: "missing serial", statusFields: `"upTime":12345,`},
		{name: "missing MAC", statusFields: `"serialNo":"FIXTURE-SERIAL","upTime":12345,`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mac := fixtureDeviceMAC(0x93)
			if tc.name == "missing MAC" {
				mac = ""
			}
			overrides := rebootFixtureOverrides()
			if tc.bundle != "" {
				overrides[writeBundle] = tc.bundle
			}
			var statusReads atomic.Int32
			target, _ := newFixture(t, overrides, func(w http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path != systemStatusPath {
					return false
				}
				if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer fixture-token" {
					t.Error("connect status did not use an authenticated GET")
				}
				statusReads.Add(1)
				fmt.Fprint(w, rebootFixtureStatus(tc.statusFields, mac))
				return true
			})
			ctx := t.Context()
			if tc.verifiedOnly {
				ctx = webmgmt.WithVerifiedOnly(ctx)
			}
			if conn := openRebootFixture(t, ctx, target); (conn.Reboot != nil) != tc.available {
				t.Fatalf("reboot available = %t, want %t", conn.Reboot != nil, tc.available)
			}
			if got := statusReads.Load(); got != 1 {
				t.Fatalf("cold connect issued %d system status reads, want 1", got)
			}
		})
	}
}

func TestStockRebootOmitsSiblingSharingStockBundle(t *testing.T) {
	const sibling = "TPE-3102WS"
	overrides := rebootFixtureOverrides()
	overrides["/static/js/module_name.js"] = `{'modelName': 'TPE-3102WS'}`
	overrides["/api/system/status"] = strings.Replace(rebootFixtureStatus(
		`"serialNo":"FIXTURE-SERIAL","upTime":12345,`, fixtureDeviceMAC(0x93)), "TEG-3102WS", sibling, 1)
	target, _ := newFixture(t, overrides)
	for _, p := range profiles {
		if p.model == sibling && p.firmware == "v1.00.16" {
			conn, err := connect(t.Context(), target, true, credentials(t), []profile{withFixtureWriteDigest(p)})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(conn.Close)
			if conn.Reboot != nil {
				t.Fatal("reboot was bound on a sibling that shares the bundle")
			}
			return
		}
	}
	t.Fatal("stock sibling profile is missing")
}

func TestStockRebootChecksLockedIdentity(t *testing.T) {
	mac := fixtureDeviceMAC(0x93)
	status := rebootFixtureStatus(`"serialNo":"FIXTURE-SERIAL","upTime":12345,`, mac)
	var replaced atomic.Bool
	target, _ := newFixture(t, rebootFixtureOverrides(), func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodGet || r.URL.Path != "/api/system/status" {
			return false
		}
		reply := status
		if replaced.Load() {
			reply = strings.Replace(status, "FIXTURE-SERIAL", "OTHER-SERIAL", 1)
		}
		fmt.Fprint(w, reply)
		return true
	})
	conn := openRebootFixture(t, t.Context(), target)
	if conn.Reboot == nil {
		t.Fatal("reboot service is missing")
	}
	lock, err := lockApply(mac)
	if err != nil {
		t.Fatal(err)
	}
	_, err = conn.Reboot.Reboot(t.Context())
	lock.Close()
	if !errors.Is(err, switches.ErrConflict) {
		t.Fatalf("contended reboot: %v", err)
	}
	replaced.Store(true)
	if _, err := conn.Reboot.Reboot(t.Context()); !errors.Is(err, switches.ErrConflict) {
		t.Fatalf("reboot against changed identity: %v", err)
	}
}

func rebootFixtureOverrides() map[string]string {
	return map[string]string{"/": loginPage + `<script src="` + writeBundle + `"></script>`}
}

func rebootFixtureStatus(extra, mac string) string {
	return strings.Replace(deviceInfo, `"modelName":`, fmt.Sprintf(`"macAddr":%q,%s"modelName":`, mac, extra), 1)
}

func openRebootFixture(t *testing.T, ctx context.Context, target string) *switches.Connection {
	t.Helper()
	conn, err := connect(ctx, target, true, credentials(t), []profile{withFixtureWriteDigest(profiles[0])})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	return conn
}
