package netgearhtml

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
)

func TestGS324TScopedVLANAndPortViewsShareNativeTables(t *testing.T) {
	base := isolatedCapabilityFixture("ChangeSet")
	var pvidReads, filterPosts, vlanReads, statusReads atomic.Int32
	var changed atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case pvidPath:
			pvidReads.Add(1)
			mirrorGuardFixture(w, r, false, false, false)
		case pvidPath + "/a1":
			filterPosts.Add(1)
			if r.Method != http.MethodPost || r.FormValue("submit_flag") != "1" {
				t.Error("expected read-only PVID table filter")
			}
			mirrorGuardFixture(w, r, false, false, false)
		case vlanPath:
			vlanReads.Add(1)
			mirrorGuardFixture(w, r, false, false, false)
		case statusPath:
			statusReads.Add(1)
			description := "Rack uplink"
			if changed.Load() {
				description = "Reassigned"
			}
			changeSetPortStatusFixture(w, description)
		case sfpInfoPath:
			http.NotFound(w, r)
		default:
			base.serve(t, w, r)
		}
	}))
	t.Cleanup(server.Close)
	ctx := t.Context()
	conn, err := Connect(ctx, server.URL, true, func(bool) (string, string, error) {
		return "", "fixture-password", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)

	narrow := readsnapshot.Scope(ctx)
	if _, err := conn.PortVLAN.PortVLANs(narrow); err != nil {
		t.Fatal(err)
	}
	if statusReads.Load() != 0 || vlanReads.Load() != 0 {
		t.Fatal("PVID-only view unexpectedly fetched status or VLAN membership")
	}

	// Exercise the three typed readers used by the composed VLAN panel.
	op := readsnapshot.Scope(ctx)
	vlans, err := conn.VLAN.VLANs(op)
	if err != nil || len(vlans) != 2 || vlans[1].ID != 40 || len(vlans[1].Untagged) != 1 || vlans[1].Untagged[0] != "g20" {
		t.Fatalf("VLANs = %+v, %v", vlans, err)
	}
	ports, err := conn.PortVLAN.PortVLANs(op)
	if err != nil || len(ports) != 34 || ports[19].PVID != 40 {
		t.Fatalf("port VLANs = %+v, %v", ports, err)
	}
	status, err := conn.Status.PortStatus(op)
	if err != nil || len(status) != 26 || status[19].Description == nil || *status[19].Description != "Rack uplink" {
		t.Fatalf("port status = %+v, %v", status, err)
	}
	if got := [4]int32{pvidReads.Load() - 1, filterPosts.Load() - 1, vlanReads.Load(), statusReads.Load()}; got != [4]int32{1, 1, 1, 1} {
		t.Fatalf("PVID GET/filter POST, VLAN GET, status GET = %v, want [1 1 1 1]", got)
	}
	*status[19].Description = "caller-owned"
	*status[19].Enabled = false
	changed.Store(true)
	status, err = conn.Status.PortStatus(op)
	if err != nil || *status[19].Description != "Rack uplink" || !*status[19].Enabled {
		t.Fatalf("the shared status view changed: %+v, %v", status, err)
	}
	for _, fresh := range []struct {
		name   string
		bypass bool
	}{{"new operation", false}, {"bypass", true}} {
		sample := readsnapshot.Scope(ctx)
		if fresh.bypass {
			sample = readsnapshot.Bypass(op)
		}
		status, err = conn.Status.PortStatus(sample)
		if err != nil || *status[19].Description != "Reassigned" {
			t.Errorf("%s did not resample native status: %+v, %v", fresh.name, status, err)
		}
	}
}
