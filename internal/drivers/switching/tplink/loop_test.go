package tplink

import (
	"errors"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestTL108ELoopPrevention(t *testing.T) {
	for _, scenario := range []struct {
		name             string
		live, lag, stale bool
		ignored          bool
		want             error
	}{
		{name: "verified change"},
		{name: "live port", live: true, want: switches.ErrConflict},
		{name: "configured lag", lag: true, want: switches.ErrConflict},
		{name: "stale baseline", stale: true, want: switches.ErrConflict},
		{name: "unverified write", ignored: true, want: switches.ErrApplyUncertain},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			fixture := newWriteFixture(t)
			fixture.mu.Lock()
			fixture.quiescent, fixture.ignoreWrites = !scenario.live, scenario.ignored
			fixture.loopEnabled = 0
			if !scenario.lag {
				fixture.lag = 0
			}
			fixture.mu.Unlock()
			conn := fixture.connection
			if conn.LoopConfigWrite == nil || conn.LoopPortsRead != nil {
				t.Fatal("expected global-only loop prevention writer")
			}
			intent := switches.LoopDetectionIntent{Enabled: new(true), Expected: &switches.LoopDetectionConfig{Enabled: scenario.stale}}
			preview, err := conn.LoopConfigWrite.MutateLoopDetection(t.Context(), intent, false)
			if scenario.want != switches.ErrConflict && (err != nil || !preview.Changed || fixture.writeCount() != 0) {
				t.Fatalf("preview: %+v %v, writes %d", preview, err, fixture.writeCount())
			}
			wantWrites := 1
			if scenario.want == switches.ErrConflict {
				wantWrites = 0
			}
			result, err := conn.LoopConfigWrite.MutateLoopDetection(t.Context(), intent, true)
			if !errors.Is(err, scenario.want) || fixture.writeCount() != wantWrites {
				t.Fatalf("apply: %+v %v, writes %d", result, err, fixture.writeCount())
			}
			if scenario.want != nil {
				return
			}
			intent.Expected = nil
			again, err := conn.LoopConfigWrite.MutateLoopDetection(t.Context(), intent, true)
			if err != nil || again.Changed || fixture.writeCount() != 1 {
				t.Fatalf("repeat: %+v %v, writes %d", again, err, fixture.writeCount())
			}
			intent.Enabled = new(false)
			result, err = conn.LoopConfigWrite.MutateLoopDetection(t.Context(), intent, true)
			if err != nil || !result.Changed || fixture.writeCount() != 2 {
				t.Fatalf("disable: %+v %v, writes %d", result, err, fixture.writeCount())
			}
		})
	}
}
