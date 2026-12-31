package trendnetrest

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestStockCableActions(t *testing.T) {
	for _, candidate := range profiles {
		if !candidate.isPhysicalServicesStock() && !candidate.is3524Stock() && !candidate.is7124Stock() {
			continue
		}
		t.Run(candidate.model, func(t *testing.T) {
			p := withFixtureWriteDigest(candidate)
			copper := p.physicalPorts - p.fiberPorts
			model := draftFixtureModel{p.model, p.hardware, p.firmware, copper, p.physicalPorts, p.protocol}
			overrides := model.overrides(t)
			overrides["/"] = strings.Replace(loginPage, "</html>", `<script src="`+p.writeBundle.path+`"></script></html>`, 1)
			overrides["/api/lag"] = `{"restful_res":{"errCode":0,"lagConfs":{"portTrunkings":[` +
				strings.ReplaceAll(trafficEmptyLAGs(), `"memberPorts":`, `"mode":0,"memberPorts":`) + `]}}}`
			overrides["/api/lbd"] = `{"restful_res":{"errCode":0,"lbdConfs":{"enable":false}}}`
			var triggers, reads atomic.Int32
			target, _ := newFixture(t, overrides, func(w http.ResponseWriter, req *http.Request) bool {
				switch req.URL.Path {
				case p.writeBundle.path:
					io.WriteString(w, fixtureBundle)
				case "/api/lag", "/api/lbd":
					io.WriteString(w, overrides[req.URL.Path])
				case "/api/ports/cablediag_extended/" + strconv.Itoa(copper):
					triggers.Add(1)
					if req.Method != http.MethodGet || req.Header.Get("Authorization") != "Bearer fixture-token" {
						t.Errorf("unexpected native action: %s %s", req.Method, req.URL)
					}
					io.WriteString(w, `{"restful_res":{"errCode":0,"fileURL":"tmp_result/fixture.json"}}`)
				case "/tmp_result/fixture.json":
					if triggers.Load() != 1 || req.Method != http.MethodGet || req.Header.Get("Authorization") != "Bearer fixture-token" {
						t.Errorf("result fetch preceded trigger or was not authenticated: %s %s", req.Method, req.URL)
					}
					if reads.Add(1) == 1 && p.model == "TEG-3102WS" {
						http.NotFound(w, req)
					} else {
						io.WriteString(w, cableReply)
					}
				default:
					return false
				}
				return true
			})
			conn, err := connect(t.Context(), target, true, credentials(t), []profile{p})
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if conn.CableTest == nil {
				t.Fatal("stock profile did not bind cable testing")
			}
			for _, id := range []string{"1", "t1", strconv.Itoa(copper + 1)} {
				if _, err := conn.CableTest.CableTest(t.Context(), id); !errors.Is(err, switches.ErrConflict) && !errors.Is(err, switches.ErrNotFound) {
					t.Fatalf("unsafe port %s accepted: %v", id, err)
				}
			}
			got, err := conn.CableTest.CableTest(t.Context(), strconv.Itoa(copper))
			if err != nil || got.Port != strconv.Itoa(copper) || len(got.Pairs) != 4 || triggers.Load() != 1 {
				t.Fatalf("cable result: %+v, %v; starts = %d", got, err, triggers.Load())
			}
		})
	}
}

const cableReply = `{"restful_res":{"errCode":0,"CableDiagResult":{"pairA":{"status":"OK","length":0},"pairB":{"status":"OPEN","length":12},"pairC":{"status":"Unknown","length":-1},"pairD":{"status":"CROSSTALK","length":5}}}}`

func TestTRENDnetCableResultPathCannotEscapeResultDirectory(t *testing.T) {
	for _, path := range []string{"//other.example/tmp_result/job", "tmp_result/../api/ports/cablediag/2", "tmp_result/job?q=x", "tmp_result/%2e%2e"} {
		if _, err := cableResultPath(path); err == nil {
			t.Errorf("accepted %q", path)
		}
	}
	if path, err := cableResultPath("tmp_result/1234.json"); path != "/tmp_result/1234.json" || err != nil {
		t.Fatalf("expected native result path; got %q, %v", path, err)
	}
}

func TestTRENDnetCablePairResult(t *testing.T) {
	got, err := parseCableResult([]byte(cableReply), "4")
	if err != nil || got.Port != "4" || len(got.Pairs) != 4 || got.Pairs[0].LengthMeters == nil ||
		*got.Pairs[0].LengthMeters != 0 || got.Pairs[1].Status != "open" || got.Pairs[1].FaultMeters == nil ||
		*got.Pairs[1].FaultMeters != 12 {
		t.Fatalf("result = %+v, %v", got, err)
	}
}

func TestTRENDnetCableTestNeverFollowsTriggerRedirect(t *testing.T) {
	var starts atomic.Int32
	target, _ := newFixture(t, nil, func(w http.ResponseWriter, req *http.Request) bool {
		if req.URL.Path == "/api/ports/cablediag_extended/4" {
			starts.Add(1)
			http.Redirect(w, req, req.URL.Path, http.StatusTemporaryRedirect)
			return true
		}
		return false
	})
	conn, err := Connect(t.Context(), target, true, credentials(t))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, err = conn.Session.(*device).runCableTest(t.Context(), "4")
	if !errors.Is(err, switches.ErrApplyUncertain) || starts.Load() != 1 {
		t.Fatalf("redirected trigger: %v, %d starts", err, starts.Load())
	}
}
