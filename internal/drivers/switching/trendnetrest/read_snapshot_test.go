package trendnetrest

import (
	"errors"
	"maps"
	"reflect"
	"testing"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestRESTCableGuardReadsLiveLAGMembership(t *testing.T) {
	d, f := newTopologyFixture(t)
	ctx := readsnapshot.Scope(t.Context())
	if groups, err := d.LinkAggregation(ctx); err != nil || len(groups) != 0 {
		t.Fatalf("initial LAG membership = %+v, %v", groups, err)
	}
	f.mu.Lock()
	baseline := f.reads["GET /api/lag"]
	f.groups[0]["mode"], f.groups[0]["memberPorts"] = 1, "3-4"
	f.mu.Unlock()

	_, err := d.CableTest(ctx, "3")
	if groups, err := d.LinkAggregation(ctx); err != nil || len(groups) != 0 {
		t.Fatalf("guard changed the display snapshot: %+v, %v", groups, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	reads, starts := f.reads["GET /api/lag"]-baseline, f.reads["GET "+cableStartPath+"3"]
	if !errors.Is(err, switches.ErrConflict) || reads != 1 || starts != 0 {
		t.Fatalf("cable guard = %v; native LAG reads = %d, starts = %d; want conflict, 1 read, no starts", err, reads, starts)
	}
}

func TestRESTTopologyGuardsReadLiveLAGMembership(t *testing.T) {
	for _, protocol := range []string{"rstp", "mstp"} {
		t.Run(protocol, func(t *testing.T) {
			conn, f := newTopologyFixtureFor(t, draftFixtureModel{"TEG-3102WS", "v1.0R", "v1.00.16", 8, 10, "v3.01.347"})
			d := conn.Session.(*device)
			if protocol == "mstp" {
				advancedFixture(t, conn, map[string]string{cistPortsPath: fixtureCIST(t, d.profile.physicalPorts)})
				f.mu.Lock()
				f.stp["protocol"] = protocol
				settings := f.stp["globalStpSettings"].(map[string]any)
				settings["configurationName"], settings["configurationRev"] = "Lab", 7
				f.mu.Unlock()
			}
			ctx := readsnapshot.Scope(t.Context())
			if groups, err := d.LinkAggregation(ctx); err != nil || len(groups) != 0 {
				t.Fatalf("initial LAG membership = %+v, %v", groups, err)
			}
			f.mu.Lock()
			baseline := f.reads["GET /api/lag"]
			f.groups[0]["mode"], f.groups[0]["memberPorts"] = 1, "3-4"
			f.mu.Unlock()

			var err error
			if protocol == "rstp" {
				_, err = d.MutateRSTP(ctx, switches.RSTPIntent{Priority: new(4096)}, true)
			} else {
				_, err = d.MutateMSTPRegion(ctx, switches.MSTPRegionIntent{Revision: new(0)}, true)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			// The write-state protection read and the membership guard must
			// each query the device, rather than fall back to the display view.
			if reads := f.reads["GET /api/lag"] - baseline; !errors.Is(err, switches.ErrConflict) || reads != 2 || len(f.patches) != 0 {
				t.Fatalf("topology guard = %v; native LAG reads = %d, writes = %v; want conflict, 2 reads, no writes", err, reads, f.patches)
			}
		})
	}
}

func TestRESTReadScopeInvalidatesUncertainLACPWrite(t *testing.T) {
	d, f := newTopologyFixture(t)
	ctx := readsnapshot.Scope(t.Context())
	if cfg, err := d.LinkAggregationConfig(ctx); err != nil || cfg.LACP.SystemPriority != 32768 {
		t.Fatalf("initial LACP = %+v, %v", cfg, err)
	}
	f.mu.Lock()
	f.lacp["systemPriority"] = 4096
	f.discard = true
	f.mu.Unlock()
	_, err := d.MutateLACP(ctx, switches.LACPIntent{SystemPriority: new(0)}, true)
	if !errors.Is(err, switches.ErrApplyUncertain) {
		t.Fatalf("mutation = %v, want uncertain acknowledgement without change", err)
	}
	f.mu.Lock()
	clear(f.reads)
	f.mu.Unlock()
	if cfg, err := d.LinkAggregationConfig(ctx); err != nil || cfg.LACP.SystemPriority != 4096 {
		t.Fatalf("post-attempt LACP = %+v, %v", cfg, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if got, want := f.reads, (map[string]int{"GET /api/lag": 1}); !reflect.DeepEqual(got, want) || len(f.patches) != 1 {
		t.Fatalf("post-attempt reads = %v, want %v; total native writes = %v, want 1", got, want, f.patches)
	}
}

func TestRESTReadScopeInvalidatesSessionRenewal(t *testing.T) {
	d, f := newTopologyFixture(t)
	ctx := readsnapshot.Scope(t.Context())
	if rows, err := d.InterfaceDescriptions(ctx); err != nil || *rows[7].LinkUp {
		t.Fatalf("initial status = %+v, %v", rows, err)
	}
	f.mu.Lock()
	f.active = true
	f.mu.Unlock()
	if err := d.RenewSession(ctx, credentials(t)); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	clear(f.reads)
	f.mu.Unlock()
	if rows, err := d.InterfaceDescriptions(ctx); err != nil || !*rows[7].LinkUp {
		t.Fatalf("renewal retained old status: %+v, %v", rows, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if got, want := f.reads, (map[string]int{"GET /api/ports": 1}); !reflect.DeepEqual(got, want) {
		t.Fatalf("post-renewal reads = %v, want %v", got, want)
	}
}

func TestRESTReadScopeKeepsLAGMembershipWhenLACPMetadataIsMalformed(t *testing.T) {
	d, f := newTopologyFixture(t)
	f.mu.Lock()
	f.lacp["systemPriority"] = "malformed"
	f.groups[0]["mode"], f.groups[0]["memberPorts"] = 1, "3-4"
	clear(f.reads)
	f.mu.Unlock()
	ctx := readsnapshot.Scope(t.Context())
	if groups, err := d.LinkAggregation(ctx); err != nil || len(groups) != 1 {
		t.Fatalf("membership should remain readable: %+v, %v", groups, err)
	}
	if _, err := d.LinkAggregationConfig(ctx); err == nil {
		t.Fatal("configuration accepted malformed LACP metadata")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if got, want := f.reads, (map[string]int{"GET /api/lag": 1}); !reflect.DeepEqual(got, want) {
		t.Fatalf("native reads = %v, want %v", got, want)
	}
}

func TestRESTReadScopeSharesPortAndLAGTables(t *testing.T) {
	d, f := newTopologyFixture(t)
	counts := func() map[string]int {
		f.mu.Lock()
		defer f.mu.Unlock()
		calls := maps.Clone(f.reads)
		clear(f.reads)
		return calls
	}
	counts()
	f.mu.Lock()
	f.groups[0]["mode"] = 1
	f.groups[0]["memberPorts"] = "3-4"
	f.mu.Unlock()

	ctx := readsnapshot.Scope(t.Context())
	inventory, err := d.Inventory(ctx)
	if err != nil || len(inventory.Interfaces) != 10 || len(inventory.LAGs) != 1 {
		t.Fatalf("inventory = %+v, %v", inventory, err)
	}
	*inventory.Interfaces[7].LinkUp = true
	if rows, err := d.PortVLANs(ctx); err != nil || rows[7].PVID != 1 {
		t.Fatalf("port VLANs = %+v, %v", rows, err)
	}
	if rows, err := d.InterfaceDescriptions(ctx); err != nil || len(rows) != 18 || *rows[7].LinkUp {
		t.Fatalf("descriptions = %+v, %v", rows, err)
	}
	lags, err := d.LinkAggregation(ctx)
	if err != nil || len(lags) != 1 || lags[0].Members[0] != "3" {
		t.Fatalf("LAGs = %+v, %v", lags, err)
	}
	lags[0].Members[0] = "changed by caller"
	if cfg, err := d.LinkAggregationConfig(ctx); err != nil || cfg.Slots[0].Members[0] != "3" {
		t.Fatalf("LAG config = %+v, %v", cfg, err)
	}
	if _, err := d.AccessVLANs(ctx); err != nil {
		t.Fatalf("access VLANs: %v", err)
	}
	// Access classification still reads its protection dependencies fresh.
	if got, want := counts(), (map[string]int{
		"GET /api/ports": 1, "GET /api/lag": 2, "GET /api/customize_vlan": 1,
		"GET /api/system/status": 1, "GET /api/ports/portprofile": 1, "GET /api/vlans/advanced": 1, "GET /api/system/settings/mgmtinterface": 1,
		"GET /api/system/settings/network": 1, "GET /api/system/settings/network/ipv6": 1,
		"GET /api/system/settings/mgmtinterface/ipv6/advanced": 1, "GET /api/voicevlan": 1,
	}); !reflect.DeepEqual(got, want) {
		t.Errorf("composed native reads = %v, want %v", got, want)
	}

	f.mu.Lock()
	f.active = true
	f.mu.Unlock()
	if rows, err := d.InterfaceDescriptions(readsnapshot.Scope(t.Context())); err != nil || !*rows[7].LinkUp {
		t.Fatalf("new operation missed native link change: %+v, %v", rows, err)
	}
	if got, want := counts(), (map[string]int{"GET /api/ports": 1}); !reflect.DeepEqual(got, want) {
		t.Errorf("narrow native reads = %v, want %v", got, want)
	}
}
