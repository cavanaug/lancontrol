package trendnetedge

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestStockEdgeGlobalLoopDetection(t *testing.T) {
	for _, ports := range []int{5, 8} {
		t.Run(fmt.Sprint(ports), func(t *testing.T) {
			f, target := newFixture(t, ports)
			f.mu.Lock()
			f.boot = "1.00.003"
			f.loopFirstDown = true
			f.diagnostics = map[string]string{
				"/DS/LBD.js": "var ds_LBDEn=0; var ds_LBDIntv=5; var ds_LBDRecv=60; var ds_LBDList=[[1,0]" +
					strings.Repeat(",[0,0]", ports-1) + "];",
				"/DS/STP.js": "var ds_STPEn=0;",
			}
			f.mu.Unlock()
			conn := openFixture(t, target)
			if conn.LoopConfigWrite == nil {
				t.Fatal("stock EdgeSmart did not bind global loop detection")
			}
			intent := switches.LoopDetectionIntent{Enabled: new(true)}
			change := func(apply bool, want error, writes int) {
				t.Helper()
				_, err := conn.LoopConfigWrite.MutateLoopDetection(t.Context(), intent, apply)
				f.mu.Lock()
				defer f.mu.Unlock()
				if !errors.Is(err, want) || f.writes != writes {
					t.Fatalf("apply=%t: %v, writes=%d; want %v and %d writes", apply, err, f.writes, want, writes)
				}
			}
			change(false, nil, 0)
			f.mu.Lock()
			f.diagnostics["/DS/STP.js"] = "var ds_STPEn=1;"
			f.mu.Unlock()
			change(true, switches.ErrConflict, 0)
			f.mu.Lock()
			f.diagnostics["/DS/STP.js"] = "var ds_STPEn=0;"
			f.loopFirstDown = false
			f.mu.Unlock()
			change(true, switches.ErrConflict, 0)
			f.mu.Lock()
			f.loopFirstDown = true
			f.link = 2
			f.mu.Unlock()
			change(true, switches.ErrConflict, 0)
			f.mu.Lock()
			f.link = 0
			f.mu.Unlock()
			change(true, nil, 1)
			change(true, nil, 1)
			intent.Enabled = new(false)
			f.mu.Lock()
			f.otherChange = true
			f.mu.Unlock()
			change(true, switches.ErrApplyUncertain, 2)
		})
	}
}
