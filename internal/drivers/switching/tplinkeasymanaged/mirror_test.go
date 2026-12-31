package tplinkeasymanaged

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestExactMirrorWriters(t *testing.T) {
	for _, profile := range profiles {
		t.Run(profile.model, func(t *testing.T) {
			f := newLoopback(t)
			f.pages = fixturePages(t, profile.model, profile.hardware, profile.firmware, profile.ports, profile.lags, profile.omadaV2)
			mirrorPageFor := func(enabled, destination, rx, tx int) {
				f.pages[mirrorPage] = &fstest.MapFile{Data: fmt.Appendf(nil,
					`<script>var max_mirror_num=2; var max_port_num=%d;
var mirr_info={mirrEn:[1,%d],mirrPort:[4,%d],ingress:[%d,1,0,0,%s],egress:[0,%d,0,0,%s]};</script>`,
					profile.ports, enabled, destination, rx, strings.TrimSuffix(strings.Repeat("0,", profile.ports-4), ","),
					tx, strings.TrimSuffix(strings.Repeat("0,", profile.ports-4), ","))}
			}
			mirrorPageFor(0, 0, 0, 0)
			var server *httptest.Server
			if profile.omadaV2 {
				f.login = omadaLogin
				server = httptest.NewTLSServer(f)
				previous := http.DefaultTransport
				http.DefaultTransport = server.Client().Transport
				t.Cleanup(func() { http.DefaultTransport = previous })
			} else {
				server = httptest.NewServer(f)
			}
			t.Cleanup(server.Close)
			conn, err := Connect(t.Context(), server.URL, !profile.omadaV2, credentials)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(conn.Close)
			if conn.MirroringWrite == nil {
				t.Fatal("missing stock mirror writer")
			}
			if conn.FirmwareLimitations&switches.FirmwareSyslog == 0 || conn.SyslogRead != nil || conn.SyslogWrite != nil {
				t.Fatal("stock profile should report remote syslog as firmware unsupported")
			}
			intent := switches.MirrorIntent{
				ID: 2, Enabled: new(true), DestinationPort: new("3"),
				RXSourcePorts: new([]string{"1"}), TXSourcePorts: new([]string{"2"}),
			}
			session := switches.MirrorSession{ID: 2, Enabled: true, DestinationPort: "3",
				RXSourcePorts: []string{"1"}, TXSourcePorts: []string{"2"}}
			check := func(intent switches.MirrorIntent, apply, changed bool, want error, writes int) {
				t.Helper()
				result, err := conn.MirroringWrite.SetPortMirroring(t.Context(), intent, apply)
				f.mu.Lock()
				defer f.mu.Unlock()
				if !errors.Is(err, want) || err == nil && result.Changed != changed || len(f.writes) != writes {
					t.Fatalf("mirror apply=%t: %+v, err=%v, writes=%v; want changed=%t, %v, %d writes", apply, result, err, f.writes, changed, want, writes)
				}
				if err == nil && intent.Enabled != nil && *intent.Enabled && !result.After.(switches.MirrorSession).Equal(session) {
					t.Fatalf("mirror after = %+v; want %+v", result.After, session)
				}
			}
			check(intent, false, true, nil, 0)
			stale := intent
			stale.Expected = &session
			check(stale, true, false, switches.ErrConflict, 0)
			conflicting := intent
			conflicting.DestinationPort = new("4")
			check(conflicting, true, false, switches.ErrConflict, 0)
			live := intent
			live.DestinationPort = new(fmt.Sprint(profile.ports))
			check(live, true, false, switches.ErrConflict, 0)
			f.mu.Lock()
			f.apply = func(path string, values url.Values) {
				want := url.Values{"state2": {"1"}, "oldDstPort2": {"0"}, "dstPort2": {"4"},
					"session": {"1"}, "ingressState": {"1"}, "egressState": {"2"}}
				if path != "/mirror_port_set.cgi" || !reflect.DeepEqual(values, want) {
					t.Errorf("mirror request %s %v; want %v", path, values, want)
				}
				mirrorPageFor(1, 3, 2, 2)
			}
			f.mu.Unlock()
			check(intent, true, true, nil, 1)
			check(intent, true, false, nil, 1)
			f.mu.Lock()
			f.apply = nil // accept the CGI without changing readback
			f.mu.Unlock()
			check(switches.MirrorIntent{ID: 2, RXSourcePorts: new([]string{})}, true, false, switches.ErrApplyUncertain, 2)
			f.mu.Lock()
			f.apply = func(path string, values url.Values) {
				var want url.Values
				switch len(f.writes) {
				case 3:
					want = url.Values{"session": {"1"}, "ingressState": {"0"}, "egressState": {"0"}}
					mirrorPageFor(1, 3, 0, 0)
				case 4:
					want = url.Values{"state2": {"0"}, "oldDstPort2": {"4"}, "dstPort2": {"0"}}
					mirrorPageFor(0, 0, 0, 0)
				}
				if path != "/mirror_port_set.cgi" || !reflect.DeepEqual(values, want) {
					t.Errorf("mirror request %s %v; want %v", path, values, want)
				}
			}
			f.mu.Unlock()
			check(switches.MirrorIntent{ID: 2, Enabled: new(false)}, true, true, nil, 4)
		})
	}
}
