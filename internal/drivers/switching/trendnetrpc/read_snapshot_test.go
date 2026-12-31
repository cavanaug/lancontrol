package trendnetrpc_test

import (
	"errors"
	"reflect"
	"testing"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestRPCReadScopeInvalidatesUncertainBPDUWrite(t *testing.T) {
	f := newRSTPFixture(t)
	f.bpdu, f.effect = "1", "wrong flow"
	conn := f.open(t, false)
	ctx := readsnapshot.Scope(t.Context())
	if rows, err := conn.BPDUPassthroughRead.BPDUPassthrough(ctx); err != nil || !rows[6].Enabled {
		t.Fatalf("initial BPDU = %+v, %v", rows, err)
	}
	_, err := conn.BPDUPassthroughWrite.MutateBPDUPassthrough(ctx, switches.BPDUPassthroughIntent{Enabled: new(false)}, true)
	if !errors.Is(err, switches.ErrApplyUncertain) {
		t.Fatalf("mutation = %v, want uncertain collateral change", err)
	}
	f.assertWrites(t, 1)
	f.mu.Lock()
	f.physicalReads = 0
	f.mu.Unlock()
	if rows, err := conn.BPDUPassthroughRead.BPDUPassthrough(ctx); err != nil || rows[6].Enabled {
		t.Fatalf("post-attempt BPDU = %+v, %v", rows, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.physicalReads != 1 {
		t.Fatalf("post-attempt /iss/specific/phyInfEntry.js reads = %d, want 1", f.physicalReads)
	}
}

func TestRPCReadScopeSharesSystemControl(t *testing.T) {
	f := newRSTPFixture(t)
	f.extraManifest = `,"chunk-ceb5bd12":"42f28b78"`
	f.readOverrides["sysSystemCtrl"] = map[string]string{
		"systemSwitchBaseMacAddress": "02-00-00-00-32-84", "systemWebAutoTimeoutInterval": "10",
	}
	conn := f.open(t, true)
	reads := 0
	f.mu.Lock()
	f.readPage = func(template string, _, _ int) any {
		if template == "sysSystemCtrl" {
			reads++
		}
		return nil
	}
	f.mu.Unlock()
	ctx := readsnapshot.Scope(t.Context())
	if info, err := conn.SystemInfoRead.SystemInfo(ctx); err != nil || info.BaseMAC != "02:00:00:00:32:84" {
		t.Fatalf("system info = %+v, %v", info, err)
	}
	if cfg, err := conn.ManagementWebRead.ManagementWeb(ctx); err != nil || cfg.IdleTimeoutMinutes != 10 {
		t.Fatalf("management web = %+v, %v", cfg, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if reads != 1 {
		t.Fatalf("sysSystemCtrl reads = %d, want 1", reads)
	}
}

func TestRPCReadScopeSharesQualifiedNativeTables(t *testing.T) {
	f := newRSTPFixture(t)
	conn := f.open(t, true)
	var reads map[string]int
	f.mu.Lock()
	reads = make(map[string]int)
	f.readPage = func(template string, _, _ int) any {
		reads[template]++
		return nil
	}
	f.physicalReads = 0
	f.mu.Unlock()
	counts := func() map[string]int {
		f.mu.Lock()
		defer f.mu.Unlock()
		result := reads
		if f.physicalReads != 0 {
			result["/iss/specific/phyInfEntry.js"] = f.physicalReads
		}
		reads = make(map[string]int)
		f.physicalReads = 0
		return result
	}

	ctx := readsnapshot.Scope(t.Context())
	s := conn.Services
	if lags, err := s.LAG.LinkAggregation(ctx); err != nil || len(lags) != 8 {
		t.Fatalf("LAGs = %+v, %v", lags, err)
	}
	inventory, err := s.Inventory.Inventory(ctx)
	if err != nil || len(inventory.Interfaces) != 28 || *inventory.Interfaces[6].LinkUp {
		t.Fatalf("inventory = %+v, %v", inventory, err)
	}
	*inventory.Interfaces[6].LinkUp = true
	if status, err := s.Status.PortStatus(ctx); err != nil || *status[6].LinkUp {
		t.Fatalf("physical status = %+v, %v", status, err)
	}
	if descriptions, err := s.InterfaceDescRead.InterfaceDescriptions(ctx); err != nil || len(descriptions) != 36 {
		t.Fatalf("descriptions = %+v, %v", descriptions, err)
	}
	if ports, err := s.PortVLAN.PortVLANs(ctx); err != nil || ports[6].PVID != 1 {
		t.Fatalf("port VLANs = %+v, %v", ports, err)
	}
	if ports, err := s.BPDUPassthroughRead.BPDUPassthrough(ctx); err != nil || ports[6].Enabled {
		t.Fatalf("BPDU passthrough = %+v, %v", ports, err)
	}
	if got, want := counts(), (map[string]int{"sysSystemInfo": 2, "dot1qVlanStaticEntry": 1, "dot1qPortVlanEntry": 1, "laPortChannelEntry": 1, "/iss/specific/phyInfEntry.js": 1}); !reflect.DeepEqual(got, want) {
		t.Errorf("composed native reads = %v, want %v", got, want)
	}

	f.mu.Lock()
	f.link = "1"
	f.mu.Unlock()
	if rows, err := s.Status.PortStatus(readsnapshot.Scope(t.Context())); err != nil || !*rows[6].LinkUp {
		t.Fatalf("new operation missed native link change: %+v, %v", rows, err)
	}
	if got, want := counts(), (map[string]int{"sysSystemInfo": 1, "/iss/specific/phyInfEntry.js": 1}); !reflect.DeepEqual(got, want) {
		t.Errorf("narrow native reads = %v, want %v", got, want)
	}
}
