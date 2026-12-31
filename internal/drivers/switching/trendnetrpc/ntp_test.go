package trendnetrpc

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

func TestNTPDiscoveryDistinguishesUnqualifiedUIFromProbeFailure(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			fixture, client := newChangeSetFixture(t)
			fixture.mu.Lock()
			fixture.ntpAssetStatus = status
			fixture.mu.Unlock()
			ctx := webmgmt.WithVerifiedOnly(t.Context())
			_, info, err := Discover(ctx, client.origin.String(), true, func() (string, string, error) {
				return "fixture", "test-only", nil
			})
			if err != nil || !info.NTPRead || info.NTPWrite ||
				(info.NTPWriteProbeError != nil) != (status != http.StatusOK) {
				t.Fatalf("unexpected discovery result: %+v, %v", info, err)
			}
		})
	}
}

func TestNTPNativeRoundTrip(t *testing.T) {
	const host = "192.0.2.123"
	fixture, client := newChangeSetFixture(t)
	fixture.mu.Lock()
	fixture.ntpFixture = &ntpRPCFixture{t: t}
	fixture.mu.Unlock()
	add := switches.NTPIntent{Add: &switches.NTPServer{Host: host}}
	remove := switches.NTPIntent{Remove: host}
	for _, tc := range []struct {
		name    string
		intent  switches.NTPIntent
		apply   bool
		fault   string
		changed bool
		writes  int
		present bool
		wantErr error
	}{
		{name: "preview", intent: add, changed: true},
		{name: "add primary", intent: add, apply: true, changed: true, writes: 1, present: true},
		{name: "repeat add", intent: add, apply: true, writes: 1, present: true},
		{name: "stale baseline", intent: switches.NTPIntent{Remove: host, Expected: &switches.NTPConfig{Mode: "local", PollIntervalSeconds: 300}},
			apply: true, writes: 1, present: true, wantErr: switches.ErrConflict},
		{name: "restore empty table", intent: remove, apply: true, changed: true, writes: 2},
		{name: "acknowledged without change", intent: add, apply: true, fault: "ignore", changed: true, writes: 3},
		{name: "applied without acknowledgement", intent: add, apply: true, fault: "drop acknowledgement", changed: true, writes: 4, present: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture.mu.Lock()
			fixture.ntpFixture.fault = tc.fault
			fixture.mu.Unlock()
			var result switches.Result
			// Use the authenticated write session and native codec. The stock
			// System Time asset is qualified separately from this synthetic UI.
			err := client.withWriteSession(t.Context(), tc.apply, func(s *session) error {
				var err error
				result, err = s.mutateNTP(t.Context(), tc.intent, tc.apply)
				return err
			})
			fixture.mu.Lock()
			gotWrites := fixture.ntpFixture.writes
			fixture.mu.Unlock()
			var attempted *AttemptedError
			matchesError := errors.Is(err, tc.wantErr)
			if tc.fault != "" {
				matchesError = errors.As(err, &attempted)
			}
			if !matchesError || result.Changed != tc.changed || gotWrites != tc.writes {
				t.Fatalf("changed=%v, writes=%d, err=%v; expected %+v", result.Changed, gotWrites, err, tc)
			}
			var wantPeers []switches.NTPServer
			if tc.present {
				wantPeers = []switches.NTPServer{{Host: host, Role: "primary"}}
			}
			cfg, err := client.NTP(t.Context())
			if err != nil || cfg.Mode != "local" || cfg.PollIntervalSeconds != 300 || !slices.Equal(cfg.Servers, wantPeers) {
				t.Fatalf("native readback = %+v, %v; expected primary present=%t", cfg, err, tc.present)
			}
		})
	}
}

func TestNTPNativeActivation(t *testing.T) {
	fixture, client := newChangeSetFixture(t)
	fixture.mu.Lock()
	fixture.ntpFixture = &ntpRPCFixture{t: t}
	fixture.mu.Unlock()
	primary := switches.NTPIntent{Add: &switches.NTPServer{Host: "192.0.2.123", Role: "primary"}}
	secondary := switches.NTPIntent{Add: &switches.NTPServer{Host: "time.test", Role: "secondary"}}
	enable := switches.NTPIntent{Mode: "unicast"}
	for _, step := range []struct {
		intent switches.NTPIntent
		apply  bool
		mode   string
		peers  int
		writes int
		reason string
	}{
		{enable, true, "", 0, 0, "ntp_primary_required"},
		{secondary, false, "", 0, 0, "ntp_primary_required"},
		{primary, true, "local", 1, 1, ""},
		{secondary, false, "local", 2, 1, ""},
		{secondary, true, "local", 2, 2, ""},
		{enable, false, "unicast", 2, 2, ""},
		{enable, true, "unicast", 2, 3, ""},
		{enable, true, "unicast", 2, 3, ""},
	} {
		var result switches.Result
		err := client.withWriteSession(t.Context(), step.apply, func(s *session) error {
			var err error
			result, err = s.mutateNTP(t.Context(), step.intent, step.apply)
			return err
		})
		fixture.mu.Lock()
		writes := fixture.ntpFixture.writes
		fixture.mu.Unlock()
		if writes != step.writes {
			t.Fatalf("step %+v sent %d writes", step, writes)
		}
		if step.reason != "" {
			var guard *switches.NTPGuard
			if !errors.As(err, &guard) || guard.Reason != step.reason {
				t.Fatalf("step %+v: %v", step, err)
			}
			continue
		}
		after, ok := result.After.(switches.NTPConfig)
		if err != nil || !ok || after.Mode != step.mode || len(after.Servers) != step.peers || after.PollIntervalSeconds != 300 {
			t.Fatalf("step %+v: %+v, %v", step, result, err)
		}
	}
}

// The enclosing TRENDnet RPC fixture holds its lock while reading or editing.
type ntpRPCFixture struct {
	t                  *testing.T
	primary, secondary bool
	active             bool
	writes             int
	fault              string
}

func (f *ntpRPCFixture) read(template string) any {
	switch template {
	case "sntpGeneralGroup":
		if f.active {
			return json.RawMessage(`{"sntpStatus":"1","sntpPollInterval":"5"}`)
		}
		return json.RawMessage(`{"sntpStatus":"2","sntpPollInterval":"5"}`)
	case "sntpTzDSTGroup":
		return json.RawMessage(`{"sntpTimeZone":"0","sntpDSTStatus":"0","sntpDSTStartTime":"","sntpDSTEndTime":"","sntpDSTFowardOffset":"0"}`)
	case "sntpServerEntry":
		if f.primary && f.secondary {
			return json.RawMessage(`[{"sntpServerType":"1","sntpServerAddrType":"1","sntpServerAddr":"c000027b"},{"sntpServerType":"2","sntpServerAddrType":"3","sntpServerAddr":"74:69:6d:65:2e:74:65:73:74"}]`)
		}
		if f.primary {
			return json.RawMessage(`[{"sntpServerType":"1","sntpServerAddrType":"1","sntpServerAddr":"c000027b"}]`)
		}
		return json.RawMessage(`[]`)
	default:
		return nil
	}
}

func (f *ntpRPCFixture) edit(w http.ResponseWriter, params json.RawMessage, reply func(any)) {
	f.writes++
	const add = `[{"FuncName":"SNTPSvr_Add","sntpServerAddr":"c000027b","sntpServerAddrType":1,"sntpServerType":1}]`
	const remove = `[{"FuncName":"SNTPSvr_Del","sntpServerAddr":"c000027b","sntpServerAddrType":"1"}]`
	const addSecondary = `[{"FuncName":"SNTPSvr_Add","sntpServerAddr":"74:69:6d:65:2e:74:65:73:74","sntpServerAddrType":3,"sntpServerType":2}]`
	const activate = `[{"FuncName":"SntpGeneralGroup_Set","sntpPollInterval":"5","sntpStatus":"1"}]`
	switch {
	case f.primary && !f.secondary && !f.active && string(params) == addSecondary:
		f.secondary = true
		reply(nil)
		return
	case f.primary && f.secondary && !f.active && string(params) == activate:
		f.active = true
		reply(nil)
		return
	}
	if f.primary && string(params) != remove || !f.primary && string(params) != add {
		f.t.Errorf("unexpected SNTP edit for primary=%t: %s", f.primary, params)
		http.Error(w, "unexpected SNTP edit", http.StatusBadRequest)
		return
	}
	if f.fault != "ignore" {
		f.primary = !f.primary
	}
	if f.fault == "drop acknowledgement" {
		panic(http.ErrAbortHandler)
	}
	reply(nil)
}

func TestDecodeNTP(t *testing.T) {
	for _, tc := range []struct {
		name, mode, payload string
		wantMode, firstHost string
		wantCount           int
		fail                bool
	}{
		{"local no servers", "2", `[]`, "local", "", 0, false},
		{"SNTP primary IPv4 and secondary DNS", "1", `[
			{"sntpServerType":"2","sntpServerAddrType":"3","sntpServerAddr":"70:6f:6f:6c:2e:74:65:73:74"},
			{"sntpServerType":"1","sntpServerAddrType":"1","sntpServerAddr":"c0000201"}
		]`, "unicast", "192.0.2.1", 2, false},
		{"SNTP IPv6", "1", `[{"sntpServerType":"1","sntpServerAddrType":"2","sntpServerAddr":"20:01:0d:b8:00:00:00:00:00:00:00:00:00:00:00:01"}]`,
			"unicast", "2001:db8::1", 1, false},
		{"invalid DNS", "1", `[{"sntpServerType":"1","sntpServerAddrType":"3","sntpServerAddr":"ff"}]`, "", "", 0, true},
		{"missing server response", "2", `null`, "", "", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var rows []nativeNTPServer
			if err := json.Unmarshal([]byte(tc.payload), &rows); err != nil {
				t.Fatal(err)
			}
			var general nativeNTPGeneral
			if err := json.Unmarshal([]byte(`{"sntpStatus":"`+tc.mode+`","sntpPollInterval":"5"}`), &general); err != nil {
				t.Fatal(err)
			}
			state, err := decodeNTP(general, rows)
			if tc.fail {
				if err == nil {
					t.Fatalf("accepted invalid state: %+v", state)
				}
				return
			}
			if err != nil || state.Mode != tc.wantMode || state.Servers == nil || len(state.Servers) != tc.wantCount ||
				state.Status != nil || tc.wantCount > 0 && (state.Servers[0].Host != tc.firstHost ||
				state.Servers[0].Role != "primary" || state.PollIntervalSeconds != 300) {
				t.Fatalf("SNTP state = %+v, %v", state, err)
			}
		})
	}
}

func TestPlanNTPServerEdit(t *testing.T) {
	before := switches.NTPConfig{
		Mode: "local", PollIntervalSeconds: 60,
		Servers: []switches.NTPServer{{Host: "192.0.2.1", Role: "primary"}},
	}
	intent := switches.NTPIntent{Add: &switches.NTPServer{Host: "time.example.test"}}
	result, err := planNTPServerEdit(before, intent)
	if err != nil || !result.Changed {
		t.Fatalf("plan = %+v, %v", result, err)
	}
	if after := result.After.(switches.NTPConfig); after.Servers[1].Role != "secondary" || after.Mode != "local" {
		t.Fatalf("unexpected plan: %+v", after)
	}
	before.Mode = "unicast"
	if _, err := planNTPServerEdit(before, intent); !errors.Is(err, switches.ErrConflict) {
		t.Fatalf("active SNTP edit should be rejected: %v", err)
	}
}
