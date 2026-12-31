package grandstream

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func handlerWithHook(f *gwnFixture, beforeSet func(cmd string)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/set.cgi" && beforeSet != nil {
			f.mu.Lock()
			beforeSet(r.URL.Query().Get("cmd"))
			f.mu.Unlock()
		}
		f.ServeHTTP(w, r)
	})
}

func connectChangeSetFixture(t *testing.T, f *gwnFixture) *switches.Connection {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	conn, err := Connect(t.Context(), srv.URL, true, fixtureCreds(f.user, f.pass))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	return conn
}

func TestChangeSetBindingAndConfigCopyWrites(t *testing.T) {
	t.Run("bound when MAC is present", func(t *testing.T) {
		f := newFixture()
		conn := connectChangeSetFixture(t, f)
		if conn.ChangeSet == nil {
			t.Fatal("expected ChangeSet service to be bound")
		}
		if _, ok := conn.ChangeSet.(changeset.GuardedService[switches.Mutation]); !ok {
			t.Fatal("expected ChangeSet service to implement GuardedService")
		}
		wantWrites := switches.CopyVLAN | switches.CopyPortPVID | switches.CopyPortDescription | switches.CopyPortAdmin
		if conn.ConfigCopyWrites != wantWrites {
			t.Fatalf("ConfigCopyWrites = %v, want %v", conn.ConfigCopyWrites, wantWrites)
		}
	})

	t.Run("unbound when MAC is missing", func(t *testing.T) {
		f := newFixture()
		f.mac = ""
		conn := connectChangeSetFixture(t, f)
		if conn.ChangeSet != nil {
			t.Fatal("expected ChangeSet service to remain nil without a device MAC")
		}
		if conn.ConfigCopyWrites != 0 {
			t.Fatalf("ConfigCopyWrites = %v, want 0", conn.ConfigCopyWrites)
		}
	})
}

func TestChangeSetMultiStepVLANAndInterfaceRoundTrip(t *testing.T) {
	f := newFixture()
	f.enableDot1QWithDefaultVLAN()
	conn := connectChangeSetFixture(t, f)
	ctx := t.Context()

	labName := "Lab"
	labTagged := []string{"8"}
	labUntagged := []string{"1", "2"}
	pvid30 := 30
	desc1 := "lab-host"
	desc2 := "lab-2"
	off := false
	on := true
	vlan1Remaining := []string{"3", "4", "5", "6", "7", "8", "9", "10"}

	ops := []changeset.Operation[switches.Mutation]{
		{
			Step: 1,
			Mutation: switches.Mutation{
				Resource: "vlan",
				Action:   "create",
				VLAN: &switches.VLANIntent{
					ID:       30,
					Name:     &labName,
					Tagged:   &labTagged,
					Untagged: &labUntagged,
				},
			},
		},
		{
			Step: 2,
			Mutation: switches.Mutation{
				Resource: "interface",
				Action:   "update",
				Interface: &switches.InterfaceIntent{
					Port:        "1",
					PVID:        &pvid30,
					Description: &desc1,
					Enabled:     &off,
				},
			},
		},
		{
			Step: 3,
			Mutation: switches.Mutation{
				Resource: "interface",
				Action:   "update",
				Interface: &switches.InterfaceIntent{
					Port:        "2",
					PVID:        &pvid30,
					Description: &desc2,
				},
			},
		},
		{
			Step: 4,
			Mutation: switches.Mutation{
				Resource: "vlan",
				Action:   "update",
				VLAN: &switches.VLANIntent{
					ID:       1,
					Untagged: &vlan1Remaining,
				},
			},
		},
		{
			Step: 5,
			Mutation: switches.Mutation{
				Resource: "interface",
				Action:   "update",
				Interface: &switches.InterfaceIntent{
					Port:        "2",
					Description: &desc2,
					Enabled:     &on,
				},
			},
		},
	}

	preview, err := conn.ChangeSet.PreviewChangeSet(ctx, ops)
	if err != nil {
		t.Fatalf("PreviewChangeSet: %v", err)
	}
	if f.writes != 0 {
		t.Fatalf("PreviewChangeSet issued %d writes, want 0", f.writes)
	}
	if len(preview.Steps) != len(ops) {
		t.Fatalf("preview steps = %d, want %d", len(preview.Steps), len(ops))
	}
	for i, wantStatus := range []string{"planned", "planned", "planned", "planned", "unchanged"} {
		if preview.Steps[i].Status != wantStatus {
			t.Fatalf("preview step %d status = %q, want %q", ops[i].Step, preview.Steps[i].Status, wantStatus)
		}
	}
	if preview.Steps[0].Before != nil {
		t.Fatalf("preview step 1 Before = %+v, want nil", preview.Steps[0].Before)
	}
	if got := preview.Steps[0].After.(switches.VLAN); got.ID != 30 || got.Name != "Lab" ||
		!slices.Equal(got.Tagged, []string{"8"}) || !slices.Equal(got.Untagged, []string{"1", "2"}) {
		t.Fatalf("preview step 1 After = %+v", got)
	}
	if got := preview.Steps[1].After.(switches.Interface); *got.PVID != 30 || *got.Description != "lab-host" || *got.Enabled || *got.LinkUp {
		t.Fatalf("preview step 2 After = %+v", got)
	}

	result, err := conn.ChangeSet.CommitChangeSet(ctx, ops, &preview)
	if err != nil {
		t.Fatalf("CommitChangeSet: %v", err)
	}
	if !result.Attempted {
		t.Fatal("expected result.Attempted to be true")
	}
	// Smallest delta: add_8021q_vlan(30) + set_port(1) + edit_8021q_pvid(1) +
	// set_port(2) + edit_8021q_pvid(2) + edit_8021q_vlan(1) = 6 native writes.
	if f.writes != 6 {
		t.Fatalf("CommitChangeSet issued %d writes, want 6", f.writes)
	}
	for i, wantStatus := range []string{"verified", "verified", "verified", "verified", "unchanged"} {
		if result.Steps[i].Status != wantStatus {
			t.Fatalf("commit step %d status = %q, want %q", ops[i].Step, result.Steps[i].Status, wantStatus)
		}
	}

	// Independent native readback verification of intended and unrelated state.
	vlans, err := conn.VLAN.VLANs(ctx)
	if err != nil {
		t.Fatalf("VLANs readback: %v", err)
	}
	if len(vlans) != 2 ||
		vlans[0].ID != 1 || !slices.Equal(vlans[0].Untagged, vlan1Remaining) || len(vlans[0].Tagged) != 0 ||
		vlans[1].ID != 30 || vlans[1].Name != "Lab" || !slices.Equal(vlans[1].Tagged, []string{"8"}) || !slices.Equal(vlans[1].Untagged, []string{"1", "2"}) {
		t.Fatalf("unexpected VLANs readback: %+v", vlans)
	}
	pvids, err := conn.PortVLAN.PortVLANs(ctx)
	if err != nil {
		t.Fatalf("PortVLANs readback: %v", err)
	}
	if pvids[0].PVID != 30 || pvids[1].PVID != 30 || pvids[2].PVID != 1 || pvids[7].PVID != 1 {
		t.Fatalf("unexpected PVIDs readback: %+v", pvids)
	}
	statuses, err := conn.Status.PortStatus(ctx)
	if err != nil {
		t.Fatalf("PortStatus readback: %v", err)
	}
	if *statuses[0].Description != "lab-host" || *statuses[0].Enabled ||
		*statuses[1].Description != "lab-2" || !*statuses[1].Enabled ||
		*statuses[2].Description != "" || !*statuses[2].Enabled ||
		!*statuses[7].Enabled || !*statuses[7].LinkUp {
		t.Fatalf("unexpected PortStatus readback: p1=%+v p2=%+v p3=%+v p8=%+v", statuses[0], statuses[1], statuses[2], statuses[7])
	}

	// No-op reapply of the converged state (including unchanged VLAN 1 and uplink port 8).
	defaultName := "Default"
	empty := []string{}
	noopOps := []changeset.Operation[switches.Mutation]{
		{
			Step: 10,
			Mutation: switches.Mutation{
				Resource: "vlan",
				Action:   "update",
				VLAN:     &switches.VLANIntent{ID: 1, Name: &defaultName, Tagged: &empty, Untagged: &vlan1Remaining},
			},
		},
		{
			Step: 11,
			Mutation: switches.Mutation{
				Resource: "vlan",
				Action:   "update",
				VLAN:     &switches.VLANIntent{ID: 30, Name: &labName, Tagged: &labTagged, Untagged: &labUntagged},
			},
		},
		{
			Step: 12,
			Mutation: switches.Mutation{
				Resource: "interface",
				Action:   "update",
				Interface: &switches.InterfaceIntent{
					Port: "1", PVID: &pvid30, Description: &desc1, Enabled: &off,
				},
			},
		},
		{
			Step: 13,
			Mutation: switches.Mutation{
				Resource: "interface",
				Action:   "update",
				Interface: &switches.InterfaceIntent{
					Port: "8", Enabled: &on,
				},
			},
		},
	}
	writesBeforeNoop := f.writes
	noopPreview, err := conn.ChangeSet.PreviewChangeSet(ctx, noopOps)
	if err != nil {
		t.Fatalf("noop PreviewChangeSet: %v", err)
	}
	for i, step := range noopPreview.Steps {
		if step.Status != "unchanged" {
			t.Fatalf("noop preview step %d status = %q, want unchanged", i, step.Status)
		}
	}
	noopResult, err := conn.ChangeSet.CommitChangeSet(ctx, noopOps, &noopPreview)
	if err != nil {
		t.Fatalf("noop CommitChangeSet: %v", err)
	}
	if noopResult.Attempted || f.writes != writesBeforeNoop {
		t.Fatalf("noop commit attempted=%v writes=%d (before=%d)", noopResult.Attempted, f.writes, writesBeforeNoop)
	}
	for i, step := range noopResult.Steps {
		if step.Status != "unchanged" || step.Before == nil || step.After == nil {
			t.Fatalf("noop commit step %d = %+v", i, step)
		}
	}
}

func TestChangeSetMovePVIDAndDeleteVLAN(t *testing.T) {
	f := newFixture()
	f.enableDot1QWithDefaultVLAN()
	f.vlans = append(f.vlans, nativeVLANRow{ID: 2, VID: 30, Descr: "Lab", TagMap: "0x100", UntagMap: "0x2"})
	f.pvids[0].PVID = 30
	conn := connectChangeSetFixture(t, f)
	ctx := t.Context()

	pvid1 := 1
	// Wrong order: deleting VLAN 30 before moving port 1's PVID off 30 fails before any write.
	wrongOrder := []changeset.Operation[switches.Mutation]{
		{Step: 1, Mutation: switches.Mutation{Resource: "vlan", Action: "delete", VLAN: &switches.VLANIntent{ID: 30}}},
		{Step: 2, Mutation: switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "1", PVID: &pvid1}}},
	}
	if _, err := conn.ChangeSet.PreviewChangeSet(ctx, wrongOrder); !errors.Is(err, switches.ErrConflict) {
		t.Fatalf("wrong-order preview err = %v, want ErrConflict", err)
	}
	res, err := conn.ChangeSet.CommitChangeSet(ctx, wrongOrder, nil)
	if !errors.Is(err, switches.ErrConflict) || res.Attempted || f.writes != 0 ||
		res.Steps[0].Status != "failed_before_write" || res.Steps[1].Status != "not_attempted" {
		t.Fatalf("wrong-order commit = %+v, err=%v, writes=%d", res, err, f.writes)
	}

	// Right order: move port 1 PVID back to 1, then delete VLAN 30, plus no-op delete of absent VLAN 99.
	rightOrder := []changeset.Operation[switches.Mutation]{
		{Step: 1, Mutation: switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "1", PVID: &pvid1}}},
		{Step: 2, Mutation: switches.Mutation{Resource: "vlan", Action: "delete", VLAN: &switches.VLANIntent{ID: 30}}},
		{Step: 3, Mutation: switches.Mutation{Resource: "vlan", Action: "delete", VLAN: &switches.VLANIntent{ID: 99}}},
	}
	preview, err := conn.ChangeSet.PreviewChangeSet(ctx, rightOrder)
	if err != nil || f.writes != 0 {
		t.Fatalf("right-order preview = %+v, err=%v, writes=%d", preview, err, f.writes)
	}
	if preview.Steps[0].Status != "planned" || preview.Steps[1].Status != "planned" || preview.Steps[2].Status != "unchanged" {
		t.Fatalf("right-order preview statuses = %+v", preview.Steps)
	}
	res, err = conn.ChangeSet.CommitChangeSet(ctx, rightOrder, &preview)
	if err != nil || !res.Attempted || f.writes != 2 {
		t.Fatalf("right-order commit = %+v, err=%v, writes=%d", res, err, f.writes)
	}
	if res.Steps[0].Status != "verified" || res.Steps[1].Status != "verified" || res.Steps[2].Status != "unchanged" || res.Steps[1].After != nil {
		t.Fatalf("right-order commit steps = %+v", res.Steps)
	}
	vlans, err := conn.VLAN.VLANs(ctx)
	if err != nil || len(vlans) != 1 || vlans[0].ID != 1 {
		t.Fatalf("VLANs after delete = %+v, err=%v", vlans, err)
	}
}

func TestChangeSetStalePreviewAndBaselines(t *testing.T) {
	ctx := t.Context()

	t.Run("state drift between preview and commit", func(t *testing.T) {
		f := newFixture()
		f.enableDot1QWithDefaultVLAN()
		conn := connectChangeSetFixture(t, f)

		name := "Guest"
		tagged := []string{"1"}
		ops := []changeset.Operation[switches.Mutation]{
			{Step: 1, Mutation: switches.Mutation{Resource: "vlan", Action: "create", VLAN: &switches.VLANIntent{ID: 40, Name: &name, Tagged: &tagged}}},
		}
		preview, err := conn.ChangeSet.PreviewChangeSet(ctx, ops)
		if err != nil {
			t.Fatalf("preview: %v", err)
		}

		// Out-of-band change on the switch invalidates the preview baseline.
		f.mu.Lock()
		f.ports[2].Descr = "changed-out-of-band"
		f.mu.Unlock()

		res, err := conn.ChangeSet.CommitChangeSet(ctx, ops, &preview)
		if !errors.Is(err, switches.ErrConflict) || res.Attempted || f.writes != 0 {
			t.Fatalf("stale state commit = %+v, err=%v, writes=%d", res, err, f.writes)
		}
	})

	t.Run("operations differ from previewed draft", func(t *testing.T) {
		f := newFixture()
		f.enableDot1QWithDefaultVLAN()
		conn := connectChangeSetFixture(t, f)

		nameA, nameB := "Guest", "IoT"
		tagged := []string{"1"}
		opsA := []changeset.Operation[switches.Mutation]{
			{Step: 1, Mutation: switches.Mutation{Resource: "vlan", Action: "create", VLAN: &switches.VLANIntent{ID: 40, Name: &nameA, Tagged: &tagged}}},
		}
		opsB := []changeset.Operation[switches.Mutation]{
			{Step: 1, Mutation: switches.Mutation{Resource: "vlan", Action: "create", VLAN: &switches.VLANIntent{ID: 40, Name: &nameB, Tagged: &tagged}}},
		}
		preview, err := conn.ChangeSet.PreviewChangeSet(ctx, opsA)
		if err != nil {
			t.Fatalf("preview: %v", err)
		}
		res, err := conn.ChangeSet.CommitChangeSet(ctx, opsB, &preview)
		if !errors.Is(err, switches.ErrConflict) || res.Attempted || f.writes != 0 {
			t.Fatalf("mismatched draft commit = %+v, err=%v, writes=%d", res, err, f.writes)
		}
	})

	t.Run("preview from another connection rejected", func(t *testing.T) {
		f1, f2 := newFixture(), newFixture()
		f1.enableDot1QWithDefaultVLAN()
		f2.enableDot1QWithDefaultVLAN()
		f2.mac = "02:00:00:77:21:02"
		conn1 := connectChangeSetFixture(t, f1)
		conn2 := connectChangeSetFixture(t, f2)

		name := "Guest"
		tagged := []string{"1"}
		ops := []changeset.Operation[switches.Mutation]{
			{Step: 1, Mutation: switches.Mutation{Resource: "vlan", Action: "create", VLAN: &switches.VLANIntent{ID: 40, Name: &name, Tagged: &tagged}}},
		}
		preview, err := conn1.ChangeSet.PreviewChangeSet(ctx, ops)
		if err != nil {
			t.Fatalf("preview: %v", err)
		}
		res, err := conn2.ChangeSet.CommitChangeSet(ctx, ops, &preview)
		if !errors.Is(err, switches.ErrConflict) || res.Attempted || f2.writes != 0 {
			t.Fatalf("foreign preview commit = %+v, err=%v, writes=%d", res, err, f2.writes)
		}
	})

	t.Run("device identity change rejected before write", func(t *testing.T) {
		f := newFixture()
		f.enableDot1QWithDefaultVLAN()
		conn := connectChangeSetFixture(t, f)

		name := "Guest"
		tagged := []string{"1"}
		ops := []changeset.Operation[switches.Mutation]{
			{Step: 1, Mutation: switches.Mutation{Resource: "vlan", Action: "create", VLAN: &switches.VLANIntent{ID: 40, Name: &name, Tagged: &tagged}}},
		}
		preview, err := conn.ChangeSet.PreviewChangeSet(ctx, ops)
		if err != nil {
			t.Fatalf("preview: %v", err)
		}
		f.mu.Lock()
		f.mac = "02:00:00:77:21:99"
		f.mu.Unlock()

		res, err := conn.ChangeSet.CommitChangeSet(ctx, ops, &preview)
		if !errors.Is(err, switches.ErrConflict) || res.Attempted || f.writes != 0 {
			t.Fatalf("identity drift commit = %+v, err=%v, writes=%d", res, err, f.writes)
		}
	})

	t.Run("staged intent baselines rejected when stale", func(t *testing.T) {
		f := newFixture()
		f.enableDot1QWithDefaultVLAN()
		conn := connectChangeSetFixture(t, f)

		name := "Updated"
		staleVLAN := []changeset.Operation[switches.Mutation]{
			{
				Step: 1,
				Mutation: switches.Mutation{
					Resource: "vlan",
					Action:   "update",
					VLAN: &switches.VLANIntent{
						ID:       1,
						Name:     &name,
						Expected: &switches.VLAN{ID: 1, Name: "WrongName"},
					},
				},
			},
		}
		if _, err := conn.ChangeSet.PreviewChangeSet(ctx, staleVLAN); !errors.Is(err, switches.ErrConflict) {
			t.Fatalf("stale VLAN Expected err = %v, want ErrConflict", err)
		}

		desc := "new-desc"
		wrongDesc := "old-desc"
		staleDesc := []changeset.Operation[switches.Mutation]{
			{
				Step: 1,
				Mutation: switches.Mutation{
					Resource: "interface",
					Action:   "update",
					Interface: &switches.InterfaceIntent{
						Port:                "1",
						Description:         &desc,
						ExpectedDescription: &wrongDesc,
					},
				},
			},
		}
		if _, err := conn.ChangeSet.PreviewChangeSet(ctx, staleDesc); !errors.Is(err, switches.ErrConflict) {
			t.Fatalf("stale ExpectedDescription err = %v, want ErrConflict", err)
		}

		stalePVID := []changeset.Operation[switches.Mutation]{
			{
				Step: 1,
				Mutation: switches.Mutation{
					Resource: "interface",
					Action:   "update",
					Interface: &switches.InterfaceIntent{
						Port:        "1",
						Description: &desc,
						Expected:    &switches.PortVLAN{Port: "1", PVID: 99},
					},
				},
			},
		}
		if _, err := conn.ChangeSet.PreviewChangeSet(ctx, stalePVID); !errors.Is(err, switches.ErrConflict) {
			t.Fatalf("stale Interface Expected err = %v, want ErrConflict", err)
		}
		if f.writes != 0 {
			t.Fatalf("stale baseline checks issued %d writes, want 0", f.writes)
		}
	})
}

func TestChangeSetGuards(t *testing.T) {
	ctx := t.Context()

	t.Run("protected VLAN 1 and custom admin VLAN guards", func(t *testing.T) {
		f := newFixture()
		f.enableDot1QWithDefaultVLAN()
		f.adminVID = 10
		f.vlans = append(f.vlans, nativeVLANRow{ID: 2, VID: 10, Descr: "Mgmt", TagMap: "0x100", UntagMap: "0x0"})
		conn := connectChangeSetFixture(t, f)

		// Delete VLAN 1.
		res, err := conn.ChangeSet.CommitChangeSet(ctx, []changeset.Operation[switches.Mutation]{
			{Step: 1, Mutation: switches.Mutation{Resource: "vlan", Action: "delete", VLAN: &switches.VLANIntent{ID: 1}}},
		}, nil)
		var ce *switches.ConflictError
		if !errors.As(err, &ce) || ce.Reason != switches.ConflictProtectedVLAN || res.Attempted || f.writes != 0 {
			t.Fatalf("delete VLAN 1 = %+v, err=%v, writes=%d", res, err, f.writes)
		}

		// Delete admin VLAN 10.
		res, err = conn.ChangeSet.CommitChangeSet(ctx, []changeset.Operation[switches.Mutation]{
			{Step: 1, Mutation: switches.Mutation{Resource: "vlan", Action: "delete", VLAN: &switches.VLANIntent{ID: 10}}},
		}, nil)
		ce = nil
		if !errors.As(err, &ce) || ce.Reason != switches.ConflictProtectedVLAN || res.Attempted || f.writes != 0 {
			t.Fatalf("delete admin VLAN 10 = %+v, err=%v, writes=%d", res, err, f.writes)
		}

		// Tag all ports in VLAN 1.
		allPorts := []string{"1", "2", "3", "4", "5", "6", "7", "8", "9", "10"}
		empty := []string{}
		if _, err := conn.ChangeSet.PreviewChangeSet(ctx, []changeset.Operation[switches.Mutation]{
			{Step: 1, Mutation: switches.Mutation{Resource: "vlan", Action: "update", VLAN: &switches.VLANIntent{ID: 1, Tagged: &allPorts, Untagged: &empty}}},
		}); !errors.Is(err, switches.ErrConflict) {
			t.Fatalf("tag all ports in VLAN 1: err=%v, want ErrConflict", err)
		}

		// Remove sole active uplink port 8 from admin VLAN 10 while leaving another member port.
		otherPort := []string{"1"}
		res, err = conn.ChangeSet.CommitChangeSet(ctx, []changeset.Operation[switches.Mutation]{
			{Step: 1, Mutation: switches.Mutation{Resource: "vlan", Action: "update", VLAN: &switches.VLANIntent{ID: 10, Tagged: &otherPort, Untagged: &empty}}},
		}, nil)
		ce = nil
		if !errors.As(err, &ce) || ce.Reason != switches.ConflictProtectedPort || res.Attempted || f.writes != 0 {
			t.Fatalf("remove sole active link from admin VLAN 10 = %+v, err=%v, writes=%d", res, err, f.writes)
		}
	})

	t.Run("protected sole active uplink and multi-step disable-all guard", func(t *testing.T) {
		f := newFixture()
		f.enableDot1QWithDefaultVLAN()
		conn := connectChangeSetFixture(t, f)

		off := false
		// Direct disable of sole active uplink port 8 is rejected.
		res, err := conn.ChangeSet.CommitChangeSet(ctx, []changeset.Operation[switches.Mutation]{
			{Step: 1, Mutation: switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "8", Enabled: &off}}},
		}, nil)
		var ce *switches.ConflictError
		if !errors.As(err, &ce) || ce.Reason != switches.ConflictProtectedPort || res.Attempted || f.writes != 0 {
			t.Fatalf("disable sole active link = %+v, err=%v, writes=%d", res, err, f.writes)
		}

		// Two active links (ports 7 and 8): disabling both in one change set must fail during preflight before step 1 writes!
		f.mu.Lock()
		up := 1
		f.ports[6].Link = &up
		f.mu.Unlock()

		ops := []changeset.Operation[switches.Mutation]{
			{Step: 1, Mutation: switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "7", Enabled: &off}}},
			{Step: 2, Mutation: switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "8", Enabled: &off}}},
		}
		if _, err := conn.ChangeSet.PreviewChangeSet(ctx, ops); !errors.Is(err, switches.ErrConflict) {
			t.Fatalf("disable-all preview err = %v, want ErrConflict", err)
		}
		res, err = conn.ChangeSet.CommitChangeSet(ctx, ops, nil)
		if !errors.Is(err, switches.ErrConflict) || res.Attempted || f.writes != 0 ||
			res.Steps[0].Status != "not_attempted" || res.Steps[1].Status != "failed_before_write" {
			t.Fatalf("disable-all commit = %+v, err=%v, writes=%d", res, err, f.writes)
		}
	})

	t.Run("LAG member port blocks writes but permits unchanged replay", func(t *testing.T) {
		f := newFixture()
		f.enableDot1QWithDefaultVLAN()
		st := 1
		f.lags[0] = nativeLAGRow{ID: 1, State: &st, Active: "0x18", Inactive: "0x0"} // ports 3 & 4
		conn := connectChangeSetFixture(t, f)

		// Unchanged replay on LAG member port 3 succeeds with zero writes.
		on := true
		pvid1 := 1
		noopRes, err := conn.ChangeSet.CommitChangeSet(ctx, []changeset.Operation[switches.Mutation]{
			{Step: 1, Mutation: switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "3", PVID: &pvid1, Enabled: &on}}},
		}, nil)
		if err != nil || noopRes.Attempted || f.writes != 0 || noopRes.Steps[0].Status != "unchanged" {
			t.Fatalf("LAG noop commit = %+v, err=%v, writes=%d", noopRes, err, f.writes)
		}

		// Changing description on LAG member port 3 is rejected.
		desc := "lag-port"
		res, err := conn.ChangeSet.CommitChangeSet(ctx, []changeset.Operation[switches.Mutation]{
			{Step: 1, Mutation: switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "3", Description: &desc}}},
		}, nil)
		var ce *switches.ConflictError
		if !errors.As(err, &ce) || ce.Reason != switches.ConflictProtectedPort || res.Attempted || f.writes != 0 {
			t.Fatalf("LAG interface write = %+v, err=%v, writes=%d", res, err, f.writes)
		}

		// Adding LAG member port 3 to a new VLAN is rejected.
		name := "Lab"
		tagged := []string{"3"}
		res, err = conn.ChangeSet.CommitChangeSet(ctx, []changeset.Operation[switches.Mutation]{
			{Step: 1, Mutation: switches.Mutation{Resource: "vlan", Action: "create", VLAN: &switches.VLANIntent{ID: 30, Name: &name, Tagged: &tagged}}},
		}, nil)
		ce = nil
		if !errors.As(err, &ce) || ce.Reason != switches.ConflictProtectedPort || res.Attempted || f.writes != 0 {
			t.Fatalf("LAG VLAN write = %+v, err=%v, writes=%d", res, err, f.writes)
		}
	})

	t.Run("PVID membership, 802.1Q mode, and unsupported operations", func(t *testing.T) {
		f := newFixture()
		conn := connectChangeSetFixture(t, f)

		// 802.1Q disabled rejects VLAN create.
		name := "Lab"
		if _, err := conn.ChangeSet.PreviewChangeSet(ctx, []changeset.Operation[switches.Mutation]{
			{Step: 1, Mutation: switches.Mutation{Resource: "vlan", Action: "create", VLAN: &switches.VLANIntent{ID: 30, Name: &name}}},
		}); !errors.Is(err, switches.ErrConflict) {
			t.Fatalf("create VLAN before 802.1Q: err=%v, want ErrConflict", err)
		}

		// Enable 802.1Q and check PVID without untagged membership.
		f.mu.Lock()
		f.enableDot1QWithDefaultVLAN()
		f.vlans = append(f.vlans, nativeVLANRow{ID: 2, VID: 30, Descr: "Lab", TagMap: "0x2", UntagMap: "0x0"}) // port 1 is tagged only
		f.mu.Unlock()

		pvid30 := 30
		if _, err := conn.ChangeSet.PreviewChangeSet(ctx, []changeset.Operation[switches.Mutation]{
			{Step: 1, Mutation: switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "1", PVID: &pvid30}}},
		}); !errors.Is(err, switches.ErrConflict) {
			t.Fatalf("PVID without untagged membership: err=%v, want ErrConflict", err)
		}

		// Unsupported resources, fields, and Force flags.
		adm := "all"
		iso := true
		desc := "ok"
		for _, tc := range []struct {
			name string
			op   changeset.Operation[switches.Mutation]
		}{
			{"force op", changeset.Operation[switches.Mutation]{Step: 1, Force: true, Mutation: switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "1", Description: &desc}}}},
			{"force interface", changeset.Operation[switches.Mutation]{Step: 1, Mutation: switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "1", Description: &desc, Force: true}}}},
			{"admission", changeset.Operation[switches.Mutation]{Step: 1, Mutation: switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "1", Admission: &adm}}}},
			{"isolated", changeset.Operation[switches.Mutation]{Step: 1, Mutation: switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "1", Isolated: &iso}}}},
			{"vlan_mode resource", changeset.Operation[switches.Mutation]{Step: 1, Mutation: switches.Mutation{Resource: "vlan_mode", Action: "enable", VLANMode: &switches.VLANModeIntent{Mode: "802.1q"}}}},
			{"poe resource", changeset.Operation[switches.Mutation]{Step: 1, Mutation: switches.Mutation{Resource: "poe_ports", Action: "update"}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if _, err := conn.ChangeSet.PreviewChangeSet(ctx, []changeset.Operation[switches.Mutation]{tc.op}); !errors.Is(err, switches.ErrUnsupported) {
					t.Fatalf("preview %s: err=%v, want ErrUnsupported", tc.name, err)
				}
			})
		}
		if f.writes != 0 {
			t.Fatalf("guard checks issued %d writes, want 0", f.writes)
		}
	})
}

func TestChangeSetGuardedCommit(t *testing.T) {
	f := newFixture()
	f.enableDot1QWithDefaultVLAN()
	conn := connectChangeSetFixture(t, f)
	guarded := conn.ChangeSet.(changeset.GuardedService[switches.Mutation])
	ctx := t.Context()

	name := "Guest"
	tagged := []string{"1"}
	ops := []changeset.Operation[switches.Mutation]{
		{Step: 1, Mutation: switches.Mutation{Resource: "vlan", Action: "create", VLAN: &switches.VLANIntent{ID: 40, Name: &name, Tagged: &tagged}}},
	}
	preview, err := guarded.PreviewChangeSet(ctx, ops)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}

	guardErr := errors.New("read-only assertion drifted")
	res, err := guarded.CommitGuardedChangeSet(ctx, ops, &preview, func(context.Context) error {
		return guardErr
	})
	if !errors.Is(err, guardErr) || res.Attempted || f.writes != 0 || res.Steps[0].Status != "not_attempted" {
		t.Fatalf("guarded failure = %+v, err=%v, writes=%d", res, err, f.writes)
	}

	called := false
	res, err = guarded.CommitGuardedChangeSet(ctx, ops, &preview, func(context.Context) error {
		called = true
		return nil
	})
	if err != nil || !called || !res.Attempted || f.writes != 1 || res.Steps[0].Status != "verified" {
		t.Fatalf("guarded success = %+v, called=%v, err=%v, writes=%d", res, called, err, f.writes)
	}
}

func TestChangeSetUncertainOutcomes(t *testing.T) {
	ctx := t.Context()

	t.Run("silently dropped write detected by readback", func(t *testing.T) {
		f := newFixture()
		f.enableDot1QWithDefaultVLAN()
		conn := connectChangeSetFixture(t, f)

		f.mu.Lock()
		f.dropNextWrite = true
		f.mu.Unlock()

		name := "Guest"
		tagged := []string{"1"}
		ops := []changeset.Operation[switches.Mutation]{
			{Step: 1, Mutation: switches.Mutation{Resource: "vlan", Action: "create", VLAN: &switches.VLANIntent{ID: 40, Name: &name, Tagged: &tagged}}},
		}
		res, err := conn.ChangeSet.CommitChangeSet(ctx, ops, nil)
		if !errors.Is(err, switches.ErrApplyUncertain) || !res.Attempted || res.Steps[0].Status != "uncertain" {
			t.Fatalf("dropped write = %+v, err=%v", res, err)
		}
	})

	t.Run("second step POST fails after first step wrote", func(t *testing.T) {
		f := newFixture()
		f.enableDot1QWithDefaultVLAN()
		var setCalls int
		srv := httptest.NewServer(handlerWithHook(f, func(cmd string) {
			if cmd == "edit_8021q_pvid" {
				setCalls++
				f.failNextWrite = true
			}
		}))
		defer srv.Close()

		conn, err := Connect(ctx, srv.URL, true, fixtureCreds(f.user, f.pass))
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()

		name := "Lab"
		untagged := []string{"1"}
		pvid30 := 30
		ops := []changeset.Operation[switches.Mutation]{
			{Step: 1, Mutation: switches.Mutation{Resource: "vlan", Action: "create", VLAN: &switches.VLANIntent{ID: 30, Name: &name, Untagged: &untagged}}},
			{Step: 2, Mutation: switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "1", PVID: &pvid30}}},
		}
		res, err := conn.ChangeSet.CommitChangeSet(ctx, ops, nil)
		if !errors.Is(err, switches.ErrApplyUncertain) || !res.Attempted || setCalls != 1 ||
			res.Steps[0].Status != "verified" || res.Steps[1].Status != "uncertain" {
			t.Fatalf("second step failure = %+v, err=%v, setCalls=%d", res, err, setCalls)
		}
	})

	t.Run("multi-native interface step fails on PVID after set_port wrote", func(t *testing.T) {
		f := newFixture()
		f.enableDot1QWithDefaultVLAN()
		f.vlans = append(f.vlans, nativeVLANRow{ID: 2, VID: 30, Descr: "Lab", TagMap: "0x0", UntagMap: "0x2"})
		srv := httptest.NewServer(handlerWithHook(f, func(cmd string) {
			if cmd == "edit_8021q_pvid" {
				f.failNextWrite = true
			}
		}))
		defer srv.Close()

		conn, err := Connect(ctx, srv.URL, true, fixtureCreds(f.user, f.pass))
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()

		desc := "lab-1"
		pvid30 := 30
		ops := []changeset.Operation[switches.Mutation]{
			{Step: 1, Mutation: switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "1", Description: &desc, PVID: &pvid30}}},
		}
		res, err := conn.ChangeSet.CommitChangeSet(ctx, ops, nil)
		if !errors.Is(err, switches.ErrApplyUncertain) || !res.Attempted || res.Steps[0].Status != "uncertain" {
			t.Fatalf("multi-native partial write = %+v, err=%v", res, err)
		}
	})
}

func TestChangeSetApplyLockConflict(t *testing.T) {
	f := newFixture()
	f.enableDot1QWithDefaultVLAN()
	conn := connectChangeSetFixture(t, f)

	lock, err := lockDevice("apply", f.mac)
	if err != nil {
		t.Fatalf("lockDevice: %v", err)
	}
	defer lock.Close()

	name := "Guest"
	tagged := []string{"1"}
	ops := []changeset.Operation[switches.Mutation]{
		{Step: 1, Mutation: switches.Mutation{Resource: "vlan", Action: "create", VLAN: &switches.VLANIntent{ID: 40, Name: &name, Tagged: &tagged}}},
	}
	res, err := conn.ChangeSet.CommitChangeSet(t.Context(), ops, nil)
	if !errors.Is(err, switches.ErrConflict) || res.Attempted || f.writes != 0 {
		t.Fatalf("locked commit = %+v, err=%v, writes=%d", res, err, f.writes)
	}
}

func TestEmptyVLANRejectedBeforeApply(t *testing.T) {
	f := newFixture()
	f.enableDot1QWithDefaultVLAN()
	conn := connectChangeSetFixture(t, f)
	ctx := t.Context()

	name := "MGMT"
	empty := []string{}
	intent := switches.VLANIntent{ID: 10, Name: &name, Tagged: &empty}

	checkInvalid := func(label string, err error) {
		t.Helper()
		var invalid *switches.InvalidRequestError
		if !errors.As(err, &invalid) || invalid.Reason != switches.InvalidVLANMemberRequired {
			t.Fatalf("%s: got err=%v, want InvalidRequestError(%q)", label, err, switches.InvalidVLANMemberRequired)
		}
	}

	// Single-resource preview and apply must both reject empty VLAN creation with zero writes.
	_, err := conn.VLANWrite.Mutate(ctx, switches.Mutation{Resource: "vlan", Action: "create", VLAN: &intent}, false)
	checkInvalid("Mutate preview create empty", err)
	_, err = conn.VLANWrite.Mutate(ctx, switches.Mutation{Resource: "vlan", Action: "create", VLAN: &intent}, true)
	checkInvalid("Mutate apply create empty", err)

	// Editing an existing VLAN down to zero members must also be rejected before apply.
	editIntent := switches.VLANIntent{ID: 1, Tagged: &empty, Untagged: &empty}
	_, err = conn.VLANWrite.Mutate(ctx, switches.Mutation{Resource: "vlan", Action: "update", VLAN: &editIntent}, false)
	checkInvalid("Mutate preview update empty", err)

	// ChangeSet preview and commit must reject empty VLAN creation with zero writes.
	ops := []changeset.Operation[switches.Mutation]{
		{Step: 1, Mutation: switches.Mutation{Resource: "vlan", Action: "create", VLAN: &intent}},
	}
	_, err = conn.ChangeSet.PreviewChangeSet(ctx, ops)
	checkInvalid("PreviewChangeSet create empty", err)
	res, err := conn.ChangeSet.CommitChangeSet(ctx, ops, nil)
	checkInvalid("CommitChangeSet create empty", err)
	if res.Attempted || f.writes != 0 {
		t.Fatalf("empty VLAN rejection wrote to switch: attempted=%v writes=%d", res.Attempted, f.writes)
	}
}
