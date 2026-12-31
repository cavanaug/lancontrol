package trendnetrest

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"testing"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

// This characterizes the native configuration sequence on a synthetic stock
// fixture. It does not establish that the firmware admits the intermediate
// state or that its data-plane behavior matches EOS access mode.
func TestStockNativeUntaggedVLANMove(t *testing.T) {
	conn, fixture, ops := newNativeUntaggedVLANMoveFixture(t, true)
	driver := conn.Session.(*device)
	before, err := driver.readWriteState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	preview, err := conn.ChangeSet.PreviewChangeSet(t.Context(), ops)
	if err != nil || fixture.count() != 0 {
		t.Fatalf("preview = %+v, %v, writes = %d", preview, err, fixture.count())
	}
	result, err := conn.ChangeSet.CommitChangeSet(t.Context(), ops, &preview)
	if err != nil || fixture.count() != 3 {
		t.Fatalf("commit = %+v, %v, writes = %d", result, err, fixture.count())
	}
	if len(result.Steps) != len(ops) {
		t.Fatalf("commit = %+v, want three steps", result)
	}
	for _, step := range result.Steps {
		if step.Status != "verified" {
			t.Fatalf("step = %+v, want verified", step)
		}
	}
	after, err := driver.readWriteState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	source, destination := before.vlans[20], before.vlans[300]
	source.Untagged, destination.Untagged = []string{}, []string{"4"}
	before.vlans[20], before.vlans[300] = source, destination
	port := before.ports["4"]
	untagged := "300"
	port.PVID, port.Untagged = 300, &untagged
	before.ports["4"] = port
	if !reflect.DeepEqual(after.vlans, before.vlans) {
		t.Fatalf("unexpected native VLAN readback: source = %+v, destination = %+v", after.vlans[20], after.vlans[300])
	}
	if !reflect.DeepEqual(after.ports, before.ports) {
		t.Fatal("unexpected native port configuration or VLAN membership change")
	}
}

func TestStockNativeUntaggedVLANMoveRejectsSourceRemovalBeforePVID(t *testing.T) {
	conn, fixture, ops := newNativeUntaggedVLANMoveFixture(t, true)
	ops[1], ops[2] = ops[2], ops[1]
	ops[1].Step, ops[2].Step = 2, 3
	_, previewErr := conn.ChangeSet.PreviewChangeSet(t.Context(), ops)
	result, commitErr := conn.ChangeSet.CommitChangeSet(t.Context(), ops, nil)
	if !errors.Is(previewErr, switches.ErrConflict) || !errors.Is(commitErr, switches.ErrConflict) ||
		result.Attempted || fixture.count() != 0 {
		t.Fatalf("preview err = %v, commit = %+v, %v, writes = %d", previewErr, result, commitErr, fixture.count())
	}
}

func TestStockNativeUntaggedVLANMoveRejectsStalePreview(t *testing.T) {
	conn, fixture, ops := newNativeUntaggedVLANMoveFixture(t, true)
	preview, err := conn.ChangeSet.PreviewChangeSet(t.Context(), ops)
	if err != nil {
		t.Fatal(err)
	}
	fixture.mu.Lock()
	fixture.portChanges["acceptFrameType"] = "untaggedOnly"
	fixture.mu.Unlock()
	result, err := conn.ChangeSet.CommitChangeSet(t.Context(), ops, &preview)
	if !errors.Is(err, switches.ErrConflict) || result.Attempted || fixture.count() != 0 {
		t.Fatalf("commit = %+v, %v, writes = %d", result, err, fixture.count())
	}
}

func TestStockNativeUntaggedVLANMoveRequiresSourceReadback(t *testing.T) {
	conn, fixture, ops := newNativeUntaggedVLANMoveFixture(t, false)
	result, err := conn.ChangeSet.CommitChangeSet(t.Context(), ops, nil)
	if !errors.Is(err, switches.ErrApplyUncertain) || !result.Attempted || fixture.count() != 3 ||
		len(result.Steps) != 3 || result.Steps[2].Status != "uncertain" {
		t.Fatalf("commit = %+v, %v, writes = %d", result, err, fixture.count())
	}
}

func TestStockNativeUntaggedVLANMoveExcludedByVerifiedOnly(t *testing.T) {
	_, fixture, ops := newNativeUntaggedVLANMoveFixture(t, true)
	ctx := webmgmt.WithVerifiedOnly(t.Context())
	conn, err := connect(ctx, fixture.target, true, credentials(t), []profile{withFixtureWriteDigest(profiles[0])})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	if conn.ChangeSet != nil {
		t.Fatal("verified-only exposed the fixture-qualified change set")
	}
	_, err = conn.Session.(*device).CommitChangeSet(ctx, ops, nil)
	if !errors.Is(err, switches.ErrUnsupported) || fixture.count() != 0 {
		t.Fatalf("verified-only commit err = %v, writes = %d", err, fixture.count())
	}
}

func TestStockAccessVLANMove(t *testing.T) {
	for _, verifiedOnly := range []bool{false, true} {
		name := "normal change set"
		if verifiedOnly {
			name = "verified-only access change set"
		}
		t.Run(name, func(t *testing.T) {
			conn, fixture, generic := newNativeUntaggedVLANMoveFixture(t, true)
			ctx := t.Context()
			if verifiedOnly {
				fixture.mu.Lock()
				fixture.portChanges["acceptFrameType"] = "untaggedOnly"
				fixture.portChanges["ingressFilter"] = false
				fixture.portChanges["linkSpeed"] = "1G"
				fixture.mu.Unlock()
				ctx = webmgmt.WithVerifiedOnly(ctx)
				var err error
				conn, err = connect(ctx, fixture.target, true, credentials(t), []profile{withFixtureWriteDigest(profiles[0])})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(conn.Close)
				if conn.ChangeSet != nil {
					t.Fatal("verified-only exposed the generic draft change set")
				}
			}
			if conn.AccessVLANChangeSet == nil || conn.AccessVLANRead == nil {
				t.Fatal("exact stock profile did not expose access VLAN services")
			}
			ops := accessVLANMove("4", 300)
			for _, nonAccess := range [][]changeset.Operation[switches.Mutation]{generic, append(ops, generic...)} {
				if _, err := conn.AccessVLANChangeSet.PreviewChangeSet(ctx, nonAccess); !errors.Is(err, switches.ErrUnsupported) {
					t.Fatalf("access-only preview accepted a generic VLAN edit: %v", err)
				}
				if result, err := conn.AccessVLANChangeSet.CommitChangeSet(ctx, nonAccess, nil); !errors.Is(err, switches.ErrUnsupported) || result.Attempted {
					t.Fatalf("access-only commit accepted a generic VLAN edit: %+v, %v", result, err)
				}
			}
			service := conn.ChangeSet
			if verifiedOnly {
				service = conn.AccessVLANChangeSet
			}
			before := switches.AccessVLAN{Port: "4", VLAN: 20}
			after := switches.AccessVLAN{Port: "4", VLAN: 300}
			other := switches.AccessVLAN{Port: "2", VLAN: 50}
			if rows, err := conn.AccessVLANRead.AccessVLANs(ctx); err != nil || !reflect.DeepEqual(rows, []switches.AccessVLAN{other, before}) {
				t.Fatalf("access VLANs before move = %+v, %v", rows, err)
			}
			preview, err := service.PreviewChangeSet(ctx, ops)
			if err != nil || fixture.count() != 0 {
				t.Fatalf("preview = %+v, %v, writes = %d", preview, err, fixture.count())
			}
			checkAccessVLANStep(t, preview.Steps, "planned", before, after)
			result, err := service.CommitChangeSet(ctx, ops, &preview)
			if err != nil || !result.Attempted || fixture.count() != 3 {
				t.Fatalf("commit = %+v, %v, writes = %d", result, err, fixture.count())
			}
			checkAccessVLANStep(t, result.Steps, "verified", before, after)
			if rows, err := conn.AccessVLANRead.AccessVLANs(ctx); err != nil || !reflect.DeepEqual(rows, []switches.AccessVLAN{other, after}) {
				t.Fatalf("access VLANs after move = %+v, %v", rows, err)
			}
		})
	}
}

func TestStockAccessVLANRequiresMatchingBundle(t *testing.T) {
	_, fixture, _ := newNativeUntaggedVLANMoveFixture(t, true)
	conn, err := Connect(t.Context(), fixture.target, true, credentials(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	if conn.AccessVLANChangeSet != nil || conn.AccessVLANRead != nil {
		t.Fatal("stock identity with the wrong bundle content exposed access VLAN services")
	}
}

func TestStockAccessVLANMoveRejectsStalePreview(t *testing.T) {
	conn, fixture, _ := newNativeUntaggedVLANMoveFixture(t, true)
	if conn.AccessVLANChangeSet == nil {
		t.Fatal("access VLAN change set unavailable")
	}
	ops := accessVLANMove("4", 300)
	preview, err := conn.AccessVLANChangeSet.PreviewChangeSet(t.Context(), ops)
	if err != nil {
		t.Fatal(err)
	}
	fixture.mu.Lock()
	fixture.portChanges["acceptFrameType"] = "untaggedOnly"
	fixture.mu.Unlock()
	result, err := conn.AccessVLANChangeSet.CommitChangeSet(t.Context(), ops, &preview)
	if !errors.Is(err, switches.ErrConflict) || result.Attempted || fixture.count() != 0 {
		t.Fatalf("commit = %+v, %v, writes = %d", result, err, fixture.count())
	}
}

func TestStockAccessVLANRechecksCopyGuardUnderApplyLock(t *testing.T) {
	conn, fixture, _ := newNativeUntaggedVLANMoveFixture(t, true)
	ctx := t.Context()
	ops := accessVLANMove("4", 300)
	service, ok := conn.AccessVLANChangeSet.(changeset.GuardedService[switches.Mutation])
	if !ok {
		t.Fatal("access-only change set did not support locked readback")
	}
	preview, err := service.PreviewChangeSet(ctx, ops)
	if err != nil {
		t.Fatal(err)
	}
	guardErr := errors.New("read-only setting changed")
	result, err := service.CommitGuardedChangeSet(ctx, ops, &preview, func(context.Context) error {
		lock, err := lockApply(conn.Session.(*device).mac)
		if err == nil {
			_ = lock.Close()
		}
		if !errors.Is(err, switches.ErrConflict) {
			t.Errorf("guard ran without the device apply lock: %v", err)
		}
		return guardErr
	})
	if !errors.Is(err, guardErr) || result.Attempted || fixture.count() != 0 {
		t.Fatalf("failed guard allowed a native write: %+v, %v, writes=%d", result, err, fixture.count())
	}
}

func TestStockAccessVLANMoveRequiresSourceReadback(t *testing.T) {
	conn, fixture, _ := newNativeUntaggedVLANMoveFixture(t, false)
	if conn.AccessVLANChangeSet == nil {
		t.Fatal("access VLAN change set unavailable")
	}
	result, err := conn.AccessVLANChangeSet.CommitChangeSet(t.Context(), accessVLANMove("4", 300), nil)
	if !errors.Is(err, switches.ErrApplyUncertain) || !result.Attempted || fixture.count() != 3 ||
		len(result.Steps) != 1 || result.Steps[0].Status != "uncertain" ||
		result.Steps[0].Before != (switches.AccessVLAN{Port: "4", VLAN: 20}) || result.Steps[0].After != nil {
		t.Fatalf("commit = %+v, %v, writes = %d", result, err, fixture.count())
	}
}

func TestStockBatchRejectsChangeThatInvalidatesAccessVLAN(t *testing.T) {
	conn, fixture, _ := newNativeUntaggedVLANMoveFixture(t, true)
	ops := append(accessVLANMove("4", 300), changeset.Operation[switches.Mutation]{
		Step: 2, Mutation: switches.Mutation{
			Resource: "interface", Action: "update",
			Interface: &switches.InterfaceIntent{Port: "4", Admission: new("tagged-only")},
		},
	})
	if _, err := conn.ChangeSet.PreviewChangeSet(t.Context(), ops); !errors.Is(err, switches.ErrConflict) {
		t.Fatalf("expected conflicting final access state to be rejected: %v", err)
	}
	result, err := conn.ChangeSet.CommitChangeSet(t.Context(), ops, nil)
	if !errors.Is(err, switches.ErrConflict) || result.Attempted || fixture.count() != 0 {
		t.Fatalf("conflicting access VLAN changed native state: %+v, %v; writes=%d", result, err, fixture.count())
	}
}

func TestStockAccessVLANMoveNoOp(t *testing.T) {
	conn, fixture, _ := newNativeUntaggedVLANMoveFixture(t, true)
	if conn.AccessVLANChangeSet == nil {
		t.Fatal("access VLAN change set unavailable")
	}
	for _, want := range []switches.AccessVLAN{{Port: "4", VLAN: 20}, {Port: "8", VLAN: 1}} {
		ops := accessVLANMove(want.Port, want.VLAN)
		preview, err := conn.AccessVLANChangeSet.PreviewChangeSet(t.Context(), ops)
		if err != nil {
			t.Fatal(err)
		}
		checkAccessVLANStep(t, preview.Steps, "unchanged", want, want)
		result, err := conn.AccessVLANChangeSet.CommitChangeSet(t.Context(), ops, &preview)
		if err != nil || result.Attempted || fixture.count() != 0 {
			t.Fatalf("no-op = %+v, %v, writes = %d", result, err, fixture.count())
		}
		checkAccessVLANStep(t, result.Steps, "unchanged", want, want)
	}
}

func TestStockAccessVLANMoveRejectsIncompatibleState(t *testing.T) {
	for _, tc := range []struct {
		name   string
		port   string
		target int
		change func(*firmwareFixture)
		want   error
	}{
		{"tagged membership", "4", 300, func(f *firmwareFixture) { f.vlans[50]["tagged_ports"] = "4" }, switches.ErrConflict},
		{"second untagged membership", "4", 300, func(f *firmwareFixture) { f.vlans[50]["untagged_ports"] = "2,4" }, switches.ErrConflict},
		{"PVID mismatch", "4", 300, func(f *firmwareFixture) { f.portChanges["pvid"] = 50 }, switches.ErrConflict},
		{"tagged-only admission", "4", 300, func(f *firmwareFixture) { f.portChanges["acceptFrameType"] = "taggedOnly" }, switches.ErrConflict},
		{"VLAN views disagree", "4", 300, func(f *firmwareFixture) { f.badMembership = true }, switches.ErrConflict},
		{"forbidden target", "4", 300, func(f *firmwareFixture) { f.vlans[300]["forbidden_ports"] = "4,7" }, switches.ErrConflict},
		{"nonstatic target", "4", 300, func(f *firmwareFixture) { f.vlanStatus = map[int]string{300: "Dynamic"} }, switches.ErrConflict},
		{"protected source", "3", 300, nil, switches.ErrConflict},
		{"protected target", "4", 1, nil, switches.ErrConflict},
		{"LAG member", "4", 300, func(f *firmwareFixture) { f.lagFixture = true }, switches.ErrConflict},
		{"missing target", "4", 301, nil, switches.ErrNotFound},
		{"invalid target", "4", 4095, nil, switches.ErrInvalidRequest},
		{"logical port", "t1", 300, nil, switches.ErrInvalidRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, fixture, _ := newNativeUntaggedVLANMoveFixture(t, true)
			if conn.AccessVLANChangeSet == nil {
				t.Fatal("access VLAN change set unavailable")
			}
			if tc.change != nil {
				fixture.mu.Lock()
				tc.change(fixture)
				fixture.mu.Unlock()
			}
			ops := accessVLANMove(tc.port, tc.target)
			_, previewErr := conn.AccessVLANChangeSet.PreviewChangeSet(t.Context(), ops)
			result, commitErr := conn.AccessVLANChangeSet.CommitChangeSet(t.Context(), ops, nil)
			if !errors.Is(previewErr, tc.want) || !errors.Is(commitErr, tc.want) || result.Attempted || fixture.count() != 0 {
				t.Fatalf("wanted %v before writes; preview: %v, commit: %+v, %v, writes = %d",
					tc.want, previewErr, result, commitErr, fixture.count())
			}
		})
	}
}

func accessVLANMove(port string, target int) []changeset.Operation[switches.Mutation] {
	return []changeset.Operation[switches.Mutation]{{
		Step: 1, Mutation: switches.Mutation{
			Resource: "access_vlan", Action: "update", AccessVLAN: &switches.AccessVLAN{Port: port, VLAN: target},
		},
	}}
}

func checkAccessVLANStep(t *testing.T, steps []changeset.Step, status string, before, after switches.AccessVLAN) {
	t.Helper()
	if len(steps) != 1 || steps[0].Status != status || steps[0].Before != before || steps[0].After != after {
		t.Fatalf("steps = %+v, want %s from %+v to %+v", steps, status, before, after)
	}
}

func newNativeUntaggedVLANMoveFixture(t *testing.T, applySourceRemoval bool) (*switches.Connection, *firmwareFixture, []changeset.Operation[switches.Mutation]) {
	t.Helper()
	conn, fixture := newFirmwareFixture(t)
	fixture.mu.Lock()
	fixture.vlans[1]["untagged_ports"] = "1,3,5-10"
	fixture.vlans[20] = map[string]any{
		"vlanID": 20, "vlanName": "Office", "tagged_ports": "5", "untagged_ports": "4",
		"forbidden_ports": "6", "advertise_state": false,
	}
	fixture.vlans[300] = map[string]any{
		"vlanID": 300, "vlanName": "Guest", "tagged_ports": "6", "untagged_ports": "",
		"forbidden_ports": "7", "advertise_state": true,
	}
	fixture.portChanges["pvid"] = 20
	want := []struct {
		path string
		row  map[string]any
	}{
		{"/api/customize_vlan", map[string]any{
			"vlanID": float64(300), "vlanName": "Guest", "tagged_ports": "6", "untagged_ports": "4",
			"forbidden_ports": "7", "advertise_state": true,
		}},
		{"/api/ports", map[string]any{
			"portID": "4", "pvid": float64(300), "ingressFilter": true, "acceptFrameType": "acceptAll",
		}},
		{"/api/customize_vlan", map[string]any{
			"vlanID": float64(20), "vlanName": "Office", "tagged_ports": "5", "untagged_ports": "",
			"forbidden_ports": "6", "advertise_state": false,
		}},
	}
	fixture.applyLayer2Write = func(method, path string, row map[string]any) bool {
		i := fixture.writes - 1
		if admission, ok := fixture.portChanges["acceptFrameType"]; ok {
			want[1].row["acceptFrameType"] = admission
		}
		if ingress, ok := fixture.portChanges["ingressFilter"]; ok {
			want[1].row["ingressFilter"] = ingress
		}
		if i >= len(want) || method != http.MethodPatch || path != want[i].path || !reflect.DeepEqual(row, want[i].row) {
			t.Errorf("unexpected native write %d: %s %s %+v", i+1, method, path, row)
			return false
		}
		return i != 2 || applySourceRemoval
	}
	fixture.mu.Unlock()
	members, empty, destination := []string{"4"}, []string{}, 300
	ops := []changeset.Operation[switches.Mutation]{
		{Step: 1, Mutation: switches.Mutation{Resource: "vlan", Action: "update", VLAN: &switches.VLANIntent{ID: 300, Untagged: &members}}},
		{Step: 2, Mutation: switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "4", PVID: &destination}}},
		{Step: 3, Mutation: switches.Mutation{Resource: "vlan", Action: "update", VLAN: &switches.VLANIntent{ID: 20, Untagged: &empty}}},
	}
	return conn, fixture, ops
}
