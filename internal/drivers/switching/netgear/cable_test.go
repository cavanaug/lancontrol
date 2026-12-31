package netgear

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

func TestGS308TCableRequiresAnIdleStandaloneCopperPort(t *testing.T) {
	for _, tc := range []struct {
		name             string
		live, lag, wrong bool
		writes           int
		want             error
	}{
		{name: "idle selected copper", writes: 1},
		{name: "live copper", live: true, want: switches.ErrConflict},
		{name: "configured LAG member", lag: true, want: switches.ErrConflict},
		{name: "unrelated result", wrong: true, writes: 1, want: switches.ErrApplyUncertain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, fixture := openVLANBatchFixture(t, t.Context())
			fixture.mu.Lock()
			fixture.loopQuiescent, fixture.lagMember, fixture.cableWrongPort = !tc.live, tc.lag, tc.wrong
			fixture.mu.Unlock()
			if conn.CableTest == nil {
				t.Fatal("exact GS308T did not bind cable diagnostics")
			}
			result, err := conn.CableTest.CableTest(t.Context(), "g7")
			fixture.mu.Lock()
			defer fixture.mu.Unlock()
			if !errors.Is(err, tc.want) || len(fixture.posts) != tc.writes || (err == nil && result.Status != "open") {
				t.Fatalf("cable result %+v, %v; writes %v", result, err, fixture.posts)
			}
		})
	}
}

func TestGS308TVerifiedOnlyOmitsCableAndSyslogServices(t *testing.T) {
	conn, _ := openVLANBatchFixture(t, webmgmt.WithVerifiedOnly(t.Context()))
	if conn.CableTest != nil || conn.SyslogRead != nil || conn.SyslogWrite != nil {
		t.Fatal("verified-only must omit fixture-qualified cable and syslog services")
	}
}

func TestGS308TCableTriggerReturnsSelectedPort(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]json.RawMessage
		if r.Method != "POST" || r.URL.Path != "/cgi/set.cgi" || r.URL.Query().Get("cmd") != "diag_copper" ||
			json.NewDecoder(r.Body).Decode(&body) != nil || len(body) != 1 {
			t.Errorf("unexpected cable trigger: %s %s", r.Method, r.URL)
		}
		for key := range body {
			if key != "_ds=1&selEntry=2&xsrf=fixture&_de=1" {
				t.Errorf("unexpected cable form %q", key)
			}
		}
		io.WriteString(w, `{"status":"ok","ports":[{"port":2,"result":"lang('diag','txtOpenCable')","failloc":"yes","failloc_min":0,"failloc_max":4}]}`)
	}))
	t.Cleanup(server.Close)
	origin, _ := url.Parse(server.URL)
	d := &device{origin: origin, client: server.Client(), profile: profiles[0]}
	result, err := d.runCableTest(t.Context(), "g3", 2, "fixture")
	if err != nil || result.Port != "g3" || result.Status != "open" || result.FaultRangeMeters == nil ||
		result.FaultRangeMeters.Min != 0 || result.FaultRangeMeters.Max != 4 {
		t.Fatalf("result = %+v, %v", result, err)
	}
}

func TestGS308TCableRejectsUncorrelatedResults(t *testing.T) {
	for _, payload := range []string{
		`{"status":"ok","ports":[{"port":1,"result":"txtNormal"}]}`,
		`{"status":"ok","ports":[{"port":2,"result":"txtUntested"}]}`,
		`{"status":"ok","ports":[{"port":2,"result":"txtNormal","length_min":1}]}`,
	} {
		t.Run(payload, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				io.Copy(w, strings.NewReader(payload))
			}))
			t.Cleanup(server.Close)
			origin, _ := url.Parse(server.URL)
			d := &device{origin: origin, client: server.Client(), profile: profiles[0]}
			if _, err := d.runCableTest(t.Context(), "g3", 2, "fixture"); err == nil {
				t.Fatal("invalid response was accepted")
			}
		})
	}
}
