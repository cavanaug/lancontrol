package tplink

import (
	"errors"
	"maps"
	"testing"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestVLANAndDiagnosticPagesAreLazyAndScoped(t *testing.T) {
	f := newWriteFixture(t)
	ctx := readsnapshot.Scope(t.Context())
	assertPages := func(want map[string]int) {
		t.Helper()
		f.mu.Lock()
		defer f.mu.Unlock()
		if !maps.Equal(f.pageReads, want) {
			t.Fatalf("native requests = %v; want %v", f.pageReads, want)
		}
	}
	want := map[string]int{"/": 1, loginPath: 1, identityPath: 1, vlanPath: 1}
	for range 2 {
		vlans, err := f.connection.VLAN.VLANs(ctx)
		if err != nil || len(vlans) != 1 || vlans[0].Untagged[0] != "1" {
			t.Fatalf("VLANs = %+v, %v", vlans, err)
		}
		vlans[0].Untagged[0] = "changed"
	}
	assertPages(want)
	for range 2 {
		ports, err := f.connection.PortVLAN.PortVLANs(ctx)
		if err != nil || ports[1].PVID != 1 {
			t.Fatalf("PVIDs = %+v, %v", ports, err)
		}
		ports[1].PVID = 42
	}
	config, err := f.connection.IGMPConfigRead.IGMPConfig(ctx)
	if err != nil || !config.Global.Enabled || config.Global.ReportSuppression == nil || *config.Global.ReportSuppression != 0 {
		t.Fatalf("IGMP config = %+v, %v", config, err)
	}
	*config.Global.ReportSuppression = 1
	groups, err := f.connection.IGMPGroupsRead.IGMPGroups(ctx)
	if err != nil || len(groups) != 2 || groups[0].VLAN != 42 {
		t.Fatalf("IGMP groups = %+v, %v", groups, err)
	}
	groups[0].VLAN = 99
	status, err := f.connection.IGMP.IGMPSnooping(ctx)
	if err != nil || len(status.Groups) != 2 || status.Groups[0].VLAN != 42 {
		t.Fatalf("IGMP status = %+v, %v", status, err)
	}
	config, err = f.connection.IGMPConfigRead.IGMPConfig(ctx)
	if err != nil || *config.Global.ReportSuppression != 0 {
		t.Fatalf("IGMP cached config = %+v, %v", config, err)
	}
	loop, err := f.connection.LoopConfigRead.LoopDetectionConfig(ctx)
	if err != nil || !loop.Enabled {
		t.Fatalf("loop config = %+v, %v", loop, err)
	}
	loopStatus, err := f.connection.Loop.LoopProtection(ctx)
	if err != nil || loopStatus.Mode != "enabled" {
		t.Fatalf("loop status = %+v, %v", loopStatus, err)
	}
	maps.Copy(want, map[string]int{pvidPath: 1, "/IgmpSnoopingRpm.htm": 1, "/LoopPreventionRpm.htm": 1})
	assertPages(want)
	// Bad groups must not make the otherwise valid global config unavailable.
	f.mu.Lock()
	f.igmpPage = `<script>var igmp_ds = {state:0,suppressionState:1};</script>`
	f.mu.Unlock()
	ctx = readsnapshot.Scope(ctx)
	config, err = f.connection.IGMPConfigRead.IGMPConfig(ctx)
	if err != nil || config.Global.Enabled || *config.Global.ReportSuppression != 1 {
		t.Fatalf("new operation IGMP config = %+v, %v", config, err)
	}
	if _, err := f.connection.IGMPGroupsRead.IGMPGroups(ctx); err == nil {
		t.Fatal("accepted incomplete IGMP group table")
	}
	want["/IgmpSnoopingRpm.htm"]++
	assertPages(want)
}

func TestPortViewsShareOnlyWithinReadOperation(t *testing.T) {
	f := newWriteFixture(t)
	ctx := readsnapshot.Scope(t.Context())
	status, err := f.connection.Status.PortStatus(ctx)
	if err != nil || status[1].Enabled == nil || !*status[1].Enabled {
		t.Fatalf("initial port status = %+v, %v", status, err)
	}
	*status[1].Enabled = false
	f.mu.Lock()
	f.lag = 2
	f.mu.Unlock()
	groups, err := f.connection.LAG.LinkAggregation(ctx)
	if err != nil || len(groups) != 1 || groups[0].ID != "1" {
		t.Fatalf("same-operation LAG = %+v, %v; want original LAG 1", groups, err)
	}
	status, err = f.connection.Status.PortStatus(ctx)
	if err != nil || status[1].Enabled == nil || !*status[1].Enabled {
		t.Fatalf("caller modified cached port status: %+v, %v", status, err)
	}
	groups, err = f.connection.LAG.LinkAggregation(readsnapshot.Scope(ctx))
	if err != nil || len(groups) != 1 || groups[0].ID != "2" {
		t.Fatalf("next operation LAG = %+v, %v; want changed LAG 2", groups, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.settingsReads != 2 {
		t.Fatalf("port page reads = %d; want one per operation", f.settingsReads)
	}
}

func TestWriteDoesNotUseOrLeaveScopedPortState(t *testing.T) {
	f := newWriteFixture(t)
	ctx := readsnapshot.Scope(t.Context())
	status, err := f.connection.Status.PortStatus(ctx)
	if err != nil || status[1].Enabled == nil || !*status[1].Enabled {
		t.Fatalf("initial port status = %+v, %v", status, err)
	}
	f.mu.Lock()
	f.admin, f.ignoreWrites = 0, true
	f.mu.Unlock()
	request := switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{
		Port: "2", Enabled: new(true),
	}}
	if _, err := f.connection.Mutate(ctx, request, true); !errors.Is(err, switches.ErrApplyUncertain) || f.writeCount() != 1 {
		t.Fatalf("write with stale snapshot and unchanged readback: %v; writes=%d", err, f.writeCount())
	}
	status, err = f.connection.Status.PortStatus(ctx)
	if err != nil || status[1].Enabled == nil || *status[1].Enabled {
		t.Fatalf("port status after uncertain write = %+v, %v", status, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.settingsReads != 5 {
		t.Fatalf("port page reads = %d; want initial, plan, guard, verify, and post-write reads", f.settingsReads)
	}
}
