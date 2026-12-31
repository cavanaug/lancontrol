package netgear

import (
	"errors"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

func TestGS308TGlobalLoopProtection(t *testing.T) {
	for _, tc := range []struct {
		name                             string
		apply, enabled, alreadyEnabled   bool
		live, lag, loop, ignore, diverge bool
		single, logOnly                  bool
		want                             error
		writes                           int
	}{
		{name: "plan", enabled: true},
		{name: "enable", apply: true, enabled: true, writes: 1},
		{name: "disable", apply: true, alreadyEnabled: true, writes: 1},
		{name: "no-op with live links", apply: true, live: true},
		{name: "live links", apply: true, enabled: true, live: true, want: switches.ErrConflict},
		{name: "single management port", apply: true, enabled: true, single: true, logOnly: true, writes: 1},
		{name: "management port can be disabled", apply: true, enabled: true, single: true, want: switches.ErrConflict},
		{name: "lag", enabled: true, lag: true, want: switches.ErrConflict},
		{name: "observed loop", apply: true, alreadyEnabled: true, loop: true, want: switches.ErrConflict},
		{name: "unchanged readback", apply: true, enabled: true, ignore: true, want: switches.ErrApplyUncertain, writes: 1},
		{name: "changed RX policy", apply: true, enabled: true, diverge: true, want: switches.ErrApplyUncertain, writes: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, f := openVLANBatchFixture(t, t.Context())
			f.mu.Lock()
			f.loopQuiescent, f.lagMember = !tc.live, tc.lag
			f.loopIgnore, f.loopDiverge = tc.ignore, tc.diverge
			f.loopLivePort, f.loopLogOnly = tc.single, tc.logOnly
			if tc.alreadyEnabled {
				f.loopEnabled = 1
			}
			if tc.loop {
				f.loopFault = 1
			}
			f.mu.Unlock()
			if conn.LoopConfigWrite == nil {
				t.Fatal("exact stock profile did not bind global loop protection")
			}
			result, err := conn.LoopConfigWrite.MutateLoopDetection(t.Context(), switches.LoopDetectionIntent{Enabled: &tc.enabled}, tc.apply)
			f.mu.Lock()
			defer f.mu.Unlock()
			if !errors.Is(err, tc.want) || len(f.posts) != tc.writes || (err == nil && result.Changed != (tc.alreadyEnabled != tc.enabled)) {
				t.Fatalf("loop change = %+v, %v; writes %v", result, err, f.posts)
			}
		})
	}
}

func TestGS308TVerifiedOnlyOmitsLoopWriter(t *testing.T) {
	conn, _ := openVLANBatchFixture(t, webmgmt.WithVerifiedOnly(t.Context()))
	if conn.LoopConfigRead == nil || conn.LoopConfigWrite != nil {
		t.Fatal("verified-only must keep loop reads and exclude the fixture-qualified writer")
	}
}
