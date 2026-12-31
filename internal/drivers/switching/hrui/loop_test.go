package hrui

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

func TestStockLoopModeWrite(t *testing.T) {
	for _, tc := range []struct {
		name, before, after, form string
		profile                   int
		apply, live, unchanged    bool
		want                      error
	}{
		{"plan detection without sending", "Off", "Loop Detection", "", 0, false, true, false, nil},
		{"stock detection", "Off", "Loop Detection", "cmd=loop&func_type=1&interval_time=17&recover_time=21", 0, true, true, false, nil},
		{"stock prevention", "Off", "Loop Prevention", "cmd=loop&func_type=2&interval_time=17&recover_time=21", 0, true, false, false, nil},
		{"explicit prevention replaces detection", "Loop Detection", "Loop Prevention", "cmd=loop&func_type=2&interval_time=17&recover_time=21", 0, true, false, false, nil},
		{"stock disable", "Loop Prevention", "Off", "cmd=loop&func_type=0&interval_time=17&recover_time=21", 0, true, false, false, nil},
		{"Horaco mode one", "Off", "Loop Detection", "cmd=loop&func_type=1&interval_time=17&recover_time=21", 1, true, true, false, nil},
		{"Horaco missing mode two", "Off", "Loop Prevention", "", 1, true, false, false, switches.ErrUnsupported},
		{"Horaco six-port prevention", "Off", "Loop Prevention", "cmd=loop&func_type=2&interval_time=17&recover_time=21", 2, true, false, false, nil},
		{"SODOLA six-port prevention", "Off", "Loop Prevention", "cmd=loop&func_type=2&interval_time=17&recover_time=21", 3, true, false, false, nil},
		{"already enabled", "Loop Detection", "Loop Detection", "", 0, true, true, false, nil},
		{"preserve STP on disable", "Spanning Tree", "Off", "", 0, true, true, false, nil},
		{"reject disabling STP implicitly", "Spanning Tree", "Loop Detection", "", 0, true, true, false, switches.ErrConflict},
		{"protect live links from blocking", "Off", "Loop Prevention", "", 0, true, true, false, switches.ErrConflict},
		{"require readback", "Off", "Loop Detection", "cmd=loop&func_type=1&interval_time=17&recover_time=21", 0, true, false, true, switches.ErrApplyUncertain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			profile := &profiles[tc.profile]
			var mu sync.Mutex
			mode, writes := tc.before, 0
			d := topologyFixture(t, profile, tc.live, func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				switch {
				case r.Method == http.MethodGet && r.URL.RequestURI() == "/loop.cgi":
					io.WriteString(w, loopFixturePage(mode, profile.ports, tc.profile != 1))
				case r.Method == http.MethodPost && r.URL.RequestURI() == "/loop.cgi":
					writes++
					body, _ := io.ReadAll(r.Body)
					if string(body) != tc.form {
						t.Errorf("native request = %q, want %q", body, tc.form)
					}
					if !tc.unchanged {
						mode = tc.after
					}
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL.RequestURI())
					http.NotFound(w, r)
				}
			})
			services := profile.services(d)
			if services.LoopConfigWrite == nil || !services.LoopModeWrite {
				t.Fatal("stock loop writer is not bound")
			}
			modes := map[string]switches.LoopDetectionMode{
				"Off":             "disabled",
				"Spanning Tree":   "disabled",
				"Loop Detection":  "detection",
				"Loop Prevention": "prevention",
			}
			before, err := services.LoopConfigRead.LoopDetectionConfig(t.Context())
			if want := modes[tc.before]; err != nil || before.Mode != want || before.Enabled != (want != "disabled") {
				t.Fatalf("read loop config = %+v, %v; want mode %s", before, err, want)
			}
			intent := switches.LoopDetectionIntent{Mode: new(modes[tc.after]), Expected: &before}
			if tc.name == "preserve STP on disable" || tc.name == "stock disable" {
				intent = switches.LoopDetectionIntent{Enabled: new(false), Expected: &before}
			}
			result, err := services.LoopConfigWrite.MutateLoopDetection(t.Context(), intent, tc.apply)
			if !errors.Is(err, tc.want) {
				t.Fatalf("result = %+v, err = %v; want %v", result, err, tc.want)
			}
			if err == nil {
				want := modes[tc.after]
				config, ok := result.After.(switches.LoopDetectionConfig)
				if !ok || config.Mode != want || config.Enabled != (want != "disabled") || result.Changed != (before.Mode != want) {
					t.Errorf("result = %+v, want mode %s with consistent enabled and changed status", result, want)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			wantWrites := 0
			if tc.form != "" {
				wantWrites = 1
			}
			if writes != wantWrites {
				t.Errorf("native writes = %d, want %d", writes, wantWrites)
			}
			if tc.before == "Spanning Tree" && mode != tc.before {
				t.Errorf("spanning-tree mode changed to %q", mode)
			}
		})
	}
}

func TestStockLoopUncertainApplyEvictsScopedRead(t *testing.T) {
	profile := &profiles[0]
	var mu sync.Mutex
	writes, reads := 0, 0
	d := topologyFixture(t, profile, false, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.URL.RequestURI() != loopPath {
			t.Errorf("unexpected %s %s", r.Method, r.URL.RequestURI())
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodPost {
			writes++
			http.Error(w, "write response lost", http.StatusBadGateway)
			return
		}
		reads++
		page := loopFixturePage("Off", profile.ports, true)
		if writes != 0 {
			// Simulate mode applying but the timer also changing unexpectedly.
			page = strings.Replace(loopFixturePage("Loop Detection", profile.ports, true), `value="17"`, `value="18"`, 1)
		}
		io.WriteString(w, page)
	})
	op := readsnapshot.Scope(t.Context())
	before, err := d.LoopDetectionConfig(op)
	if err != nil || before.Enabled {
		t.Fatalf("baseline: %+v, %v", before, err)
	}
	intent := switches.LoopDetectionIntent{Mode: new(switches.LoopDetectionDetect), Expected: &before}
	if result, err := d.MutateLoopDetection(op, intent, true); !errors.Is(err, switches.ErrApplyUncertain) {
		t.Fatalf("loop apply = %+v, %v; want uncertain", result, err)
	}
	status, err := d.LoopProtection(op)
	if err != nil || status.Mode != "Loop Detection" || status.Interval != "18" {
		t.Fatalf("status after ambiguous apply = %+v, %v", status, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if reads != 5 || writes != 1 {
		t.Fatalf("native loop GETs/POSTs = %d/%d, want 5/1 (including independent verification)", reads, writes)
	}
}

func TestStockLoopLegacyEnableRequiresExplicitMode(t *testing.T) {
	d := topologyFixture(t, &profiles[0], false, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("legacy enable attempted %s %s", r.Method, r.URL.RequestURI())
		http.NotFound(w, r)
	})
	result, err := d.MutateLoopDetection(t.Context(), switches.LoopDetectionIntent{Enabled: new(true)}, true)
	if !errors.Is(err, switches.ErrInvalidRequest) || !strings.Contains(err.Error(), "explicit loop mode") || result.Changed {
		t.Fatalf("legacy enable = %+v, %v; want explicit-mode error", result, err)
	}
}

func TestStockLoopRejectsStaleModeWithSameEnabledState(t *testing.T) {
	d := topologyFixture(t, &profiles[0], false, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.RequestURI() != loopPath {
			t.Errorf("stale intent attempted %s %s", r.Method, r.URL.RequestURI())
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, loopFixturePage("Loop Prevention", profiles[0].ports, true))
	})
	intent := switches.LoopDetectionIntent{
		Mode:     new(switches.LoopDetectionDisabled),
		Expected: &switches.LoopDetectionConfig{Enabled: true, Mode: switches.LoopDetectionDetect},
	}
	if result, err := d.MutateLoopDetection(t.Context(), intent, true); !errors.Is(err, switches.ErrConflict) || result.Changed {
		t.Fatalf("stale loop mode = %+v, %v; want conflict", result, err)
	}
}

func TestVerifiedOnlyKeepsStockLoopModeRead(t *testing.T) {
	server := switchFixture(t, systemPage, vlanPage, portPage(false))
	ctx := webmgmt.WithVerifiedOnly(t.Context())
	conn, err := Connect(ctx, server.URL, true, func(bool) (string, string, error) {
		return "lab-admin", "demo&=+#", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	if conn.Services.LoopConfigRead == nil || conn.Services.LoopConfigWrite != nil || conn.Services.LoopModeWrite {
		t.Fatal("verified-only should retain stock loop reads and hide fixture-qualified writes")
	}
}

func loopFixturePage(current string, ports int, prevention bool) string {
	var page strings.Builder
	page.WriteString(`<form name="loop" method="post" action="/loop.cgi"><select name="func_type">`)
	for id, mode := range []string{"Off", "Loop Detection", "Loop Prevention", "Spanning Tree"} {
		if id == 2 && !prevention {
			continue
		}
		selected := ""
		if mode == current {
			selected = " selected"
		}
		fmt.Fprintf(&page, `<option value="%d"%s>%s</option>`, id, selected, mode)
	}
	page.WriteString(`</select><input type="text" name="interval_time" value="17">
<input type="text" name="recover_time" value="21"><input type="hidden" name="cmd" value="loop">
<input type="submit"></form>`)
	if current == "Loop Prevention" {
		page.WriteString(`<table><tr><th>Port</th><th>Loop State</th><th>Loop Status</th></tr>`)
		for port := 1; port <= ports; port++ {
			fmt.Fprintf(&page, "<tr><td>Port %d</td><td>Enable</td><td>Forwarding</td></tr>", port)
		}
		page.WriteString("</table>")
	}
	return page.String()
}
