package trendnetedge

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestStockEdgeSmartCableAction(t *testing.T) {
	for _, total := range []int{5, 8} {
		t.Run(strconv.Itoa(total), func(t *testing.T) {
			f, _ := newFixture(t, total)
			f.diagnostics = map[string]string{
				"/DS/LBD.js": "var ds_LBDList=[[1,0]" + strings.Repeat(",[0,0]", total-1) + "];",
			}
			var starts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case cableResultScript:
					if starts.Load() == 0 {
						io.WriteString(w, "var ds_PortTest=0; var ds_MDIStatus=[];")
					} else {
						fmt.Fprintf(w, "var ds_PortTest=%d; var ds_MDIStatus=[[0,0],[1,3],[2,0],[4,11]];", total)
					}
				case "/cgi/CableDiag.cgi":
					starts.Add(1)
					if r.Method != "POST" || r.FormValue("testport") != strconv.Itoa(total) {
						t.Errorf("unexpected EdgeSmart action: %s %s", r.Method, r.URL)
					}
				default:
					f.serve(w, r)
				}
			}))
			defer server.Close()
			conn := openFixture(t, server.URL)
			if conn.CableTest == nil {
				t.Fatal("cable test not bound")
			}
			if _, err := conn.CableTest.CableTest(t.Context(), "1"); !errors.Is(err, switches.ErrConflict) {
				t.Fatalf("live port accepted: %v", err)
			}
			got, err := conn.CableTest.CableTest(t.Context(), strconv.Itoa(total))
			if err != nil || got.Port != strconv.Itoa(total) || len(got.Pairs) != 4 || starts.Load() != 1 {
				t.Fatalf("cable test: %+v, %v; starts %d", got, err, starts.Load())
			}
		})
	}
}

func TestEdgeSmartCableScriptUsesReportedPort(t *testing.T) {
	script, err := parseData("var ds_PortTest=5; var ds_MDIStatus=[[0,0],[1,3],[2,0],[4,11]];")
	if err != nil {
		t.Fatal(err)
	}
	got, err := parseCableResult(script, 5)
	if err != nil || got.Port != "5" || len(got.Pairs) != 4 || got.Pairs[1].FaultMeters == nil || *got.Pairs[1].FaultMeters != 3 {
		t.Fatalf("result = %+v, %v", got, err)
	}
}
