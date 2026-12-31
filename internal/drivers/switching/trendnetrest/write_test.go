package trendnetrest

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

func TestFirmwareWriteRoundTrip(t *testing.T) {
	t.Run("stock", func(t *testing.T) {
		conn, f := newFirmwareFixture(t)
		checkWriteRoundTrip(t, conn, f)
	})
	t.Run("stock live port", func(t *testing.T) {
		conn, f := newFirmwareFixture(t)
		f.mu.Lock()
		f.portChanges["linkSpeed"] = "1G"
		f.mu.Unlock()
		checkWriteRoundTrip(t, conn, f)
	})
	for _, m := range draftFixtureModels {
		t.Run(m.model+"/"+m.firmware, func(t *testing.T) {
			p := profileForFixture(t, m)
			if p.writeBundle.path == "" {
				target, _ := newFixture(t, m.overrides(t))
				conn, err := Connect(t.Context(), target, true, credentials(t))
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close()
				if !conn.Draft || conn.VLANWrite != nil || conn.InterfaceWrite != nil {
					t.Fatalf("unexpected demo-only services: %+v", conn.Services)
				}
				return
			}
			conn, f := newFirmwareFixtureFor(t, p, m.overrides(t), strconv.Itoa(m.total))
			if !conn.Draft || conn.Backup != nil || conn.VLANWrite == nil || conn.InterfaceWrite == nil {
				t.Fatalf("unexpected draft services: %+v", conn.Services)
			}
			checkWriteRoundTrip(t, conn, f)
		})
	}
}

func TestLLDPWriteRoundTrip(t *testing.T) {
	conn, f := newFirmwareFixture(t)
	if conn.LLDPRead == nil || conn.LLDPWrite == nil {
		t.Fatal("expected LLDP configuration services on exact stock fixture")
	}
	before, err := conn.LLDPRead.LLDPConfig(t.Context())
	if err != nil || !before.Enabled || before.HoldMultiplier != 4 {
		t.Fatalf("initial LLDP config: %+v, %v", before, err)
	}
	enabled := false
	interval, hold := 20, 6
	intent := switches.LLDPIntent{Enabled: &enabled, AdvertisementIntervalSeconds: &interval, HoldMultiplier: &hold, Expected: &before}
	request := switches.Mutation{Resource: "lldp", Action: "update", LLDP: &intent}
	for i, apply := range []bool{false, true} {
		result, err := conn.Mutate(t.Context(), request, apply)
		after := before
		after.Enabled = false
		after.AdvertisementIntervalSeconds, after.HoldMultiplier = interval, hold
		if err != nil || !result.Changed || result.Before != before || result.After != after || f.count() != i {
			t.Fatalf("LLDP apply=%t: %+v, %v, writes=%d", apply, result, err, f.count())
		}
	}
	if _, err := conn.Mutate(t.Context(), request, true); !errors.Is(err, switches.ErrConflict) || f.count() != 1 {
		t.Fatalf("stale LLDP candidate: %v, writes=%d", err, f.count())
	}
	intent.Expected = nil
	if result, err := conn.Mutate(t.Context(), request, true); err != nil || result.Changed || f.count() != 1 {
		t.Fatalf("no-op LLDP apply: %+v, %v, writes=%d", result, err, f.count())
	}
	for _, bad := range []struct{ interval, hold int }{{4, 6}, {7, 6}, {32768, 6}, {20, 1}, {20, 11}} {
		interval, hold = bad.interval, bad.hold
		if _, err := conn.Mutate(t.Context(), request, true); !errors.Is(err, switches.ErrInvalidRequest) || f.count() != 1 {
			t.Fatalf("invalid LLDP timers %+v: %v, writes=%d", bad, err, f.count())
		}
	}
	interval, hold = 20, 6
	f.mu.Lock()
	f.ignorePatch = true
	f.mu.Unlock()
	enabled = true
	if _, err := conn.Mutate(t.Context(), request, true); !errors.Is(err, switches.ErrApplyUncertain) || f.count() != 2 {
		t.Fatalf("unverified LLDP PATCH: %v, writes=%d", err, f.count())
	}
}

func TestVerifiedOnlyRejectsDraftLayer2WritesThroughNativeService(t *testing.T) {
	_, f := newFirmwareFixture(t)
	conn, err := connect(webmgmt.WithVerifiedOnly(t.Context()), f.target, true, credentials(t), []profile{withFixtureWriteDigest(profiles[0])})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	enabled, cos, rate := true, 3, 32
	for _, req := range []switches.Mutation{
		{Resource: "lldp", Action: "update", LLDP: &switches.LLDPIntent{Enabled: &enabled}},
		{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "4", Isolated: &enabled}},
		{Resource: "qos_ports", Action: "update", PortQoS: &switches.PortQoSIntent{Port: "4", COS: &cos}},
		{Resource: "storm_control", Action: "update", StormControl: &switches.StormControlIntent{Port: "4", BroadcastKbps: &rate}},
	} {
		for _, service := range []switches.Mutator{conn, conn.InterfaceWrite, conn.VLANWrite} {
			if _, err := service.Mutate(t.Context(), req, true); !errors.Is(err, switches.ErrUnsupported) || f.count() != 0 {
				t.Fatalf("verified-only accepted %#v via %T: %v (writes=%d)", req, service, err, f.count())
			}
		}
	}
}

func TestStockLogicalPortDescriptions(t *testing.T) {
	conn, f := newFirmwareFixtureFor(t, profiles[0], nil, "t8")
	if conn.InterfaceDescRead == nil {
		t.Fatal("stock TEG-3102WS did not bind the description reader")
	}
	if conn.LogicalDescEdit == nil {
		t.Fatal("stock TEG-3102WS did not bind the logical description editor")
	}
	if before, err := conn.LogicalDescEdit.LogicalPortDescription(t.Context(), "t8"); err != nil || before.Description != "Unassigned" {
		t.Fatalf("staged logical description baseline: %q, %v", before, err)
	}
	if _, err := conn.LogicalDescEdit.LogicalPortDescription(t.Context(), "8"); !errors.Is(err, switches.ErrNotFound) {
		t.Fatalf("logical editor accepted physical port: %v", err)
	}
	rows, err := conn.InterfaceDescRead.InterfaceDescriptions(t.Context())
	if err != nil || len(rows) != 18 || rows[0].Port != "1" || rows[10].Port != "t1" ||
		rows[17].Port != "t8" || rows[17].Description == nil || *rows[17].Description != "Unassigned" {
		t.Fatalf("interface descriptions: %+v, %v", rows, err)
	}
	physical, err := conn.Status.PortStatus(t.Context())
	if err != nil || len(physical) != 10 || physical[9].Port != "10" {
		t.Fatalf("physical-only status: %+v, %v", physical, err)
	}
	mismatch, err := Connect(t.Context(), f.target, true, credentials(t))
	if err != nil {
		t.Fatal(err)
	}
	defer mismatch.Close()
	if mismatch.InterfaceDescRead != nil || mismatch.LogicalDescEdit != nil {
		t.Fatal("bundle with the right name and wrong content bound logical descriptions")
	}
	f.mu.Lock()
	f.portChanges["description"] = nil
	f.mu.Unlock()
	if _, err := conn.InterfaceDescRead.InterfaceDescriptions(t.Context()); err == nil {
		t.Fatal("description reader accepted a logical row without a description")
	}
}

func TestStockLogicalPortDescriptionRoundTrip(t *testing.T) {
	conn, f := newFirmwareFixtureFor(t, profiles[0], nil, "t8")
	from, to := "Unassigned", "Lab trunk"
	intent := &switches.InterfaceIntent{Port: "t8", Description: &to, ExpectedDescription: &from}
	req := switches.Mutation{Resource: "interface", Action: "update", Interface: intent}
	for writes, apply := range []bool{false, true} {
		result, err := conn.Mutate(t.Context(), req, apply)
		gotBefore, beforeOK := result.Before.(switches.Interface)
		gotAfter, afterOK := result.After.(switches.Interface)
		if err != nil || !result.Changed || !beforeOK || !afterOK || gotBefore.Port != "t8" || gotAfter.Port != "t8" ||
			gotBefore.Description == nil || *gotBefore.Description != from || gotAfter.Description == nil ||
			*gotAfter.Description != to || f.count() != writes {
			t.Fatalf("description update apply=%t: %+v, %v, writes=%d", apply, result, err, f.count())
		}
	}
	if _, err := conn.Mutate(t.Context(), req, true); !errors.Is(err, switches.ErrConflict) || f.count() != 1 {
		t.Fatalf("stale description baseline: %v, writes=%d", err, f.count())
	}
	intent.ExpectedDescription = &to
	if result, err := conn.Mutate(t.Context(), req, true); err != nil || result.Changed || f.count() != 1 {
		t.Fatalf("no-op description apply: %+v, %v, writes=%d", result, err, f.count())
	}
	empty := ""
	intent.Description = &empty
	if _, err := conn.Mutate(t.Context(), req, true); err != nil || f.count() != 2 {
		t.Fatalf("clear description: %v, writes=%d", err, f.count())
	}
	rows, err := conn.InterfaceDescRead.InterfaceDescriptions(t.Context())
	if err != nil || len(rows) != 18 || rows[17].Description == nil || *rows[17].Description != "" {
		t.Fatalf("description read after clear: %+v, %v", rows, err)
	}
}

func TestStockLogicalPortDescriptionGuards(t *testing.T) {
	description, enabled, pvid, admission := "Lab", false, 1, "all"
	base := switches.InterfaceIntent{Port: "t8", Description: &description}
	for _, tc := range []struct {
		name   string
		intent func(*switches.InterfaceIntent)
		change func(*firmwareFixture)
		want   error
		apply  bool
		writes int
	}{
		{name: "mixed admin", intent: func(i *switches.InterfaceIntent) { i.Enabled = &enabled }, want: switches.ErrInvalidRequest},
		{name: "mixed PVID", intent: func(i *switches.InterfaceIntent) { i.PVID = &pvid }, want: switches.ErrInvalidRequest},
		{name: "mixed admission", intent: func(i *switches.InterfaceIntent) { i.Admission = &admission }, want: switches.ErrInvalidRequest},
		{name: "mixed isolation", intent: func(i *switches.InterfaceIntent) { i.Isolated = &enabled }, want: switches.ErrInvalidRequest},
		{name: "force on logical uplink", intent: func(i *switches.InterfaceIntent) { i.Force = true },
			change: func(f *firmwareFixture) { f.logicalUplink = true }, want: switches.ErrConflict},
		{name: "occupied slot", change: func(f *firmwareFixture) { f.logicalOccupied = true }, want: switches.ErrConflict},
		{name: "logical uplink", change: func(f *firmwareFixture) { f.logicalUplink = true }, want: switches.ErrConflict},
		{name: "incomplete form", change: func(f *firmwareFixture) { f.portChanges["flowControl"] = nil }, want: switches.ErrConflict},
		{name: "inconsistent VLAN views", change: func(f *firmwareFixture) { f.badMembership = true }, want: switches.ErrConflict},
		{name: "changed serial", change: func(f *firmwareFixture) { f.serialChanged = true }, want: switches.ErrConflict, apply: true},
		{name: "link changes before PATCH", change: func(f *firmwareFixture) { f.linkDuringRecheck = true },
			want: switches.ErrConflict, apply: true},
		{name: "acknowledged but unchanged", change: func(f *firmwareFixture) { f.ignorePatch = true },
			want: switches.ErrApplyUncertain, apply: true, writes: 1},
		{name: "LAG collateral change", change: func(f *firmwareFixture) { f.logicalLagDivergence = true },
			want: switches.ErrApplyUncertain, apply: true, writes: 1},
		{name: "port collateral change", change: func(f *firmwareFixture) { f.logicalPortDivergence = true },
			want: switches.ErrApplyUncertain, apply: true, writes: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, f := newFirmwareFixtureFor(t, profiles[0], nil, "t8")
			intent := base
			if tc.intent != nil {
				tc.intent(&intent)
			}
			if tc.change != nil {
				f.mu.Lock()
				tc.change(f)
				f.mu.Unlock()
			}
			req := switches.Mutation{Resource: "interface", Action: "update", Interface: &intent}
			if _, err := conn.Mutate(t.Context(), req, tc.apply); !errors.Is(err, tc.want) || f.count() != tc.writes {
				t.Fatalf("logical description: %v, writes=%d", err, f.count())
			}
		})
	}
	t.Run("verified-only", func(t *testing.T) {
		_, f := newFirmwareFixtureFor(t, profiles[0], nil, "t8")
		conn, err := connect(webmgmt.WithVerifiedOnly(t.Context()), f.target, true, credentials(t), []profile{withFixtureWriteDigest(profiles[0])})
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if conn.InterfaceDescRead == nil {
			t.Fatal("verified-only suppressed the hardware-evidenced reader")
		}
		if conn.LogicalDescEdit != nil {
			t.Fatal("verified-only bound the draft logical description editor")
		}
		req := switches.Mutation{Resource: "interface", Action: "update", Interface: &base}
		if _, err := conn.Mutate(t.Context(), req, true); !errors.Is(err, switches.ErrUnsupported) || f.count() != 0 {
			t.Fatalf("verified-only logical description: %v, writes=%d", err, f.count())
		}
	})
	t.Run("TPE with the same stock UI", func(t *testing.T) {
		for _, m := range draftFixtureModels {
			if m.model != "TPE-3102WS" || m.firmware != "v1.00.16" {
				continue
			}
			conn, f := newFirmwareFixtureFor(t, profileForFixture(t, m), m.overrides(t), "t8")
			req := switches.Mutation{Resource: "interface", Action: "update", Interface: &base}
			if _, err := conn.Mutate(t.Context(), req, true); !errors.Is(err, switches.ErrUnsupported) ||
				conn.InterfaceDescRead != nil || conn.LogicalDescEdit != nil || f.count() != 0 {
				t.Fatalf("TPE inherited logical descriptions: %v, writes=%d", err, f.count())
			}
			return
		}
		t.Fatal("missing TPE-3102WS stock fixture")
	})
}

func TestPortIsolationWrite(t *testing.T) {
	conn, f := newFirmwareFixture(t)
	isolate := true
	intent := &switches.InterfaceIntent{Port: "4", Isolated: &isolate}
	request := switches.Mutation{Resource: "interface", Action: "update", Interface: intent}
	for i, apply := range []bool{false, true} {
		result, err := conn.Mutate(t.Context(), request, apply)
		if err != nil || !result.Changed || f.count() != i {
			t.Fatalf("isolation apply=%t: %+v, %v, writes=%d", apply, result, err, f.count())
		}
	}
	intent.Port = "8"
	if _, err := conn.Mutate(t.Context(), request, true); !errors.Is(err, switches.ErrConflict) || f.count() != 1 {
		t.Fatalf("isolation changed uplink: %v, writes=%d", err, f.count())
	}
}

func TestWritePortPolicies(t *testing.T) {
	conn, f := newFirmwareFixture(t)
	rate, cos := 32, 5
	requests := []switches.Mutation{
		{Resource: "storm_control", Action: "update", StormControl: &switches.StormControlIntent{Port: "4", BroadcastKbps: &rate}},
		{Resource: "qos_ports", Action: "update", PortQoS: &switches.PortQoSIntent{Port: "4", COS: &cos}},
	}
	for i, request := range requests {
		if result, err := conn.Mutate(t.Context(), request, false); err != nil || !result.Changed || f.count() != i {
			t.Fatalf("preview %s: %+v, %v, writes=%d", request.Resource, result, err, f.count())
		}
		if result, err := conn.Mutate(t.Context(), request, true); err != nil || !result.Changed || f.count() != i+1 {
			t.Fatalf("apply %s: %+v, %v, writes=%d", request.Resource, result, err, f.count())
		}
		if result, err := conn.Mutate(t.Context(), request, true); err != nil || result.Changed || f.count() != i+1 {
			t.Fatalf("repeat %s: %+v, %v, writes=%d", request.Resource, result, err, f.count())
		}
	}
}

func TestPortPolicyProtectsPortsAndReportsUnverifiedWrites(t *testing.T) {
	conn, f := newFirmwareFixture(t)
	rate := 32
	intent := &switches.StormControlIntent{BroadcastKbps: &rate}
	req := switches.Mutation{Resource: "storm_control", Action: "update", StormControl: intent}
	for _, port := range []string{"2", "8"} {
		intent.Port = port
		for _, apply := range []bool{false, true} {
			if _, err := conn.Mutate(t.Context(), req, apply); !errors.Is(err, switches.ErrConflict) || f.count() != 0 {
				t.Fatalf("unsafe storm control for port %s, apply=%t: %v, writes=%d", port, apply, err, f.count())
			}
		}
	}
	intent.Port = f.port
	f.mu.Lock()
	f.ignorePatch = true
	f.mu.Unlock()
	if _, err := conn.Mutate(t.Context(), req, true); !errors.Is(err, switches.ErrApplyUncertain) || f.count() != 1 {
		t.Fatalf("unverified storm control: %v, writes=%d", err, f.count())
	}
}

func TestPortPolicyRechecksLinkBeforeWrite(t *testing.T) {
	conn, f := newFirmwareFixture(t)
	f.mu.Lock()
	f.linkDuringRecheck = true
	f.mu.Unlock()
	cos := 3
	req := switches.Mutation{Resource: "qos_ports", Action: "update", PortQoS: &switches.PortQoSIntent{Port: "4", COS: &cos}}
	if _, err := conn.Mutate(t.Context(), req, true); !errors.Is(err, switches.ErrConflict) || f.count() != 0 {
		t.Fatalf("QoS wrote after link came up: %v, writes=%d", err, f.count())
	}
}

func TestQoSTrustUpdatePreservesCOS(t *testing.T) {
	conn, f := newFirmwareFixture(t)
	f.mu.Lock()
	f.policies["/api/system/settings/qos/ports"][3]["cosValue"] = float64(4)
	f.allowQoSTrustChange = true
	f.mu.Unlock()
	intent := &switches.PortQoSIntent{Port: "4", Trust: new(false)}
	req := switches.Mutation{Resource: "qos_ports", Action: "update", PortQoS: intent}
	result, err := conn.Mutate(t.Context(), req, true)
	if err != nil || !result.Changed || result.After != (switches.PortQoS{Port: "4", COS: 4}) || f.count() != 1 {
		t.Fatalf("QoS trust update: %+v, %v, writes=%d", result, err, f.count())
	}
}

func TestQoSReportsUnverifiedChangeToPhysicalPortTable(t *testing.T) {
	conn, f := newFirmwareFixture(t)
	f.mu.Lock()
	f.changePriorityOnQoS = true
	f.mu.Unlock()
	cos := 3
	req := switches.Mutation{Resource: "qos_ports", Action: "update", PortQoS: &switches.PortQoSIntent{Port: "4", COS: &cos}}
	if _, err := conn.Mutate(t.Context(), req, true); !errors.Is(err, switches.ErrApplyUncertain) || f.count() != 1 {
		t.Fatalf("QoS accepted an unverified physical port change: %v, writes=%d", err, f.count())
	}
}

func TestLAGReadSeparatesConfiguredAndActiveMembers(t *testing.T) {
	conn, f := newFirmwareFixture(t)
	f.mu.Lock()
	f.lagFixture = true
	f.mu.Unlock()
	if conn.LAG == nil {
		t.Fatal("exact stock profile does not expose LAGs")
	}
	groups, err := conn.LAG.LinkAggregation(t.Context())
	if err != nil || len(groups) != 2 || groups[0].ID != "t1" || groups[0].Mode != "lacp" ||
		groups[0].ChannelGroup != 1 || groups[0].LACPRole != switches.LACPRoleActive || groups[1].LACPRole != "" ||
		!slices.Equal(groups[0].Members, []string{"1", "2"}) || !slices.Equal(groups[0].ActiveMembers, []string{"2"}) ||
		groups[1].ActiveMembers == nil || len(groups[1].ActiveMembers) != 0 {
		t.Fatalf("invalid aggregation read: %+v, %v", groups, err)
	}
	inventory, err := conn.Inventory.Inventory(t.Context())
	if err != nil || len(inventory.LAGs) != 2 || inventory.LAGs[0].ActiveMembers == nil ||
		!slices.Equal(*inventory.LAGs[0].ActiveMembers, []string{"2"}) {
		t.Fatalf("inconsistent aggregate inventory: %+v, %v", inventory.LAGs, err)
	}
}

func TestJumboFrameRead(t *testing.T) {
	conn, _ := newFirmwareFixture(t)
	if conn.JumboFrames == nil {
		t.Fatal("exact stock profile does not expose the switch-wide frame limit")
	}
	config, err := conn.JumboFrames.JumboFrames(t.Context())
	if err != nil || config.FrameSizeBytes != 9216 {
		t.Fatalf("unexpected jumbo configuration: %+v, %v", config, err)
	}
}

func TestDraftExtendedFormAndVTPGuards(t *testing.T) {
	m := draftFixtureModels[6]
	intent := "changed"
	req := switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "12", Description: &intent}}
	for name, want := range map[string]string{
		"GVRP enabled": "GVRP must be confirmed disabled", "VTP enabled": "trunking protocol must be confirmed disabled",
		"missing extended field": "BPDU", "layout changed": "unqualified TRENDnet port layout",
	} {
		t.Run(name, func(t *testing.T) {
			conn, f := newFirmwareFixtureFor(t, profileForFixture(t, m), m.overrides(t), "12")
			if conn.InterfaceWrite == nil {
				t.Fatal("stock draft write service is unavailable")
			}
			f.mu.Lock()
			f.gvrpEnabled = name == "GVRP enabled"
			f.vtpEnabled = name == "VTP enabled"
			f.omitExtended = name == "missing extended field"
			f.layoutChanged = name == "layout changed"
			f.mu.Unlock()
			_, err := conn.Mutate(t.Context(), req, true)
			if err == nil || !strings.Contains(err.Error(), want) || f.count() != 0 {
				t.Fatalf("unsafe draft write: %v, writes=%d", err, f.count())
			}
		})
	}
}

func TestDraftRejectsUnrelatedMembershipDivergence(t *testing.T) {
	m := draftFixtureModels[0]
	conn, f := newFirmwareFixtureFor(t, profileForFixture(t, m), m.overrides(t), "4")
	f.mu.Lock()
	f.divergenceOnWrite = true
	f.mu.Unlock()
	name := "EmptyVLAN"
	req := switches.Mutation{Resource: "vlan", Action: "create", VLAN: &switches.VLANIntent{ID: 300, Name: &name}}
	if _, err := conn.Mutate(t.Context(), req, true); !errors.Is(err, switches.ErrApplyUncertain) || f.count() != 1 {
		t.Fatalf("unrelated membership divergence: %v, writes=%d", err, f.count())
	}
}

func checkWriteRoundTrip(t *testing.T, conn *switches.Connection, f *firmwareFixture) {
	t.Helper()
	name, members := "LabTest", []string{f.port}
	create := switches.Mutation{Resource: "vlan", Action: "create", VLAN: &switches.VLANIntent{ID: 300, Name: &name, Untagged: &members}}
	rename := "LabRename"
	update := switches.Mutation{Resource: "vlan", Action: "update", VLAN: &switches.VLANIntent{ID: 300, Name: &rename}}
	pvid, description, enabled, frames := 300, "Lab port", false, "untagged-only"
	edit := switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{
		Port: f.port, Description: &description, Enabled: &enabled, PVID: &pvid, Admission: &frames,
	}}
	remove := switches.Mutation{Resource: "vlan", Action: "delete", VLAN: &switches.VLANIntent{ID: 300}}
	for _, tc := range []struct {
		req            switches.Mutation
		apply, changed bool
		writes         int
	}{
		{create, false, true, 0},
		{create, true, true, 2},
		{update, true, true, 3},
		{update, true, false, 3},
		{edit, false, true, 3},
		{edit, true, true, 5},
	} {
		result, err := conn.Mutate(t.Context(), tc.req, tc.apply)
		if err != nil || result.Changed != tc.changed || f.count() != tc.writes {
			t.Fatalf("%s %s: %+v, %v, writes=%d; want %d", tc.req.Resource, tc.req.Action, result, err, f.count(), tc.writes)
		}
	}
	if _, err := conn.Mutate(t.Context(), remove, true); !errors.Is(err, switches.ErrConflict) || f.count() != 5 {
		t.Fatalf("removed an in-use PVID: %v, writes=%d", err, f.count())
	}
	pvid = 1
	if _, err := conn.Mutate(t.Context(), edit, true); err != nil {
		t.Fatal(err)
	}
	if result, err := conn.Mutate(t.Context(), remove, true); err != nil || result.After != nil || f.count() != 7 {
		t.Fatalf("delete = %+v, %v; writes=%d", result, err, f.count())
	}
}

func TestFirmwareWriteProtectionAndUncertain(t *testing.T) {
	conn, f := newFirmwareFixture(t)
	f.mu.Lock()
	f.lagFixture = true
	f.mu.Unlock()
	enabled := false
	for _, id := range []string{"2", "8", "t1"} {
		request := switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: id, Enabled: &enabled}}
		if _, err := conn.Mutate(t.Context(), request, true); err == nil || f.count() != 0 {
			t.Fatalf("protected or invalid port %s was written: %v", id, err)
		}
	}
	f.mu.Lock()
	f.lagFixture = false
	f.ignorePatch = true
	f.mu.Unlock()
	request := switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "4", Enabled: &enabled}}
	if _, err := conn.Mutate(t.Context(), request, true); !errors.Is(err, switches.ErrApplyUncertain) || f.count() != 1 {
		t.Fatalf("unverified port write was not reported as uncertain: %v, writes=%d", err, f.count())
	}
}

func TestFirmwareForcesOnlyManagementUplinkDescription(t *testing.T) {
	conn, f := newFirmwareFixture(t)
	f.mu.Lock()
	f.port = "8"
	f.mu.Unlock()
	for _, input := range []string{
		`{"port":"8","description":"Core"}`,
		`{"port":"8","description":"Core","enabled":false,"force":true}`,
		`{"port":"4","description":"Core","force":true}`,
	} {
		var intent switches.InterfaceIntent
		if err := json.Unmarshal([]byte(input), &intent); err != nil {
			t.Fatal(err)
		}
		request := switches.Mutation{Resource: "interface", Action: "update", Interface: &intent}
		if _, err := conn.Mutate(t.Context(), request, true); err == nil || f.count() != 0 {
			t.Fatalf("unsafe apply %s: %v, writes=%d", input, err, f.count())
		}
	}
	var intent switches.InterfaceIntent
	if err := json.Unmarshal([]byte(`{"port":"8","description":"Core","force":true}`), &intent); err != nil {
		t.Fatal(err)
	}
	request := switches.Mutation{Resource: "interface", Action: "update", Interface: &intent}
	f.mu.Lock()
	f.aggregateUplink = true
	f.mu.Unlock()
	if _, err := conn.Mutate(t.Context(), request, true); !errors.Is(err, switches.ErrConflict) || f.count() != 0 {
		t.Fatalf("forced write on an aggregated uplink: %v, writes=%d", err, f.count())
	}
	f.mu.Lock()
	f.aggregateUplink = false
	f.mu.Unlock()
	intent.ExpectedDescription = new("stale")
	if _, err := conn.Mutate(t.Context(), request, true); !errors.Is(err, switches.ErrConflict) || f.count() != 0 {
		t.Fatalf("forced write with a stale description: %v, writes=%d", err, f.count())
	}
	intent.ExpectedDescription = nil
	if result, err := conn.Mutate(t.Context(), request, false); err != nil || !result.Changed || f.count() != 0 {
		t.Fatalf("force preview: %+v, %v, writes=%d", result, err, f.count())
	}
	result, err := conn.Mutate(t.Context(), request, true)
	after, ok := result.After.(switches.Interface)
	if err != nil || !ok || f.count() != 1 || *after.Description != "Core" || !*after.Enabled {
		t.Fatalf("forced apply: %+v, %v, writes=%d", result, err, f.count())
	}
}

func TestFirmwareVLANCreateReportsPartialApply(t *testing.T) {
	conn, f := newFirmwareFixture(t)
	f.mu.Lock()
	f.ignoreMembership = true
	f.mu.Unlock()
	name, members := "Lab", []string{"4"}
	request := switches.Mutation{Resource: "vlan", Action: "create", VLAN: &switches.VLANIntent{
		ID: 300, Name: &name, Tagged: &members,
	}}
	if _, err := conn.Mutate(t.Context(), request, true); !errors.Is(err, switches.ErrApplyUncertain) || f.count() != 2 {
		t.Fatalf("unverified second step did not return uncertain: %v, writes=%d", err, f.count())
	}
	vlans, err := conn.VLAN.VLANs(t.Context())
	if err != nil || len(vlans) != 3 || vlans[2].ID != 300 || len(vlans[2].Tagged) != 0 {
		t.Fatalf("partial state not visible in inventory: %v, %v", vlans, err)
	}
}

func TestFirmwareAllowsPortThatBecomesActiveDuringApply(t *testing.T) {
	conn, f := newFirmwareFixture(t)
	f.mu.Lock()
	f.linkDuringRecheck = true
	f.mu.Unlock()
	enabled := false
	request := switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "4", Enabled: &enabled}}
	if _, err := conn.Mutate(t.Context(), request, true); err != nil || f.count() != 1 {
		t.Fatalf("port that came up during recheck was not updated: %v, writes=%d", err, f.count())
	}
}

func TestFirmwareSerializesAppliesByDeviceMAC(t *testing.T) {
	conn, f := newFirmwareFixture(t)
	lock, err := lockApply(fixtureDeviceMAC(0x10))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	enabled := false
	request := switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "4", Enabled: &enabled}}
	if _, err := conn.Mutate(t.Context(), request, true); !errors.Is(err, switches.ErrConflict) || f.count() != 0 {
		t.Fatalf("apply ran despite existing device lock: %v, writes=%d", err, f.count())
	}
}

func TestFirmwareRequiresExplicitManagementUplink(t *testing.T) {
	conn, f := newFirmwareFixture(t)
	f.mu.Lock()
	f.omitUplink = true
	f.mu.Unlock()
	enabled := false
	request := switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "4", Enabled: &enabled}}
	if _, err := conn.Mutate(t.Context(), request, true); err == nil || f.count() != 0 {
		t.Fatalf("apply proceeded without management uplink data: %v, writes=%d", err, f.count())
	}
}

func TestFirmwareRejectsDisagreeingPortMembership(t *testing.T) {
	conn, f := newFirmwareFixture(t)
	f.mu.Lock()
	f.badMembership = true
	f.mu.Unlock()
	description := "Lab"
	request := switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "4", Description: &description}}
	if _, err := conn.Mutate(t.Context(), request, true); !errors.Is(err, switches.ErrConflict) || f.count() != 0 {
		t.Fatalf("port form replayed conflicting VLAN data: %v, writes=%d", err, f.count())
	}
}

type firmwareFixture struct {
	mu                    sync.Mutex
	target                string
	port                  string
	vlans                 map[int]map[string]any
	vlanStatus            map[int]string
	portChanges           map[string]any
	writes                int
	applyLayer2Write      func(method, path string, row map[string]any) bool
	ignorePatch           bool
	ignoreMembership      bool
	linkDuringRecheck     bool
	protectionReads       int
	omitUplink            bool
	aggregateUplink       bool
	badMembership         bool
	divergenceOnWrite     bool
	gvrpEnabled           bool
	vtpEnabled            bool
	omitExtended          bool
	layoutChanged         bool
	lldp                  map[string]any
	policies              map[string][]map[string]any
	lagFixture            bool
	changePriorityOnQoS   bool
	allowQoSTrustChange   bool
	logicalUplink         bool
	logicalOccupied       bool
	logicalLagDivergence  bool
	logicalPortDivergence bool
	serialChanged         bool
}

func newFirmwareFixture(t *testing.T) (*switches.Connection, *firmwareFixture) {
	t.Helper()
	return newFirmwareFixtureFor(t, profiles[0], map[string]string{"/api/system/status": deviceInfo}, "4")
}

func newFirmwareFixtureFor(t *testing.T, p profile, overrides map[string]string, targetPort string) (*switches.Connection, *firmwareFixture) {
	t.Helper()
	if overrides == nil {
		overrides = make(map[string]string)
	}
	logicalTarget := strings.HasPrefix(targetPort, "t")
	f := &firmwareFixture{
		port: targetPort,
		vlans: map[int]map[string]any{
			1:  {"vlanID": 1, "vlanName": "Default", "tagged_ports": "", "untagged_ports": fmt.Sprintf("1-%d", p.physicalPorts), "forbidden_ports": "", "advertise_state": true},
			50: {"vlanID": 50, "vlanName": "Uplink", "tagged_ports": "", "untagged_ports": "2", "forbidden_ports": "", "advertise_state": true},
		},
		portChanges: make(map[string]any),
		lldp:        map[string]any{"enable": true, "transmitInterval": 30, "holdtime": 4, "reinitDelay": 2, "transmitDelay": 2},
		policies:    map[string][]map[string]any{},
	}
	for i := 1; i <= p.physicalPorts; i++ {
		f.policies["/api/ports/stormcontrol"] = append(f.policies["/api/ports/stormcontrol"], map[string]any{
			"portNo": float64(i), "broadcast": float64(0), "unknownMulticast": float64(16), "unknownUnicast": float64(0),
		})
		f.policies["/api/system/settings/qos/ports"] = append(f.policies["/api/system/settings/qos/ports"], map[string]any{
			"portID": float64(i), "cosValue": float64(0), "trustEnable": true,
		})
	}
	bundle := p.writeBundle
	overrides["/"] = strings.Replace(loginPage, "</html>", `<script src="`+bundle.path+`"></script></html>`, 1)
	if p.draft {
		if p.protocol != "" && !strings.Contains(overrides["/api/system/status"], `"protocolVersion"`) {
			overrides["/api/system/status"] = strings.Replace(overrides["/api/system/status"], `"modelName":`, fmt.Sprintf(`"protocolVersion":%q,"modelName":`, p.protocol), 1)
		}
	} else {
		overrides["/api/system/status"] = strings.Replace(deviceInfo, `"modelName":`, fmt.Sprintf(`"macAddr":%q,"serialNo":"FIXTURE-SERIAL","modelName":`, fixtureDeviceMAC(0x10)), 1)
	}
	if logicalTarget {
		f.portChanges["description"] = "Unassigned"
		f.vlans[1]["untagged_ports"] = fmt.Sprintf("1-%d,t8", p.physicalPorts)
		f.vlans[50]["tagged_ports"] = "t8"
	}
	target, _ := newFixture(t, overrides, func(w http.ResponseWriter, r *http.Request) bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		var reply string
		switch r.Method + " " + r.URL.Path {
		case "GET " + bundle.path:
			_, _ = io.WriteString(w, fixtureBundle)
			return true
		case "GET /api/system/status":
			if !f.serialChanged {
				return false
			}
			reply = strings.Replace(overrides[r.URL.Path], `"FIXTURE-SERIAL"`, `"DIFFERENT-SERIAL"`, 1)
		case "GET /api/lldp":
			data, err := json.Marshal(f.lldp)
			if err != nil {
				t.Error(err)
			}
			reply = `{"restful_res":{"errCode":0,"lldpGlobalConfs":` + string(data) + `}}`
		case "GET /api/system/settings/jumboframe":
			reply = `{"restful_res":{"errCode":0,"jumboFrameConfs":{"frameSize":9216}}}`
		case "PATCH /api/lldp":
			f.writes++
			var config map[string]any
			if err := json.NewDecoder(r.Body).Decode(&config); err != nil || len(config) != len(f.lldp) {
				t.Error("invalid LLDP write payload")
			}
			for _, key := range []string{"reinitDelay", "transmitDelay"} {
				if fmt.Sprint(config[key]) != fmt.Sprint(f.lldp[key]) {
					t.Errorf("unexpected change to LLDP %s", key)
				}
			}
			if !f.ignorePatch {
				f.lldp = config
			}
			reply = `{"restful_res":{"errCode":0}}`
		case "GET /api/ports/stormcontrol":
			reply = tableReply(t, "stormCtrlConfs", f.policies[r.URL.Path])
		case "GET /api/system/settings/qos/ports":
			reply = tableReply(t, "qosPortConfs", f.policies[r.URL.Path])
		case "PATCH /api/ports/stormcontrol", "PATCH /api/system/settings/qos/ports":
			f.writes++
			var rows []map[string]any
			if err := json.NewDecoder(r.Body).Decode(&rows); err != nil || len(rows) != 1 || rows[0]["portNo"] != float64(4) {
				t.Error("invalid port policy write")
				http.Error(w, "invalid body", http.StatusBadRequest)
				return true
			}
			row := rows[0]
			if r.URL.Path == "/api/system/settings/qos/ports" {
				if len(row) != 3 || (!f.allowQoSTrustChange && row["trustEnable"] != true) {
					t.Error("QoS patch did not preserve trust")
				}
				row["portID"] = row["portNo"]
				delete(row, "portNo")
				if f.changePriorityOnQoS {
					f.portChanges["802_1p"] = row["cosValue"]
				}
			} else if len(row) != 4 || row["unknownMulticast"] != float64(16) || row["unknownUnicast"] != float64(0) {
				t.Error("storm control patch did not preserve unrelated classes")
			}
			if !f.ignorePatch {
				f.policies[r.URL.Path][3] = row
			}
			reply = `{"restful_res":{"errCode":0}}`
		case "GET /api/ports/portprofile":
			if !f.layoutChanged {
				return false
			}
			reply = `{"restful_res":{"errCode":0,"portProfile":[]}}`
		case "GET /api/customize_vlan", "GET /api/vlans/advanced":
			rows := make([]map[string]any, 0, len(f.vlans))
			for id, row := range f.vlans {
				if r.URL.Path == "/api/vlans/advanced" {
					status := f.vlanStatus[id]
					if status == "" {
						status = "Static"
					}
					row = map[string]any{"vlanID": row["vlanID"], "vlanStatus": status}
				}
				rows = append(rows, row)
			}
			sort.Slice(rows, func(i, j int) bool { return rows[i]["vlanID"].(int) < rows[j]["vlanID"].(int) })
			key := "vlanConfs"
			if r.URL.Path == "/api/vlans/advanced" {
				key = "vlanAdvancedConfs"
			}
			reply = tableReply(t, key, rows)
		case "GET /api/ports":
			reply = portReplyWithCount(t, p.physicalPorts, func(rows []map[string]any) []map[string]any {
				for _, row := range rows {
					portID := row["portID"].(string)
					for _, role := range []string{"tagged", "untagged"} {
						var ids []int
						for id, vlan := range f.vlans {
							ports, _ := p.vlanMembers(vlan[role+"_ports"].(string), p.portSet())
							if slices.Contains(ports, portID) {
								ids = append(ids, id)
							}
						}
						slices.Sort(ids)
						list := make([]string, 0, len(ids))
						for _, id := range ids {
							list = append(list, strconv.Itoa(id))
						}
						row[role+"_vlans"] = strings.Join(list, ",")
					}
					if portID == "2" && f.divergenceOnWrite && f.writes != 0 {
						row["untagged_vlans"] = ""
					}
					if portID == f.port {
						row["eapPassthrough"] = true
						if p.extendedPortForm && !f.omitExtended {
							row["bpduForward"] = false
						}
						row["linkSpeedConf"] = "1G"
						row["802_1p"] = 5
						if logicalTarget {
							maps.Copy(row, map[string]any{
								"flowControl": false, "ingressFilter": true, "isolation": false,
								"mtu": 1522, "portSecMaxCount": 0,
							})
						}
						for k, v := range f.portChanges {
							row[k] = v
						}
						if f.linkDuringRecheck && f.protectionReads > 1 {
							row["linkSpeed"] = "1G"
						}
						if f.badMembership {
							row["untagged_vlans"] = ""
						}
					}
				}
				return rows
			})
		case "GET /api/system/settings/mgmtinterface":
			reply = `{"restful_res":{"errCode":0,"mgmtInterface":{"vlanID":1,"uplinkPort":"8"}}}`
			if f.logicalUplink {
				reply = strings.Replace(reply, `"8"`, `"t8"`, 1)
			}
			if f.omitUplink {
				reply = `{"restful_res":{"errCode":0,"mgmtInterface":{"vlanID":1}}}`
			}
		case "GET /api/system/settings/network":
			reply = `{"restful_res":{"errCode":0,"networkConfs":[]}}`
		case "GET /api/system/settings/network/ipv6":
			reply = `{"restful_res":{"errCode":0,"networkIntfIPv6":[]}}`
		case "GET /api/system/settings/mgmtinterface/ipv6/advanced":
			reply = `{"restful_res":{"errCode":0,"mgmtIntfIPv6":{"mgmtIPv6Addr":[{"vlanID":1}]}}}`
		case "GET /api/voicevlan":
			reply = `{"restful_res":{"errCode":0,"voiceVlanConfs":{"voiceVlanState":"Disabled","voiceVlanID":0}}}`
		case "GET /api/lag":
			f.protectionReads++
			groups := make([]string, 0, 8)
			for i := 1; i <= 8; i++ {
				mode, members, active := 0, "", ""
				if f.lagFixture && i == 1 {
					mode, members, active = 2, "1-2", "2"
				}
				if f.lagFixture && i == 2 {
					mode, members = 1, "3-4"
				}
				if f.aggregateUplink && i == 1 {
					mode, members, active = 2, "7-8", "8"
				}
				if i == 8 && (f.logicalOccupied || f.logicalLagDivergence && f.writes != 0) {
					mode, members = 2, "5-6"
				}
				groups = append(groups, fmt.Sprintf(`{"lagID":%d,"mode":%d,"memberPorts":%q,"activePorts":%q}`, i, mode, members, active))
			}
			reply = `{"restful_res":{"errCode":0,"lagConfs":{"portTrunkings":[` + strings.Join(groups, ",") + `]}}}`
		case "GET /api/vlans/vtp":
			reply = fmt.Sprintf(`{"restful_res":{"errCode":0,"vtpConfs":{"vtpState":%t}}}`, f.vtpEnabled)
		case "GET /api/gvrp":
			reply = fmt.Sprintf(`{"restful_res":{"errCode":0,"gvrpConfs":{"gvrpState":%t}}}`, f.gvrpEnabled)
		case "POST /api/customize_vlan", "PATCH /api/customize_vlan", "POST /api/delete_vlans", "PATCH /api/ports":
			f.writes++
			var rows []map[string]any
			if err := json.NewDecoder(r.Body).Decode(&rows); err != nil || len(rows) != 1 {
				t.Errorf("invalid native write payload")
				http.Error(w, "invalid body", http.StatusBadRequest)
				return true
			}
			row := rows[0]
			reply = `{"restful_res":{"errCode":0}}`
			if f.applyLayer2Write != nil && !f.applyLayer2Write(r.Method, r.URL.Path, row) {
				break // Acknowledged without changing the fixture state.
			}
			switch r.URL.Path {
			case "/api/ports":
				if logicalTarget {
					description, ok := row["description"].(string)
					want := map[string]any{
						"portID": "t8", "description": description, "enable": true,
						"linkSpeed": "1G", "linkSpeedConf": "1G", "flowControl": false,
						"pvid": float64(1), "ingressFilter": true, "acceptFrameType": "acceptAll",
						"isolation": false, "802_1p": float64(5), "mtu": float64(1522),
						"tagged_vlans": "50", "untagged_vlans": "1",
					}
					if !ok || !reflect.DeepEqual(row, want) {
						t.Errorf("logical port form did not preserve the stock fields: %+v", row)
					}
					if !f.ignorePatch {
						f.portChanges["description"] = description
					}
					if f.logicalPortDivergence {
						f.portChanges["flowControl"] = true
					}
					break
				}
				if _, ok := row["isolation"]; ok && len(row) == 2 && row["portID"] == f.port {
					if !f.ignorePatch {
						f.portChanges["isolation"] = row["isolation"]
					}
					break
				}
				ingress := true
				if configured, ok := f.portChanges["ingressFilter"].(bool); ok {
					ingress = configured
				}
				if row["portID"] != f.port || row["ingressFilter"] != ingress {
					t.Error("native port patch targeted the wrong port or changed the ingress setting")
				}
				want := []string{"acceptFrameType", "ingressFilter", "portID", "pvid"}
				if _, admin := row["enable"]; admin {
					want = append(want, "802_1p", "description", "enable", "flowControl", "isolation",
						"linkSpeed", "linkSpeedConf", "mtu", "portSecMaxCount", "tagged_vlans", "untagged_vlans")
					if p.extendedPortForm {
						want = append(want, "bpduForward", "eapPassthrough")
						if row["bpduForward"] != false || row["eapPassthrough"] != true {
							t.Error("physical port form did not preserve BPDU or EAP settings")
						}
					}
					if row["linkSpeed"] != "1G" || row["linkSpeedConf"] != "1G" || row["802_1p"] != float64(5) {
						t.Error("physical port form did not preserve configured speed or priority")
					}
					if pvid, ok := f.portChanges["pvid"]; ok && row["pvid"] != pvid {
						t.Error("physical port form changed the PVID")
					}
					if admission, ok := f.portChanges["acceptFrameType"]; ok && row["acceptFrameType"] != admission {
						t.Error("physical port form changed frame admission")
					}
				}
				if len(row) != len(want) {
					t.Error("native port patch included unexpected fields")
				}
				for _, key := range want {
					if _, ok := row[key]; !ok {
						t.Errorf("native port patch omitted %s", key)
					}
				}
				if !f.ignorePatch {
					for name, value := range row {
						switch name {
						case "portID", "linkSpeed", "tagged_vlans", "untagged_vlans":
							continue
						}
						f.portChanges[name] = value
					}
				}
			default:
				id, ok := row["vlanID"].(float64)
				existingEdit := r.Method == http.MethodPatch && f.vlans[int(id)] != nil
				if !ok || id != 300 && !existingEdit {
					t.Error("native VLAN request targeted the wrong VLAN")
				}
				if r.URL.Path == "/api/delete_vlans" {
					delete(f.vlans, int(id))
				} else {
					if r.Method == "POST" && (row["untagged_ports"] != "" || row["tagged_ports"] != "") {
						t.Error("native VLAN create should use the empty membership form")
					}
					row["vlanID"] = int(id)
					if r.Method != http.MethodPatch || !f.ignoreMembership {
						f.vlans[int(id)] = row
					}
				}
			}
		default:
			return false
		}
		if r.Header.Get("Authorization") != "Bearer fixture-token" {
			t.Error("native management request did not use the vetted session")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return true
		}
		io.WriteString(w, reply)
		return true
	})
	f.target = target
	conn, err := connect(t.Context(), target, true, credentials(t), []profile{withFixtureWriteDigest(p)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	return conn, f
}

func (f *firmwareFixture) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.writes
}
