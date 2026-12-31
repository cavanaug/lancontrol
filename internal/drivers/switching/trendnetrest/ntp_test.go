package trendnetrest

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestTEG7124SNTPFormLeavesPortsAndDSTUntouched(t *testing.T) {
	state := nativeNTPTime{
		Enabled: new(true), Primary: "192.0.2.10", PrimaryPort: 124, SecondaryPort: 123,
		Timezone: "+00:00", TimezoneState: new(0), TimezoneIndex: new(0), Daylight: new(false),
	}
	intent := switches.NTPIntent{Add: &switches.NTPServer{Host: "time.example.test"}}
	result, next, err := state.plan(intent, true)
	if err != nil || !result.Changed || next.PrimaryPort != 124 {
		t.Fatalf("plan = %+v %+v %v", result, next, err)
	}
	body, err := json.Marshal(next.payload(true))
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"sntpEnable":true,"sntpServer":"192.0.2.10","sntpServer2":"time.example.test","sntpTimeZone":"+00:00","timezone_idx":0,"timezone_state":0}`
	if string(body) != want {
		t.Fatalf("body = %s, want %s", body, want)
	}
}

func TestPlanNTPPreservesNativeTimeSettings(t *testing.T) {
	native := nativeNTPTime{
		Enabled: new(true), Primary: "192.0.2.1", PrimaryPort: 123,
		Timezone: "+02:00", TimezoneState: new(2), TimezoneIndex: new(17), Daylight: new(true),
		DaylightStart: "Second-Sun-Mar,02:00", DaylightEnd: "First-Sun-Nov,02:00",
	}
	intent := switches.NTPIntent{Add: &switches.NTPServer{Host: "time.example.test", Port: 124}}
	result, expected, err := native.plan(intent, false)
	if err != nil || !result.Changed || expected.Secondary != "time.example.test" || expected.SecondaryPort != 124 ||
		expected.Primary != native.Primary || expected.Timezone != native.Timezone || expected.TimezoneIndex != native.TimezoneIndex ||
		expected.DaylightEnd != native.DaylightEnd || !*expected.Enabled {
		t.Fatalf("plan = %+v %+v %v", result, expected, err)
	}
	native.Enabled = new(false)
	if _, _, err := native.plan(intent, false); !errors.Is(err, switches.ErrConflict) {
		t.Fatalf("Local Time edit should be rejected: %v", err)
	}
}

func TestRESTNTPFormUsesStockDefaultForUnsetPort(t *testing.T) {
	config := nativeNTPTime{
		Enabled: new(true), Primary: "192.0.2.10", Daylight: new(false),
		TimezoneState: new(0), TimezoneIndex: new(0),
	}
	payload := config.payload(false)
	if payload["sntpPort"] != 123 || payload["sntpPort2"] != 123 {
		t.Fatalf("expected explicit port 123 where the stock read returned 0: %v", payload)
	}
}

func TestRESTNTPVerifiesServerAndClockReadback(t *testing.T) {
	const emptySecondary = `{"sntpEnable":true,"sntpServer":"192.0.2.10","sntpPort":123,"sntpServer2":"","sntpPort2":123,
		"sntpTimeZone":"+01:00","timezone_state":2,"timezone_idx":17,"daylightSavingEnable":false}`
	const withSecondary = `{"sntpEnable":true,"sntpServer":"192.0.2.10","sntpPort":123,"sntpServer2":"time.example.test","sntpPort2":124,
		"sntpTimeZone":"+01:00","timezone_state":2,"timezone_idx":17,"daylightSavingEnable":false}`
	conn, _ := newFirmwareFixture(t)
	_, f := advancedFixture(t, conn, map[string]string{ntpTimePath: `"timeConfs":` + emptySecondary},
		advancedFixtureWrite{path: ntpTimePath, method: "PATCH", body: withSecondary, readPath: ntpTimePath, reply: `"timeConfs":` + withSecondary},
		advancedFixtureWrite{path: ntpTimePath, method: "PATCH", body: `{"sntpEnable":true,"sntpServer":"192.0.2.10","sntpPort":123,
			"sntpServer2":"","sntpPort2":124,"sntpTimeZone":"+01:00","timezone_state":2,"timezone_idx":17,"daylightSavingEnable":false}`},
	)
	if conn.NTPRead == nil || conn.NTPWrite == nil {
		t.Fatal("matched stock firmware did not bind NTP")
	}
	add := switches.Mutation{Resource: "ntp", Action: "update", NTP: &switches.NTPIntent{
		Add: &switches.NTPServer{Host: "time.example.test", Port: 124},
	}}
	result, err := conn.Mutate(t.Context(), add, false)
	if err != nil || !result.Changed || f.seen != 0 {
		t.Fatalf("preview = %+v, %v; writes = %d", result, err, f.seen)
	}
	result, err = conn.Mutate(t.Context(), add, true)
	if err != nil || !result.Changed || f.seen != 1 {
		t.Fatalf("apply = %+v, %v; writes = %d", result, err, f.seen)
	}
	if result, err := conn.Mutate(t.Context(), add, true); err != nil || result.Changed || f.seen != 1 {
		t.Fatalf("no-op = %+v, %v; writes = %d", result, err, f.seen)
	}
	remove := switches.Mutation{Resource: "ntp", Action: "update", NTP: &switches.NTPIntent{Remove: "time.example.test"}}
	if _, err := conn.Mutate(t.Context(), remove, true); !errors.Is(err, switches.ErrApplyUncertain) || f.seen != 2 {
		t.Fatalf("unchanged native readback gave %v; writes = %d", err, f.seen)
	}
}

func TestRESTNTPActivatesWithBothPeersInOneWrite(t *testing.T) {
	const local = `{"sntpEnable":false,"sntpServer":"","sntpPort":0,"sntpServer2":"","sntpPort2":0,
		"sntpTimeZone":"+01:00","timezone_state":2,"timezone_idx":17,"daylightSavingEnable":false}`
	const unicast = `{"sntpEnable":true,"sntpServer":"192.0.2.10","sntpPort":123,"sntpServer2":"time.example.test","sntpPort2":123,
		"sntpTimeZone":"+01:00","timezone_state":2,"timezone_idx":17,"daylightSavingEnable":false}`
	conn, _ := newFirmwareFixture(t)
	_, f := advancedFixture(t, conn, map[string]string{ntpTimePath: `"timeConfs":` + local},
		advancedFixtureWrite{path: ntpTimePath, method: "PATCH", body: unicast, readPath: ntpTimePath, reply: `"timeConfs":` + unicast},
	)
	intent := switches.NTPIntent{Mode: "unicast", Servers: []switches.NTPServer{
		{Host: "192.0.2.10", Role: "primary", Port: 123},
		{Host: "time.example.test", Role: "secondary", Port: 123},
	}}
	for i, apply := range []bool{false, true, true} {
		result, err := conn.NTPWrite.MutateNTP(t.Context(), intent, apply)
		after, ok := result.After.(switches.NTPConfig)
		if err != nil || !ok || after.Mode != "unicast" || len(after.Servers) != 2 ||
			result.Changed != (i < 2) || f.seen != min(i, 1) {
			t.Fatalf("step %d: %+v, %v; writes = %d", i, result, err, f.seen)
		}
	}
}

func TestRESTNTPRequiresNativeTimezoneFields(t *testing.T) {
	const current = `{"sntpEnable":false,"sntpTimeZone":"+00:00","daylightSavingEnable":false`
	intent := switches.NTPIntent{Mode: "unicast", Servers: []switches.NTPServer{{Host: "192.0.2.10"}}}
	for _, fields := range []string{`,"timezone_state":0}`, `,"timezone_idx":0}`, `}`} {
		var state nativeNTPTime
		if err := json.Unmarshal([]byte(current+fields), &state); err != nil {
			t.Fatal(err)
		}
		_, _, err := state.plan(intent, false)
		var guard *switches.NTPGuard
		if !errors.As(err, &guard) || guard.Reason != "ntp_native_prerequisite" {
			t.Errorf("incomplete timezone fields %s: %v", fields, err)
		}
		withZeroFields := state
		withZeroFields.TimezoneState, withZeroFields.TimezoneIndex = new(0), new(0)
		if sameNTPTimeSettings(state, withZeroFields) {
			t.Errorf("readback accepted incomplete timezone fields %s", fields)
		}
	}
}
