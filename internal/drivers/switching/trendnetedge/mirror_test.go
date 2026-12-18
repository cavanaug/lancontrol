package trendnetedge

import (
	"errors"
	"testing"

	"github.com/cavanaug/switchctl/internal/switches"
)

func newMirrorFixture(t *testing.T) (*fixture, *switches.Connection, switches.MirrorIntent) {
	t.Helper()
	f, target := newFixture(t, 5)
	f.mu.Lock()
	f.diagnostics = map[string]string{
		"/DS/Mirror.js": "var ds_MirrorEn=0; var ds_MirrTag=0; var ds_MirrSrc='00000';",
	}
	f.mu.Unlock()
	conn := openFixture(t, target)
	if conn.MirroringWrite == nil {
		t.Fatal("matched stock draft is missing mirror writes")
	}
	on, destination, rx, tx := true, "5", []string{"4", "3"}, []string{"3", "4"}
	return f, conn, switches.MirrorIntent{ID: 1, Enabled: &on, DestinationPort: &destination, RXSourcePorts: &rx, TXSourcePorts: &tx}
}

func TestStockMirrorWrite(t *testing.T) {
	f, conn, intent := newMirrorFixture(t)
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
		{disable, true, true, 2},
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
	}
}

func TestDisabledMirrorDestinationIngressFalseIsNoOp(t *testing.T) {
	f, conn, _ := newMirrorFixture(t)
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
			f, conn, intent := newMirrorFixture(t)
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
