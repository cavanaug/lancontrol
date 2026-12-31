package trendnetrpc_test

import (
	"errors"
	"maps"
	"strconv"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestStockRPCBPDUPassthroughServices(t *testing.T) {
	for _, tc := range []struct {
		name              string
		verifiedOnly      bool
		change            func(*rstpFixture)
		canRead, canWrite bool
	}{
		{name: "exact", canRead: true, canWrite: true},
		{name: "verified only", verifiedOnly: true, canRead: true},
		{name: "different boot", change: func(f *rstpFixture) { f.boot = "2.00.002" }, canRead: true, canWrite: true},
		{name: "different object ID", change: func(f *rstpFixture) { f.objectID = "1.3.6.1.4.1.28866.2.56" }},
		{name: "different Physical page", change: func(f *rstpFixture) { f.physicalChunk = "deadbeef" }},
		{name: "different Protocol page", change: func(f *rstpFixture) { f.chunk = "deadbeef" }, canRead: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRSTPFixture(t)
			if tc.change != nil {
				tc.change(f)
			}
			conn := f.open(t, tc.verifiedOnly)
			if (conn.BPDUPassthroughRead != nil) != tc.canRead || (conn.BPDUPassthroughWrite != nil) != tc.canWrite {
				t.Fatalf("BPDU passthrough capabilities = %t, %t; want %t, %t",
					conn.BPDUPassthroughRead != nil, conn.BPDUPassthroughWrite != nil, tc.canRead, tc.canWrite)
			}
		})
	}
}

func TestStockRPCDisablesBPDUPassthroughInOneBulkCall(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	f := newRSTPFixture(t)
	f.link, f.bpdu = "1", "1"
	conn := f.open(t, false)
	if conn.BPDUPassthroughRead == nil || conn.BPDUPassthroughWrite == nil {
		t.Fatal("stock BPDU passthrough services missing")
	}
	disabled, live := false, []string{"7"}
	intent := switches.BPDUPassthroughIntent{Enabled: &disabled, ExpectedLivePorts: &live}
	ports, err := conn.BPDUPassthroughRead.BPDUPassthrough(t.Context())
	if err != nil || len(ports) != 28 || ports[6] != (switches.BPDUPassthroughPort{Port: "7", Enabled: true}) {
		t.Fatalf("before read = %+v, %v", ports, err)
	}
	for _, apply := range []bool{false, true} {
		result, err := conn.BPDUPassthroughWrite.MutateBPDUPassthrough(t.Context(), intent, apply)
		after, ok := result.After.([]switches.BPDUPassthroughPort)
		if err != nil || !result.Changed || !ok || len(after) != 28 {
			t.Fatalf("apply=%t: %+v, %v", apply, result, err)
		}
		for i, row := range after {
			if row.Port != strconv.Itoa(i+1) || row.Enabled {
				t.Fatalf("apply=%t: port result %+v", apply, row)
			}
		}
		if !apply {
			f.assertWrites(t, 0)
		}
	}
	f.assertWrites(t, 1)
	again, err := conn.BPDUPassthroughWrite.MutateBPDUPassthrough(t.Context(), intent, true)
	if err != nil || again.Changed {
		t.Fatalf("no-op = %+v, %v", again, err)
	}
	f.assertWrites(t, 1)
}

func TestStockRPCEnablesBPDUPassthrough(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	f := newRSTPFixture(t)
	conn := f.open(t, false)
	intent := switches.BPDUPassthroughIntent{Enabled: new(true)}
	result, err := conn.BPDUPassthroughWrite.MutateBPDUPassthrough(t.Context(), intent, true)
	if err != nil || !result.Changed {
		t.Fatalf("enable: %+v, %v", result, err)
	}
	f.assertWrites(t, 1)
	ports, err := conn.BPDUPassthroughRead.BPDUPassthrough(t.Context())
	if err != nil || len(ports) != 28 {
		t.Fatalf("readback: %+v, %v", ports, err)
	}
	for _, port := range ports {
		if !port.Enabled {
			t.Errorf("port %s did not enable BPDU passthrough", port.Port)
		}
	}
	intent.Enabled, intent.Port = new(false), new("27")
	result, err = conn.BPDUPassthroughWrite.MutateBPDUPassthrough(t.Context(), intent, true)
	if err != nil || !result.Changed {
		t.Fatalf("per-port disable: %+v, %v", result, err)
	}
	f.assertWrites(t, 2)
	ports, err = conn.BPDUPassthroughRead.BPDUPassthrough(t.Context())
	if err != nil || len(ports) != 28 || ports[26].Enabled || !ports[25].Enabled || !ports[27].Enabled {
		t.Fatalf("per-port readback: %+v, %v", ports, err)
	}
}

func TestStockRPCBPDUPassthroughLiveNoOpRejectsLinkMismatch(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	f := newRSTPFixture(t)
	conn := f.open(t, false)
	disabled, live := false, []string{"7"}
	_, err := conn.BPDUPassthroughWrite.MutateBPDUPassthrough(t.Context(),
		switches.BPDUPassthroughIntent{Enabled: &disabled, ExpectedLivePorts: &live}, true)
	if !errors.Is(err, switches.ErrConflict) {
		t.Fatalf("no-op apply error = %v; want live link conflict", err)
	}
	f.assertWrites(t, 0)
}

func TestStockRPCBPDUPassthroughSafety(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, tc := range []struct {
		name   string
		change func(*rstpFixture, *switches.BPDUPassthroughIntent)
	}{
		{"STP enabled", func(f *rstpFixture, _ *switches.BPDUPassthroughIntent) { f.config["stpStatus"] = "1" }},
		{"unknown BPDU passthrough", func(f *rstpFixture, _ *switches.BPDUPassthroughIntent) { f.bpdu = "" }},
		{"missing flow", func(f *rstpFixture, _ *switches.BPDUPassthroughIntent) { f.effect = "missing flow" }},
		{"stale BPDU passthrough", func(_ *rstpFixture, i *switches.BPDUPassthroughIntent) {
			i.Expected = []switches.BPDUPassthroughPort{{Port: "1", Enabled: false}}
		}},
		{"unknown link", func(f *rstpFixture, _ *switches.BPDUPassthroughIntent) { f.link = "0" }},
		{"unconfirmed live link", func(f *rstpFixture, _ *switches.BPDUPassthroughIntent) { f.link = "1" }},
		{"unexpected live link before write", func(f *rstpFixture, _ *switches.BPDUPassthroughIntent) { f.lateLink = true }},
		{"LAG configured", func(f *rstpFixture, _ *switches.BPDUPassthroughIntent) { f.lagMode = "3" }},
		{"management unavailable", func(f *rstpFixture, _ *switches.BPDUPassthroughIntent) { f.effect = "management unavailable" }},
		{"missing enabled value", func(_ *rstpFixture, i *switches.BPDUPassthroughIntent) { i.Enabled = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRSTPFixture(t)
			f.bpdu = "1"
			disabled := false
			intent := switches.BPDUPassthroughIntent{Enabled: &disabled}
			tc.change(f, &intent)
			conn := f.open(t, false)
			if conn.BPDUPassthroughWrite == nil {
				t.Fatal("stock BPDU passthrough write service missing")
			}
			if _, err := conn.BPDUPassthroughWrite.MutateBPDUPassthrough(t.Context(), intent, true); err == nil {
				t.Fatal("unsafe apply succeeded")
			}
			f.assertWrites(t, 0)
		})
	}
}

func TestStockRPCBPDUPassthroughRequiresVerifiedReadback(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, effect := range []string{"reject", "ignore", "wrong flow", "wrong VLAN", "wrong port priority", "management lost", "lost readback", "lost flow readback"} {
		t.Run(effect, func(t *testing.T) {
			f := newRSTPFixture(t)
			f.bpdu, f.effect = "1", effect
			conn := f.open(t, false)
			if conn.BPDUPassthroughWrite == nil {
				t.Fatal("stock BPDU passthrough write service missing")
			}
			disabled := false
			_, err := conn.BPDUPassthroughWrite.MutateBPDUPassthrough(t.Context(), switches.BPDUPassthroughIntent{Enabled: &disabled}, true)
			if !errors.Is(err, switches.ErrApplyUncertain) {
				t.Fatalf("apply error = %v; want uncertain outcome", err)
			}
			f.assertWrites(t, 1)
		})
	}
}

func (f *rstpFixture) applyBPDU(batch []map[string]string) bool {
	if len(batch) == 0 || len(batch) > f.ports || f.effect == "reject" {
		return false
	}
	updates := make(map[int]string, len(batch))
	for i, row := range batch {
		port, err := strconv.Atoi(row["phyInfIndex"])
		value := row["phyInfBPDUPassThrough"]
		if err != nil || port < 1 || port > f.ports || updates[port] != "" || value != "1" && value != "2" {
			return false
		}
		want := map[string]string{"phyInfIndex": strconv.Itoa(port), "phyInfMediaType": "1", "phyInfBPDUPassThrough": value}
		if port > f.copper {
			want["phyInfMediaType"] = "2"
		}
		if i == 0 {
			want["FuncName"] = "Port_Set"
		}
		if !maps.Equal(row, want) {
			return false
		}
		updates[port] = value
	}
	if f.effect != "ignore" {
		if f.bpduByPort == nil {
			f.bpduByPort = make(map[int]string)
		}
		maps.Copy(f.bpduByPort, updates)
	}
	return true
}
