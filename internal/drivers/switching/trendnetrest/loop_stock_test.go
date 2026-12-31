package trendnetrest

import (
	"errors"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestExactStockRESTLoopWriters(t *testing.T) {
	for _, model := range draftFixtureModels {
		if model.protocol == "" {
			continue
		}
		t.Run(model.model, func(t *testing.T) {
			conn, f := newTopologyFixtureFor(t, model)
			if conn.LoopConfigWrite == nil {
				t.Fatal("matched stock profile did not bind loop detection writer")
			}
			intent := switches.LoopDetectionIntent{Enabled: new(true)}
			run := func(apply bool, want error, writes int) {
				t.Helper()
				_, err := conn.LoopConfigWrite.MutateLoopDetection(t.Context(), intent, apply)
				f.mu.Lock()
				defer f.mu.Unlock()
				if !errors.Is(err, want) || len(f.patches) != writes {
					t.Fatalf("apply=%t: %v, patches=%q; want %v and %d patches", apply, err, f.patches, want, writes)
				}
			}
			run(false, nil, 0)
			f.mu.Lock()
			f.loopUplink = "t1"
			f.mu.Unlock()
			run(true, switches.ErrConflict, 0)
			f.mu.Lock()
			f.loopUplink = "8"
			f.loopPortFault = true
			f.mu.Unlock()
			run(true, switches.ErrConflict, 0)
			f.mu.Lock()
			f.loopPortFault = false
			f.mu.Unlock()
			run(true, nil, 1)
			run(true, nil, 1)
			f.mu.Lock()
			if f.patches[0] != `/api/lbd {"enable":true}` || f.stp["enable"] != true {
				t.Errorf("loop enable changed spanning tree or sent the wrong patch: %v, %v", f.patches, f.stp)
			}
			f.loopSTPAfterWrite = true
			f.mu.Unlock()
			intent.Enabled = new(false)
			run(true, switches.ErrApplyUncertain, 2)
		})
	}
}
