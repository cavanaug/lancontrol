package trendnetedge

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func newMirrorFixture(t *testing.T, ports int) (*fixture, *switches.Connection, switches.MirrorIntent) {
	t.Helper()
	f, target := newFixture(t, ports)
	f.mu.Lock()
	f.boot = "1.00.003"
	f.diagnostics = map[string]string{
		"/DS/Mirror.js": fmt.Sprintf("var ds_MirrorEn=0; var ds_MirrTag=0; var ds_MirrSrc='%s';", strings.Repeat("0", ports)),
	}
	f.mu.Unlock()
	conn := openFixture(t, target)
	if conn.MirroringRead == nil || conn.MirroringWrite == nil {
		t.Fatal("matched stock draft is missing mirror reads or writes")
	}
	on, destination, rx, tx := true, strconv.Itoa(ports), []string{"4", "3"}, []string{"3", "4"}
	return f, conn, switches.MirrorIntent{ID: 1, Enabled: &on, DestinationPort: &destination, RXSourcePorts: &rx, TXSourcePorts: &tx}
}

func TestStockMirrorWrite(t *testing.T) {
	for _, ports := range []int{5, 8} {
		t.Run(strconv.Itoa(ports), func(t *testing.T) {
			assertStockMirrorRoundTrip(t, ports)
		})
	}
}

func assertStockMirrorRoundTrip(t *testing.T, ports int) {
	t.Helper()
	f, conn, intent := newMirrorFixture(t, ports)
	off := false
	// Replacing a staged removal in the console explicitly clears destination ingress.
	intent.DestinationIngress = &off
	disable := switches.MirrorIntent{ID: 1, Enabled: &off}
	for _, step := range []struct {
		intent         switches.MirrorIntent
		apply, changed bool
		writes         int
	}{
		{intent, false, true, 0},
		{intent, true, true, 1},
		{intent, true, false, 1},
		{disable, false, true, 1},
		{disable, true, true, 2},
		{disable, true, false, 2},
		{intent, true, true, 3},
	} {
		result, err := conn.Mutate(t.Context(), switches.Mutation{
			Resource: "mirror_sessions", Action: "update", Mirror: &step.intent,
		}, step.apply)
		f.mu.Lock()
		writes := f.writes
		f.mu.Unlock()
		after, ok := result.After.(switches.MirrorSession)
		if err != nil || result.Changed != step.changed || writes != step.writes || !ok || after.Enabled != *step.intent.Enabled {
			t.Fatalf("mirror update = %+v, %v (writes=%d)", result, err, writes)
		}
		if step.apply {
			rows, err := conn.MirroringRead.PortMirroring(t.Context())
			if err != nil || len(rows) != 1 || !rows[0].Equal(after) {
				t.Fatalf("mirror readback = %+v, %v; want %+v", rows, err, after)
			}
			if !after.Enabled && (after.DestinationPort != strconv.Itoa(ports) || len(after.RXSourcePorts)+len(after.TXSourcePorts) != 0) {
				t.Fatalf("disabled mirror should report its retained destination without inventing source directions: %+v", after)
			}
		}
	}
}

func TestStockMirrorDisableRequiresRetainedConfigReadback(t *testing.T) {
	for _, tc := range []struct{ name, disabled string }{
		{"destination changed", "var ds_MirrorEn=0; var ds_MirrTag=2; var ds_MirrSrc='00110';"},
		{"sources changed", "var ds_MirrorEn=0; var ds_MirrTag=5; var ds_MirrSrc='00100';"},
		{"sources omitted", "var ds_MirrorEn=0; var ds_MirrTag=5;"},
		{"settings cleared", "var ds_MirrorEn=0; var ds_MirrTag=0; var ds_MirrSrc='00000';"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, conn, _ := newMirrorFixture(t, 5)
			f.mu.Lock()
			f.diagnostics["/DS/Mirror.js"] = "var ds_MirrorEn=3; var ds_MirrTag=5; var ds_MirrSrc='00110';"
			f.mirrorAfterDisable = tc.disabled
			f.mu.Unlock()
			intent := switches.MirrorIntent{ID: 1, Enabled: new(false)}
			result, err := conn.Mutate(t.Context(), switches.Mutation{Resource: "mirror_sessions", Action: "update", Mirror: &intent}, true)
			f.mu.Lock()
			writes := f.writes
			f.mu.Unlock()
			if !errors.Is(err, switches.ErrApplyUncertain) || writes != 1 {
				t.Fatalf("disable returned %+v, %v with %d writes; want uncertain after one native disable", result, err, writes)
			}
		})
	}
}

func TestStockMirrorBindingDistinguishesDisableFromClear(t *testing.T) {
	for _, ports := range []int{5, 8} {
		t.Run(strconv.Itoa(ports), func(t *testing.T) {
			_, conn, _ := newMirrorFixture(t, ports)
			if !conn.MirroringRetainsConfig {
				t.Fatal("stock EdgeSmart mirror binding treats disable as clear")
			}
		})
	}
}

func TestDisabledMirrorDestinationIngressFalseIsNoOp(t *testing.T) {
	f, conn, _ := newMirrorFixture(t, 5)
	off := false
	request := switches.Mutation{Resource: "mirror_sessions", Action: "update", Mirror: &switches.MirrorIntent{
		ID: 1, DestinationIngress: &off,
	}}
	for _, apply := range []bool{false, true} {
		result, err := conn.Mutate(t.Context(), request, apply)
		before, beforeOK := result.Before.(switches.MirrorSession)
		after, afterOK := result.After.(switches.MirrorSession)
		if err != nil || result.Changed || !beforeOK || !afterOK || !before.Equal(after) || after.Enabled || after.DestinationIngress {
			t.Fatalf("apply=%v: mirror no-op = %+v, %v", apply, result, err)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.writes != 0 {
		t.Fatalf("disabled mirror no-op sent %d writes", f.writes)
	}
}

func TestStockMirrorWriteProtections(t *testing.T) {
	for _, test := range []struct {
		name   string
		setup  func(*fixture, *switches.MirrorIntent)
		want   error
		writes int
	}{
		{"different source sets", func(_ *fixture, i *switches.MirrorIntent) {
			i.TXSourcePorts = &[]string{"3"}
		}, switches.ErrUnsupported, 0},
		{"destination ingress", func(_ *fixture, i *switches.MirrorIntent) {
			i.DestinationIngress = new(true)
		}, switches.ErrUnsupported, 0},
		{"live destination", func(f *fixture, _ *switches.MirrorIntent) {
			f.link = 2
		}, switches.ErrConflict, 0},
		{"trunk member", func(f *fixture, _ *switches.MirrorIntent) {
			f.trunkList = "['00110']"
		}, switches.ErrConflict, 0},
		{"stale session", func(_ *fixture, i *switches.MirrorIntent) {
			i.Expected = &switches.MirrorSession{ID: 1, Enabled: true}
		}, switches.ErrConflict, 0},
		{"unchanged readback", func(f *fixture, _ *switches.MirrorIntent) {
			f.ignoreWrite = true
		}, switches.ErrApplyUncertain, 1},
		{"disabled trunk mask changed", func(f *fixture, _ *switches.MirrorIntent) {
			f.trunkEnabled = 0
			f.trunkList = "['00110']"
			f.trunkAfterWrite = "['00011']"
		}, switches.ErrApplyUncertain, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			f, conn, intent := newMirrorFixture(t, 5)
			f.mu.Lock()
			test.setup(f, &intent)
			f.mu.Unlock()
			_, err := conn.MirroringWrite.SetPortMirroring(t.Context(), intent, true)
			f.mu.Lock()
			writes := f.writes
			f.mu.Unlock()
			if !errors.Is(err, test.want) || writes != test.writes {
				t.Fatalf("mirror write = %v with %d writes, wanted %v with %d writes", err, writes, test.want, test.writes)
			}
		})
	}
}
