package trendnetrpc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

func TestTEG3284WSRebootVerifiesFreshBoot(t *testing.T) {
	for _, tc := range []struct {
		name, before, after string
		afterSeconds        uint64
		uncertain           bool
	}{
		{name: "normal"},
		{name: "lost acknowledgement"},
		{name: "submission timed out"},
		{name: "management temporarily unavailable", after: "150", afterSeconds: 1},
		{name: "uptime did not reset", after: "1234567", uncertain: true},
		{name: "uptime older than the request", after: "9000", uncertain: true},
		{name: "TimeTicks rollover", before: "4294967295", uncertain: true},
		{name: "wrong MAC", uncertain: true},
		{name: "wrong bootloader", uncertain: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture, client, info := newRebootRPCFixture(t, t.Context(), tc.name, tc.before, tc.after)
			if !info.Reboot {
				t.Fatal("exact TRENDnet RPC profile did not advertise reboot")
			}
			timeout := 2 * time.Second
			if tc.uncertain {
				timeout = 350 * time.Millisecond
			}
			if tc.name == "submission timed out" {
				client.http.Timeout = 150 * time.Millisecond
			}
			if tc.name == "management temporarily unavailable" {
				timeout = 5 * time.Second
			}
			ctx, cancel := context.WithTimeout(t.Context(), timeout)
			defer cancel()
			result, err := client.Reboot(ctx)
			if tc.uncertain {
				var attempted *AttemptedError
				if !errors.As(err, &attempted) {
					t.Fatalf("expected uncertain reboot, got %+v, %v", result, err)
				}
			} else {
				want := switches.RebootResult{UptimeBeforeSeconds: 12345, UptimeAfterSeconds: tc.afterSeconds}
				if result != want || err != nil {
					t.Fatalf("reboot = %+v, %v; want %+v", result, err, want)
				}
			}
			fixture.mu.Lock()
			defer fixture.mu.Unlock()
			if fixture.writes != 1 || fixture.readback == 0 || fixture.logins <= fixture.writeLogin {
				t.Fatalf("writes=%d post-write reads=%d native logins=%d write login=%d",
					fixture.writes, fixture.readback, fixture.logins, fixture.writeLogin)
			}
		})
	}
}

func TestTEG3284WSRebootDiscoveryAndPreflight(t *testing.T) {
	for _, tc := range []struct {
		name        string
		verified    bool
		runtimeOnly bool
		wantBound   bool
		holdMACLock bool
		want        error
	}{
		{name: "qualified", wantBound: true},
		{name: "verified only", verified: true, wantBound: true},
		{name: "verified only at runtime", runtimeOnly: true, wantBound: true},
		{name: "unknown UI", want: ErrUnsupportedProfile},
		{name: "unsupported bootloader", want: ErrUnsupportedProfile},
		{name: "missing base MAC", want: ErrUnsupportedProfile},
		{name: "missing uptime", want: ErrUnsupportedProfile},
		{name: "wrong MAC before submit", wantBound: true, want: ErrConflict},
		{name: "chassis lock held", wantBound: true, holdMACLock: true, want: ErrConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			if tc.verified {
				ctx = webmgmt.WithVerifiedOnly(ctx)
			}
			fixture, client, info := newRebootRPCFixture(t, ctx, tc.name, "", "")
			if info.Reboot != tc.wantBound {
				t.Fatalf("reboot discovery = %+v; advertised=%t expected", info, tc.wantBound)
			}
			if tc.verified && info.DualBoot {
				t.Fatal("verified-only discovery advertised the fixture-only boot selectors")
			}
			if tc.holdMACLock {
				lock, err := writeLockKey("mac-02:00:00:00:00:01")
				if err != nil {
					t.Fatal(err)
				}
				defer lock.Close()
			}
			wantWrites := 0
			if tc.verified || tc.runtimeOnly {
				result, err := client.Reboot(webmgmt.WithVerifiedOnly(ctx))
				if err != nil || result.UptimeAfterSeconds >= result.UptimeBeforeSeconds {
					t.Fatalf("verified-only reboot = %+v, %v", result, err)
				}
				wantWrites = 1
			} else if tc.want != nil {
				if _, err := client.Reboot(ctx); !errors.Is(err, tc.want) {
					t.Fatalf("preflight reboot = %v; want %v", err, tc.want)
				}
			}
			fixture.mu.Lock()
			defer fixture.mu.Unlock()
			if fixture.writes != wantWrites {
				t.Fatalf("issued %d native writes, want %d", fixture.writes, wantWrites)
			}
		})
	}
}

type rebootRPCFixture struct {
	t                    *testing.T
	base                 *changeSetFixture
	fault, before, after string
	mu                   sync.Mutex
	writes, logins       int
	writeLogin, readback int
	deniedFirstProbe     bool
}

func newRebootRPCFixture(t *testing.T, ctx context.Context, fault, before, after string) (*rebootRPCFixture, *Client, Info) {
	t.Helper()
	base, _ := newChangeSetFixture(t)
	if before == "" {
		before = "1234567"
	}
	if after == "" {
		after = "0"
	}
	fixture := &rebootRPCFixture{t: t, base: base, fault: fault, before: before, after: after}
	server := httptest.NewServer(fixture)
	t.Cleanup(server.Close)
	client, info, err := Discover(ctx, server.URL, true, func() (string, string, error) {
		return "fixture", "test-only", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return fixture, client, info
}

func (f *rebootRPCFixture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.URL.Path {
	case keyPath:
		if f.writes != 0 && f.fault == "management temporarily unavailable" && !f.deniedFirstProbe {
			f.deniedFirstProbe = true
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		f.base.ServeHTTP(w, r)
	case loginPath:
		f.logins++
		fmt.Fprintf(w, `{"error":{"code":0},"gambit":"reboot-fixture-%d"}`, f.logins)
	case "/main.html":
		if f.fault == "unknown UI" {
			fmt.Fprint(w, "<html>unknown UI</html>")
			return
		}
		f.base.ServeHTTP(w, r)
	case rpcPath:
		f.serveRPC(w, r)
	default:
		f.base.ServeHTTP(w, r)
	}
}

func (f *rebootRPCFixture) serveRPC(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	form, err := url.ParseQuery(string(body))
	var rpc struct {
		Method string
		Params map[string]string
	}
	token := "reboot-fixture-" + strconv.Itoa(f.logins)
	if err != nil || json.Unmarshal([]byte(form.Get("RPC")), &rpc) != nil ||
		r.Method != http.MethodPost || form.Get("Gambit") != token ||
		(f.writes != 0 && f.logins <= f.writeLogin) {
		f.t.Error("reboot RPC did not use the current authenticated session")
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	reply := func(result any) {
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]int{"code": 0}, "result": result})
	}
	if rpc.Method == "CommonSet" && reflect.DeepEqual(rpc.Params, map[string]string{"Template": "sysReboot", "rebRestart": "1"}) {
		f.writes++
		f.writeLogin = f.logins
		switch f.fault {
		case "lost acknowledgement":
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				f.t.Errorf("simulating a lost reboot acknowledgement: %v", err)
				return
			}
			_ = conn.Close()
			return
		case "submission timed out":
			<-r.Context().Done()
			return
		}
		reply(nil)
		return
	}
	if rpc.Method != "CommonGet" {
		f.t.Errorf("unexpected write: %s %v", rpc.Method, rpc.Params)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if f.writes != 0 {
		f.readback++
	}
	switch rpc.Params["Template"] {
	case "sysSystemInfo":
		boot, uptime := "2.00.001", f.before
		if f.writes != 0 {
			uptime = f.after
		}
		if f.fault == "unsupported bootloader" || f.writes != 0 && f.fault == "wrong bootloader" {
			boot = "2.00.002"
		}
		system := map[string]string{"sysInfoDescr": "TEG-3284WS", "sysInfoFirmwareVersion": "1.00.003",
			"sysInfoBootloaderVersion": boot, "sysInfoObjectID": "1.3.6.1.4.1.28866.3.8"}
		if f.fault != "missing uptime" {
			system["sysInfoUpTime"] = uptime
		}
		reply(system)
	case "sysSystemCtrl":
		mac := "02-00-00-00-00-01"
		switch {
		case f.fault == "missing base MAC":
			mac = ""
		case f.writes != 0 && f.fault == "wrong MAC", f.logins > 1 && f.fault == "wrong MAC before submit":
			mac = "02-00-00-00-00-02"
		}
		reply(map[string]string{"systemSwitchBaseMacAddress": mac})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}
