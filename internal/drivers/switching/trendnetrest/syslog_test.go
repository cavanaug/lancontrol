package trendnetrest

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

func TestRESTSyslogNativeDestinationRoundTrip(t *testing.T) {
	conn, _ := newFirmwareFixture(t)
	assertSyslogNativeDestinationRoundTrip(t, conn)
	for _, m := range draftFixtureModels {
		if m.protocol == "" {
			continue
		}
		t.Run(m.model, func(t *testing.T) {
			p := profileForFixture(t, m)
			conn, _ := newFirmwareFixtureFor(t, p, m.overrides(t), "4")
			assertSyslogNativeDestinationRoundTrip(t, conn)
		})
	}
}

func assertSyslogNativeDestinationRoundTrip(t *testing.T, conn *switches.Connection) {
	t.Helper()
	const (
		path      = "/api/system/settings/log"
		empty     = `"LogSettings":{"enable":true,"ramLogParas":"CRITICAL","flashLogParas":"CRITICAL"}`
		populated = `"LogSettings":{"enable":true,"ramLogParas":"CRITICAL","flashLogParas":"CRITICAL","remoteParas":[{"serverIP":"192.0.2.10","serverPort":5140,"logFacility":"local0","remotelogSeverity":"EMERG"}]}`
	)
	_, f := advancedFixture(t, conn, map[string]string{path: empty, path + "/remote": "", path + "/delete_remote": ""},
		advancedFixtureWrite{path: path + "/remote", method: "POST", body: `[{"serverIP":"192.0.2.10","serverPort":5140,"logFacility":"local0","remotelogSeverity":"EMERG"}]`, readPath: path, reply: populated},
		advancedFixtureWrite{path: path + "/delete_remote", method: "POST", body: `[{"serverIP":"192.0.2.10","logFacility":"local0"}]`, readPath: path, reply: empty},
	)
	if conn.SyslogRead == nil || conn.SyslogWrite == nil {
		t.Fatal("qualified REST fixture did not bind syslog")
	}
	ctx := t.Context()
	config, err := conn.SyslogRead.Syslog(ctx)
	if err != nil || config.Enabled == nil || !*config.Enabled || config.Destinations == nil || len(config.Destinations) != 0 {
		t.Fatalf("empty syslog response: %+v, %v", config, err)
	}
	request := switches.Mutation{Resource: "syslog", Action: "create", Syslog: &switches.SyslogIntent{}}
	if err := json.Unmarshal([]byte(`{"host":"192.0.2.10","port":5140}`), request.Syslog); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Mutate(webmgmt.WithVerifiedOnly(ctx), request, true); !errors.Is(err, switches.ErrUnsupported) || f.seen != 0 {
		t.Fatalf("verified-only write: %v, %d writes", err, f.seen)
	}
	ipv6 := switches.Mutation{Resource: "syslog", Action: "create", Syslog: &switches.SyslogIntent{Host: "2001:db8::10"}}
	if _, err := conn.Mutate(ctx, ipv6, true); !errors.Is(err, switches.ErrUnsupported) || f.seen != 0 {
		t.Fatalf("IPv6 write outside the qualified scope: %v, %d writes", err, f.seen)
	}
	for i, apply := range []bool{false, true, true} {
		result, err := conn.Mutate(ctx, request, apply)
		if err != nil || result.Changed != (i < 2) || f.seen != min(i, 1) {
			t.Fatalf("step %d: %+v, %v; writes = %d", i, result, err, f.seen)
		}
		after := result.After.(switches.SyslogConfig)
		if len(after.Destinations) != 1 || after.Destinations[0].Port != 5140 ||
			after.Destinations[0].Severity == nil || *after.Destinations[0].Severity != 0 {
			t.Fatalf("unexpected resulting destination: %+v", after)
		}
	}
	request.Action = "delete"
	request.Syslog = &switches.SyslogIntent{Host: "192.0.2.10"}
	result, err := conn.Mutate(ctx, request, true)
	if err != nil || !result.Changed || f.seen != 2 {
		t.Fatalf("delete: %+v, %v; writes = %d", result, err, f.seen)
	}
	if result, err := conn.Mutate(ctx, request, true); err != nil || result.Changed || f.seen != 2 {
		t.Fatalf("delete no-op: %+v, %v; writes = %d", result, err, f.seen)
	}
}

func TestRESTSyslogRejectsDivergentNativeReadback(t *testing.T) {
	const path = "/api/system/settings/log"
	const before = `"LogSettings":{"enable":true,"ramLogParas":"CRITICAL","flashLogParas":"CRITICAL"}`
	const divergent = `"LogSettings":{"enable":true,"ramLogParas":"DEBUG","flashLogParas":"CRITICAL","remoteParas":[{"serverIP":"collector.example.test","serverPort":514,"logFacility":"local0","remotelogSeverity":"EMERG"}]}`
	conn, _ := newFirmwareFixture(t)
	_, f := advancedFixture(t, conn, map[string]string{path: before, path + "/remote": ""},
		advancedFixtureWrite{path: path + "/remote", method: "POST", body: `[{"serverIP":"collector.example.test","serverPort":514,"logFacility":"local0","remotelogSeverity":"EMERG"}]`, readPath: path, reply: divergent},
	)
	req := switches.Mutation{Resource: "syslog", Action: "create", Syslog: &switches.SyslogIntent{Host: "collector.example.test"}}
	if _, err := conn.Mutate(t.Context(), req, true); !errors.Is(err, switches.ErrApplyUncertain) || f.seen != 1 {
		t.Fatalf("divergent state returned %v after %d native writes", err, f.seen)
	}
}
