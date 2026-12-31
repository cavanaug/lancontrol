package tplinkeasymanaged

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"testing/fstest"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestEasyManagedCableActionStartsOnceAndRejectsStaleResult(t *testing.T) {
	for _, profile := range profiles {
		t.Run(profile.model, func(t *testing.T) {
			f := newLoopback(t)
			f.pages = fixturePages(t, profile.model, profile.hardware, profile.firmware, profile.ports, profile.lags, profile.omadaV2)
			f.pages[cableView] = &fstest.MapFile{Data: []byte(fmt.Sprintf(`<script>var portNumber=[%d];</script>`, profile.ports))}
			poll := &fstest.MapFile{}
			f.pages["cableCur.xml"] = poll
			qualifyCompletion := profile.model == "TL-SG205E"
			readsAfterStart := 0
			f.intercept = func(req *http.Request) bool {
				if req.URL.Path == "/cableCur.xml" {
					poll.Data = []byte("0,0,0,0,0&0,5,10,15,20&0,1,2,1,2&0,0,0,0,0&0,0,0,0,0")
					if len(f.writes) == 1 {
						readsAfterStart++
						if qualifyCompletion && readsAfterStart == 1 {
							poll.Data = []byte("1,0,0,0,0&0,0,0,0,0&0,0,0,0,0&0,0,0,0,0&0,0,0,0,0")
						}
					}
				}
				return false
			}
			start := httptest.NewServer
			if profile.omadaV2 {
				f.login = omadaLogin
				start = httptest.NewTLSServer
			}
			server := start(f)
			defer server.Close()
			if profile.omadaV2 {
				previousTransport := http.DefaultTransport
				http.DefaultTransport = server.Client().Transport
				defer func() { http.DefaultTransport = previousTransport }()
			}
			conn, err := Connect(t.Context(), server.URL, !profile.omadaV2, credentials)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if conn.CableTest == nil {
				t.Fatal("cable action not bound")
			}
			got, err := conn.CableTest.CableTest(t.Context(), "1")
			if qualifyCompletion && (err != nil || got.Port != "1" || len(got.Pairs) != 4) {
				t.Fatalf("complete cable test: %+v, %v", got, err)
			}
			if !qualifyCompletion && !errors.Is(err, switches.ErrApplyUncertain) {
				t.Fatalf("stale test result: %v", err)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if len(f.writes) != 1 || f.writes[0].path != "/cablediag.cgi" ||
				f.writes[0].values.Encode() != "port_sel="+strconv.Itoa(0) {
				t.Fatalf("unexpected cable actions: %+v", f.writes)
			}
		})
	}
}

func TestEasyManagedCablePollDecodesPairMeasurements(t *testing.T) {
	result, pending, err := parseCablePoll([]byte("0,&0,20,65535,11,&2,0,65535,1,&0,&0,"), "3")
	if err != nil || pending || result.Port != "3" || len(result.Pairs) != 4 {
		t.Fatalf("result = %+v, pending %t, %v", result, pending, err)
	}
	pairs := result.Pairs
	if pairs[0].Status != "normal" || pairs[0].LengthMeters == nil || *pairs[0].LengthMeters != 0 ||
		pairs[1].Status != "open" || pairs[1].FaultMeters == nil || *pairs[1].FaultMeters != 2 ||
		pairs[2].Status != "unavailable" || pairs[2].FaultMeters != nil || pairs[2].LengthMeters != nil ||
		pairs[3].Status != "short" || pairs[3].FaultMeters == nil || *pairs[3].FaultMeters != 1.1 {
		t.Fatalf("pairs: %+v", pairs)
	}
}
