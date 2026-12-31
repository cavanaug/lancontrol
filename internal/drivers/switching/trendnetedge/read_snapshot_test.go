package trendnetedge

import (
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestEdgeSmartReadScopeInvalidatesUncertainPortWrite(t *testing.T) {
	f, target := newFixture(t, 5)
	conn := openFixture(t, target)
	ctx := readsnapshot.Scope(t.Context())
	if rows, err := conn.Status.PortStatus(ctx); err != nil || !*rows[4].Enabled {
		t.Fatalf("initial status = %+v, %v", rows, err)
	}
	f.mu.Lock()
	f.otherChange = true
	f.member20, f.vlan20 = "0000T", "video"
	f.mu.Unlock()
	_, err := conn.Mutate(ctx, switches.Mutation{
		Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "5", Enabled: new(false)},
	}, true)
	if !errors.Is(err, switches.ErrApplyUncertain) {
		t.Fatalf("mutation = %v, want uncertain collateral change", err)
	}
	if rows, err := conn.Status.PortStatus(ctx); err != nil || *rows[4].Enabled {
		t.Fatalf("post-attempt status = %+v, %v", rows, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.writes != 1 {
		t.Fatalf("native writes = %d, want 1", f.writes)
	}
}

func TestEdgeSmartReadScopeSharesQVLANAndPortScripts(t *testing.T) {
	for _, fallback := range []bool{false, true} {
		name := "inline trunks"
		if fallback {
			name = "fallback trunks"
		}
		t.Run(name, func(t *testing.T) { checkEdgeReadScope(t, fallback) })
	}
}

func checkEdgeReadScope(t *testing.T, fallback bool) {
	t.Helper()
	f, _ := newFixture(t, 5)
	f.mu.Lock()
	f.trunkFallback = fallback
	f.mu.Unlock()
	var mu sync.Mutex
	calls := map[string]int{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls[r.Method+" "+r.URL.Path]++
		mu.Unlock()
		f.serve(w, r)
	}))
	t.Cleanup(server.Close)
	conn := openFixture(t, server.URL)
	s := conn.Services
	counts := func() map[string]int {
		mu.Lock()
		defer mu.Unlock()
		result := maps.Clone(calls)
		clear(calls)
		return result
	}
	counts() // Exclude connection qualification.

	ctx := readsnapshot.Scope(t.Context())
	vlans, err := s.VLAN.VLANs(ctx)
	if err != nil || len(vlans) != 2 || vlans[1].Untagged[0] != "5" {
		t.Fatalf("VLANs = %+v, %v", vlans, err)
	}
	vlans[1].Untagged[0] = "changed by caller"
	pvids, err := s.PortVLAN.PortVLANs(ctx)
	if err != nil || pvids[4].PVID != 10 {
		t.Fatalf("port VLANs = %+v, %v", pvids, err)
	}
	if ip, err := s.ManagementIPv4Read.ManagementIPv4(ctx); err != nil || ip.Interface != "Vlan1" {
		t.Fatalf("management IPv4 = %+v, %v", ip, err)
	}
	if status, err := s.Status.PortStatus(ctx); err != nil || !*status[4].Enabled {
		t.Fatalf("port status = %+v, %v", status, err)
	}
	if _, err := s.LAG.LinkAggregation(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ConfiguredLAG.ConfiguredLAGs(ctx); err != nil {
		t.Fatal(err)
	}
	if vlans, err := s.VLAN.VLANs(ctx); err != nil || vlans[1].Untagged[0] != "5" {
		t.Fatalf("caller mutated cached VLANs: %+v, %v", vlans, err)
	}
	want := map[string]int{"GET /DS/QVLAN.js": 1, "GET /DS/Port.js": 1, "GET /DS/switch.js": 1}
	if fallback {
		want["GET /DS/Trunking.js"] = 1
	}
	if got := counts(); !reflect.DeepEqual(got, want) {
		t.Errorf("composed native reads = %v, want %v", got, want)
	}

	f.mu.Lock()
	f.admin = 0
	f.mu.Unlock()
	if status, err := s.Status.PortStatus(readsnapshot.Scope(t.Context())); err != nil || *status[4].Enabled {
		t.Fatalf("new operation missed native change: %+v, %v", status, err)
	}
	if got, want := counts(), (map[string]int{"GET /DS/Port.js": 1}); !reflect.DeepEqual(got, want) {
		t.Errorf("narrow native reads = %v, want %v", got, want)
	}
}
