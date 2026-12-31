package tplinkeasymanaged

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestExactLoopPreventionWriters(t *testing.T) {
	for _, profile := range profiles {
		t.Run(profile.model, func(t *testing.T) {
			f := newLoopback(t)
			f.pages = fixturePages(t, profile.model, profile.hardware, profile.firmware, profile.ports, profile.lags, profile.omadaV2)
			zeros := strings.TrimSuffix(strings.Repeat("0,", profile.ports), ",")
			down := zeros + ",&" + strings.Repeat("1,", profile.ports) + "&" + strings.Repeat("0,", profile.ports) + "&" + strings.Repeat("0,", profile.ports) + "&"
			f.pages["portCur.xml"].Data = []byte(down)
			stp := func(state int) {
				f.pages["cfg_STP_Config.html"] = &fstest.MapFile{Data: fmt.Appendf(nil, `<script>var stp_ds={state:%d};</script>`, state)}
			}
			loop := func(enabled, state, policy string) {
				page := fmt.Sprintf("var lpEn=[%s]; var portState=[%s]; var recTime=[\"00:10\"];", enabled, state)
				if profile.omadaV2 {
					page += " var lpPortEn=[" + policy + "];"
				}
				f.pages[loopPage] = &fstest.MapFile{Data: []byte("<script>" + page + "</script>")}
			}
			loop("0", zeros, zeros)
			stp(0)
			connect := func() *switches.Connection {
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
				return conn
			}
			conn := connect()
			if conn.LoopConfigWrite == nil {
				t.Fatal("missing fixture-qualified global loop writer")
			}
			intent := switches.LoopDetectionIntent{Enabled: new(true)}
			apply := func(commit bool, want error, writes int) {
				t.Helper()
				_, err := conn.LoopConfigWrite.MutateLoopDetection(t.Context(), intent, commit)
				f.mu.Lock()
				defer f.mu.Unlock()
				if !errors.Is(err, want) || len(f.writes) != writes {
					t.Fatalf("apply=%t: %v, writes=%v; want %v and %d writes", commit, err, f.writes, want, writes)
				}
			}
			apply(false, nil, 0)
			f.mu.Lock()
			stp(1)
			f.mu.Unlock()
			apply(true, switches.ErrConflict, 0)
			f.mu.Lock()
			stp(0)
			f.pages["portCur.xml"].Data[0] = '1'
			f.mu.Unlock()
			apply(true, switches.ErrConflict, 0)
			f.mu.Lock()
			f.pages["portCur.xml"].Data = []byte(down)
			f.apply = func(path string, form url.Values) {
				if path != "/loop_prevention_set.cgi" || len(form) != 1 || form.Get("lpEn") != "1" {
					t.Errorf("unexpected loop setter: %s %v", path, form)
				}
				loop("1", zeros, zeros)
			}
			f.mu.Unlock()
			apply(true, nil, 1)
			apply(true, nil, 1)
			f.mu.Lock()
			f.apply = func(path string, form url.Values) {
				if path != "/loop_prevention_set.cgi" || len(form) != 1 || form.Get("lpEn") != "0" {
					t.Errorf("unexpected loop setter: %s %v", path, form)
				}
				loop("0", "1"+zeros[1:], zeros)
			}
			f.mu.Unlock()
			intent.Enabled = new(false)
			apply(true, switches.ErrApplyUncertain, 2)
		})
	}
}
