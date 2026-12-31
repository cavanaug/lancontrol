package hrui

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestDraftCableTestsUseCheckedResultFromNativeAction(t *testing.T) {
	for _, tc := range []struct {
		name, port, before, after string
		profile, checked, writes  int
		live                      bool
		want                      error
	}{
		{"Horaco nine port", "2", "-", "Short", 1, 2, 1, false, nil},
		{"Horaco six port", "2", "-", "Short", 2, 2, 1, false, nil},
		{"SODOLA six port", "2", "-", "Short", 3, 2, 1, false, nil},
		{"SFP rejected", "6", "-", "Short", 3, 6, 0, false, switches.ErrUnsupported},
		{"active link rejected", "1", "-", "Short", 3, 1, 0, true, switches.ErrConflict},
		{"different checked port", "2", "-", "Short", 1, 3, 1, false, switches.ErrApplyUncertain},
		{"unchanged stale result", "2", "Short", "Short", 1, 2, 1, false, switches.ErrApplyUncertain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			profile := &profiles[tc.profile]
			var writes atomic.Int32
			d := topologyFixture(t, profile, tc.live, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.RequestURI() {
				case "/loop.cgi":
					io.WriteString(w, loopFixturePage("Off", profile.ports, tc.profile != 1))
				case "/info.cgi?page=cable_diag":
					io.WriteString(w, cableFixturePage(profile.ports, 0, tc.before))
				case "/info.cgi?P1=on&page=cable_diag":
					writes.Add(1)
					if r.Method != http.MethodGet {
						t.Errorf("cable action method = %s", r.Method)
					}
					io.WriteString(w, cableFixturePage(profile.ports, tc.checked, tc.after))
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL.RequestURI())
					http.NotFound(w, r)
				}
			})
			tester := profile.services(d).CableTest
			if tester == nil {
				t.Fatal("draft HRUI cable tester is not bound")
			}
			got, err := tester.CableTest(t.Context(), tc.port)
			if !errors.Is(err, tc.want) {
				t.Fatalf("cable result = %+v, err = %v; want %v", got, err, tc.want)
			}
			if err == nil && (got.Port != "2" || got.Status != "short" || len(got.Pairs) != 4 ||
				got.Pairs[0].Pair != "A" || got.Pairs[0].FaultMeters == nil || *got.Pairs[0].FaultMeters != 4) {
				t.Errorf("unexpected correlated cable result: %+v", got)
			}
			if int(writes.Load()) != tc.writes {
				t.Errorf("native actions = %d, want %d", writes.Load(), tc.writes)
			}
		})
	}
}

func cableFixturePage(ports, checked int, result string) string {
	var page strings.Builder
	page.WriteString(`<fieldset><legend>Cable Diagnostic</legend><form method="get" action="info.cgi"><table>
<tr><th>Check</th><th>Port</th><th>Test Result</th><th>Cable Fault Distance</th></tr>`)
	for port := 1; port <= ports; port++ {
		selectAttribute, status, distance := "", "-", "-"
		if port == checked {
			selectAttribute = " checked"
		}
		if port == checked || checked == 0 && port == 2 {
			status = result
			if status == "Short" {
				distance = "PairA:4(M), PairB:5(M), PairC:6(M), PairD:7(M)"
			}
		}
		fmt.Fprintf(&page, `<tr><td><input type="checkbox" name="P%d"%s></td><td>Port %d</td><td>%s</td><td>%s</td></tr>`,
			port-1, selectAttribute, port, status, distance)
	}
	page.WriteString(`</table><input type="submit"><input type="hidden" name="page" value="cable_diag"></form></fieldset>`)
	return page.String()
}
