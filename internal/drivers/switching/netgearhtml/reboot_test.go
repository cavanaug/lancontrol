package netgearhtml

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const rebootFixtureSerial = "GS324TRebootFixture"

func TestGS324TNormalReboot(t *testing.T) {
	for _, tc := range []struct {
		name, afterMAC, afterSerial, afterBoot, afterUptime string
		dropResponse, waitForTimeout                        bool
		wantErr                                             error
	}{
		{name: "authenticated fresh boot"},
		{name: "verified despite lost response", dropResponse: true},
		{name: "different MAC", afterMAC: "02:00:00:00:00:02", wantErr: switches.ErrApplyUncertain},
		{name: "different serial", afterSerial: "ReplacementFixture", wantErr: switches.ErrApplyUncertain},
		{name: "different bootloader", afterBoot: "B1.0.0.6", wantErr: switches.ErrApplyUncertain},
		{name: "uptime did not reset", afterUptime: "2 days, 3 hours, 4 mins, 6 secs", waitForTimeout: true, wantErr: switches.ErrApplyUncertain},
		{name: "lower uptime predates request", afterUptime: "0 days, 0 hours, 5 mins, 0 secs", waitForTimeout: true, wantErr: switches.ErrApplyUncertain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := &rebootFixture{
				afterMAC: tc.afterMAC, afterSerial: tc.afterSerial, afterBoot: tc.afterBoot,
				afterUptime: tc.afterUptime, dropResponse: tc.dropResponse,
			}
			conn := fixture.connect(t, t.Context())
			if conn.Reboot == nil {
				t.Fatal("exact GS324T did not expose the reboot service")
			}
			ctx := t.Context()
			if tc.waitForTimeout {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 500*time.Millisecond)
				defer cancel()
			}
			got, err := conn.Reboot.Reboot(ctx)
			if !errors.Is(err, tc.wantErr) || fixture.posts.Load() != 1 || fixture.logins.Load() < 2 {
				t.Fatalf("reboot = %+v, %v; writes = %d, logins = %d", got, err, fixture.posts.Load(), fixture.logins.Load())
			}
			if tc.wantErr == nil && got != (switches.RebootResult{UptimeBeforeSeconds: 183845, UptimeAfterSeconds: 0}) {
				t.Fatalf("unexpected reboot result: %+v", got)
			}
		})
	}
}

func TestGS324TRebootVerificationStopsOnRejectedLogin(t *testing.T) {
	fixture := &rebootFixture{rejectReadbackLogin: true}
	conn := fixture.connect(t, t.Context())
	if conn.Reboot == nil {
		t.Fatal("missing reboot service for the exact authenticated profile")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2300*time.Millisecond)
	defer cancel()
	_, err := conn.Reboot.Reboot(ctx)
	if !errors.Is(err, switches.ErrApplyUncertain) || fixture.posts.Load() != 1 || fixture.logins.Load() != 2 {
		t.Fatalf("rejected readback returned %v; writes = %d, logins = %d", err, fixture.posts.Load(), fixture.logins.Load())
	}
}

func TestGS324TRebootRejectsUnsafePreflight(t *testing.T) {
	for _, tc := range []struct {
		name, beforeMAC, beforeUptime, action string
		holdLock                              bool
	}{
		{name: "MAC changes under lock", beforeMAC: "02:00:00:00:00:02"},
		{name: "unusable baseline uptime", beforeUptime: "0 days, 0 hours, 0 mins, 0 secs"},
		{name: "malformed baseline uptime", beforeUptime: "0 days, 99 hours, 0 mins, 0 secs"},
		{name: "ambiguous action", action: "/factoryDefault.html/a1"},
		{name: "another write holds the device lock", holdLock: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := &rebootFixture{beforeMAC: tc.beforeMAC, beforeUptime: tc.beforeUptime, action: tc.action}
			conn := fixture.connect(t, t.Context())
			if conn.Reboot == nil {
				t.Fatal("missing reboot service for the exact authenticated profile")
			}
			if tc.holdLock {
				lock, err := lockWrite(rebootFixtureSerial)
				if err != nil {
					t.Fatal(err)
				}
				defer lock.Close()
			}
			if _, err := conn.Reboot.Reboot(t.Context()); err == nil || fixture.posts.Load() != 0 {
				t.Fatalf("unsafe reboot returned %v and attempted %d writes", err, fixture.posts.Load())
			}
		})
	}
}

func TestGS324TRebootRequiresExactProfileAndNativeIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, boot, mac, uptime string
		verifiedOnly            bool
		available               bool
	}{
		{name: "verified only", verifiedOnly: true, available: true},
		{name: "different bootloader", boot: "B1.0.0.6"},
		{name: "invalid base MAC", mac: "00:00:00:00:00:00"},
		{name: "incomplete uptime", uptime: "2 days, 3 hours, 4 mins"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			if tc.verifiedOnly {
				ctx = webmgmt.WithVerifiedOnly(ctx)
			}
			conn := (&rebootFixture{boot: tc.boot, mac: tc.mac, uptime: tc.uptime}).connect(t, ctx)
			if (conn.Reboot != nil) != tc.available {
				t.Fatalf("reboot available = %t, want %t", conn.Reboot != nil, tc.available)
			}
		})
	}
}

type rebootFixture struct {
	boot, mac, uptime, beforeMAC, beforeUptime, action string
	beforeSerial                                       string
	afterMAC, afterSerial, afterBoot, afterUptime      string
	dropResponse, rejectReadbackLogin                  bool
	posts, logins, systemReads                         atomic.Int32
}

func (f *rebootFixture) connect(t *testing.T, ctx context.Context) *switches.Connection {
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
	return conn
}

func (f *rebootFixture) serve(t *testing.T, w http.ResponseWriter, r *http.Request) {
	switch r.Method + " " + r.URL.Path {
	case "GET /":
		if _, err := r.Cookie("SID"); err == nil {
			t.Error("reboot verification did not start with a fresh session")
		}
		io.WriteString(w, `<title>NETGEAR GS324T</title><form id="login-form" action="/base/cheetah_login.html" method="post">
<input type="password" name="pwd"><input type="hidden" name="CSRFToken" value="login-token"></form>`)
		return
	case "POST /base/cheetah_login.html":
		if r.FormValue("pwd") != "fixture-password" || r.FormValue("CSRFToken") != "login-token" {
			t.Error("invalid fixture login")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		login := f.logins.Add(1)
		if f.rejectReadbackLogin && login > 1 {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "SID", Value: fmt.Sprint(login), Path: "/"})
		io.WriteString(w, `<iframe name="maincontent"></iframe>`)
		return
	}
	sid, err := r.Cookie("SID")
	if err != nil {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /base/system/management/sysInfo.html":
		if f.posts.Load() != 0 && sid.Value == "1" {
			t.Error("readback reused the pre-reboot session")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.systemInfo(w)
	case "GET /deviceReboot.html":
		action := "/deviceReboot.html/a1"
		if f.action != "" {
			action = f.action
		}
		fmt.Fprintf(w, `<form action="%s" method="post">
<input type="hidden" name="CSRFToken" value="reboot-token">
<input type="hidden" name="v_1_1_1" value="1"><input type="hidden" name="v_1_1_2" value="">
<input type="hidden" name="v_1_2_1" value=""><input type="hidden" name="v_1_3_3" value="">
<input type="hidden" name="v_1_3_31" value=""><input type="hidden" name="v_2_1_1" value="">
<input type="hidden" name="submit_flag" value="0"><input type="hidden" name="submit_target" value="deviceReboot.html">
<input type="hidden" name="err_flag" value="0"><input type="hidden" name="err_msg" value="">
<input type="hidden" name="clazz_information" value="deviceReboot.html">
<input type="hidden" name="v_1_3_2" value="Cancel" disabled><input type="hidden" name="v_1_3_1" value="Apply" disabled>
</form>`, action)
	case "POST /deviceReboot.html/a1":
		f.posts.Add(1)
		want := url.Values{
			"CSRFToken": {"reboot-token"}, "submit_flag": {"8"}, "submit_target": {"deviceReboot.html"},
			"err_flag": {"0"}, "err_msg": {""}, "clazz_information": {"deviceReboot.html"},
			"v_1_1_1": {"1"}, "v_1_1_2": {"1"}, "v_1_2_1": {"Enable", "on"},
			"v_1_3_3": {""}, "v_1_3_31": {""}, "v_2_1_1": {""},
			"v_1_3_2": {"Cancel"}, "v_1_3_1": {"Apply"},
		}
		if err := r.ParseForm(); err != nil || !reflect.DeepEqual(r.PostForm, want) ||
			r.Referer() != "http://"+r.Host+"/deviceReboot.html" || sid.Value != "1" {
			t.Errorf("unexpected reboot submission: %v, %v", r.PostForm, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if f.dropResponse {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	case "GET /base/status.html":
		io.WriteString(w, `<form method="post" action="/base/status.html"><input type="hidden" name="CSRFToken" value="logout-token"></form>`)
	case "POST /base/status.html":
		w.WriteHeader(http.StatusNoContent)
	default:
		t.Errorf("unexpected reboot request %s %s", r.Method, r.URL.Path)
		http.NotFound(w, r)
	}
}

func (f *rebootFixture) systemInfo(w io.Writer) {
	serial, mac, boot, uptime := rebootFixtureSerial, "02:00:00:00:00:01", "B1.0.0.5", "2 days, 3 hours, 4 mins, 5 secs"
	serial = rebootFixtureValue(f.beforeSerial, serial)
	switch {
	case f.posts.Load() != 0:
		uptime = rebootFixtureValue(f.afterUptime, "0 days, 0 hours, 0 mins, 0 secs")
		serial = rebootFixtureValue(f.afterSerial, serial)
		mac = rebootFixtureValue(f.afterMAC, mac)
		boot = rebootFixtureValue(f.afterBoot, boot)
	case f.systemReads.Add(1) == 1:
		boot = rebootFixtureValue(f.boot, boot)
		mac = rebootFixtureValue(f.mac, mac)
		uptime = rebootFixtureValue(f.uptime, uptime)
	default:
		mac = rebootFixtureValue(f.beforeMAC, mac)
		uptime = rebootFixtureValue(f.beforeUptime, uptime)
	}
	fmt.Fprintf(w, `<table>
<tr><td aid="1_10_1_left">Serial Number</td><td aid="1_10_1_right">%s</td></tr>
<tr><td aid="1_13_1_left">System Up Time</td><td aid="1_13_1_right">%s</td></tr>
<tr><td aid="1_16_1_left">Base MAC Address</td><td aid="1_16_1_right">%s</td></tr>
<tr><td>Model Name</td><td>Boot Version</td><td>Software Version</td></tr>
<tr><td>GS324T</td><td>%s</td><td>1.0.0.43</td></tr></table>`, serial, uptime, mac, boot)
}

func rebootFixtureValue(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}
