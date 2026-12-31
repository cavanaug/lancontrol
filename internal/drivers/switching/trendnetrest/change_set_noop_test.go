package trendnetrest

import (
	"errors"
	"strconv"
	"testing"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestStockChangeSetReplaysProtectedAndNonstaticVLANs(t *testing.T) {
	for _, tc := range []struct {
		name   string
		intent switches.VLANIntent
	}{
		{"protected declaration", switches.VLANIntent{ID: 1, Name: new("Default")}},
		{"protected full update", switches.VLANIntent{
			ID: 1, Name: new("Default"), Tagged: new([]string{}),
			Untagged: new([]string{"10", "9", "8", "7", "6", "5", "4", "3", "2", "1"}),
		}},
		{"nonstatic update", switches.VLANIntent{ID: 50, Name: new("Learned-50"), Untagged: new([]string{"2"})}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, f := newFirmwareFixture(t)
			f.mu.Lock()
			f.vlanStatus = map[int]string{50: "Dynamic"}
			f.vlans[50]["vlanName"] = "Learned-50"
			f.mu.Unlock()

			req := switches.Mutation{Resource: "vlan", Action: "update", VLAN: &tc.intent}
			ops := []changeset.Operation[switches.Mutation]{{Step: 1, Mutation: req}}
			checkUnchangedStockChangeSet(t, conn, f, ops)

			if _, err := conn.Mutate(t.Context(), req, true); !errors.Is(err, switches.ErrConflict) || f.count() != 0 {
				t.Fatalf("ordinary update = %v, writes = %d", err, f.count())
			}
		})
	}
}

func TestStockChangeSetReplaysAllInterfaceAdminStates(t *testing.T) {
	conn, f := newFirmwareFixtureFor(t, profiles[0], nil, "t8")
	f.mu.Lock()
	f.logicalOccupied = true
	f.portChanges["description"] = "Existing trunk (native)"
	f.portChanges["enable"] = false
	f.mu.Unlock()

	ops := make([]changeset.Operation[switches.Mutation], 0, 19)
	for i := 1; i <= 10; i++ {
		ops = append(ops, stockInterfaceOperation(len(ops)+1, switches.InterfaceIntent{
			Port: strconv.Itoa(i), Enabled: new(i != 9),
		}))
	}
	for i := 1; i <= 8; i++ {
		ops = append(ops, stockInterfaceOperation(len(ops)+1, switches.InterfaceIntent{
			Port: "t" + strconv.Itoa(i), Enabled: new(i != 8),
		}))
	}
	ops = append(ops, stockInterfaceOperation(len(ops)+1, switches.InterfaceIntent{
		Port: "t8", Description: new("Existing trunk (native)"),
	}))
	checkUnchangedStockChangeSet(t, conn, f, ops)
}

func TestStockChangeSetNoopExceptionsStillRejectWrites(t *testing.T) {
	for _, tc := range []struct {
		name   string
		req    switches.Mutation
		change func(*firmwareFixture)
		want   error
	}{
		{"protected rename", switches.Mutation{Resource: "vlan", Action: "update",
			VLAN: &switches.VLANIntent{ID: 1, Name: new("Other")}}, nil, switches.ErrConflict},
		{"protected membership", switches.Mutation{Resource: "vlan", Action: "update",
			VLAN: &switches.VLANIntent{ID: 1, Untagged: new([]string{"1"})}}, nil, switches.ErrConflict},
		{"protected delete", switches.Mutation{Resource: "vlan", Action: "delete",
			VLAN: &switches.VLANIntent{ID: 1}}, nil, switches.ErrConflict},
		{"stale protected baseline", switches.Mutation{Resource: "vlan", Action: "update",
			VLAN: &switches.VLANIntent{ID: 1, Name: new("Default"), Expected: &switches.VLAN{ID: 1, Name: "Other"}}}, nil, switches.ErrConflict},
		{"nonstatic rename", switches.Mutation{Resource: "vlan", Action: "update",
			VLAN: &switches.VLANIntent{ID: 50, Name: new("Other")}}, nil, switches.ErrConflict},
		{"nonstatic delete", switches.Mutation{Resource: "vlan", Action: "delete",
			VLAN: &switches.VLANIntent{ID: 50}}, nil, switches.ErrConflict},
		{"logical admin change", stockInterfaceOperation(0, switches.InterfaceIntent{
			Port: "t8", Enabled: new(false),
		}).Mutation, nil, switches.ErrUnsupported},
		{"logical description change", stockInterfaceOperation(0, switches.InterfaceIntent{
			Port: "t8", Description: new("Other"),
		}).Mutation, nil, switches.ErrUnsupported},
		{"unknown logical admin", stockInterfaceOperation(0, switches.InterfaceIntent{
			Port: "t8", Enabled: new(false),
		}).Mutation, func(f *firmwareFixture) { f.portChanges["enable"] = nil }, switches.ErrUnsupported},
		{"unknown logical description", stockInterfaceOperation(0, switches.InterfaceIntent{
			Port: "t8", Description: new(""),
		}).Mutation, func(f *firmwareFixture) { f.portChanges["description"] = nil }, switches.ErrUnsupported},
		{"stale logical description baseline", stockInterfaceOperation(0, switches.InterfaceIntent{
			Port: "t8", Description: new("Unassigned"), ExpectedDescription: new("Other"),
		}).Mutation, nil, switches.ErrConflict},
		{"force logical noop", stockInterfaceOperation(0, switches.InterfaceIntent{
			Port: "t8", Enabled: new(true), Force: true,
		}).Mutation, nil, switches.ErrUnsupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, f := newFirmwareFixtureFor(t, profiles[0], nil, "t8")
			f.mu.Lock()
			f.vlanStatus = map[int]string{50: "Dynamic"}
			if tc.change != nil {
				tc.change(f)
			}
			f.mu.Unlock()
			ops := []changeset.Operation[switches.Mutation]{
				{Step: 1, Mutation: switches.Mutation{Resource: "vlan", Action: "create",
					VLAN: &switches.VLANIntent{ID: 300, Name: new("Guest")}}},
				{Step: 2, Mutation: tc.req},
			}
			if _, err := conn.ChangeSet.PreviewChangeSet(t.Context(), ops); !errors.Is(err, tc.want) || f.count() != 0 {
				t.Fatalf("preview = %v, writes = %d", err, f.count())
			}
			result, err := conn.ChangeSet.CommitChangeSet(t.Context(), ops, nil)
			if !errors.Is(err, tc.want) || result.Attempted || f.count() != 0 || len(result.Steps) != 2 ||
				result.Steps[0].Status != "not_attempted" || result.Steps[1].Status != "failed_before_write" {
				t.Fatalf("commit = %+v, %v, writes = %d", result, err, f.count())
			}
		})
	}
}

func stockInterfaceOperation(step int, intent switches.InterfaceIntent) changeset.Operation[switches.Mutation] {
	return changeset.Operation[switches.Mutation]{Step: step, Mutation: switches.Mutation{
		Resource: "interface", Action: "update", Interface: &intent,
	}}
}

func checkUnchangedStockChangeSet(t *testing.T, conn *switches.Connection, f *firmwareFixture, ops []changeset.Operation[switches.Mutation]) {
	t.Helper()
	preview, err := conn.ChangeSet.PreviewChangeSet(t.Context(), ops)
	if err != nil || f.count() != 0 || len(preview.Steps) != len(ops) {
		t.Fatalf("preview = %+v, %v, writes = %d", preview, err, f.count())
	}
	result, err := conn.ChangeSet.CommitChangeSet(t.Context(), ops, &preview)
	if err != nil || result.Attempted || f.count() != 0 || len(result.Steps) != len(ops) {
		t.Fatalf("commit = %+v, %v, writes = %d", result, err, f.count())
	}
	for i, step := range result.Steps {
		if preview.Steps[i].Status != "unchanged" || step.Status != "unchanged" || step.Before == nil || step.After == nil {
			t.Errorf("step %d: preview = %+v, commit = %+v", ops[i].Step, preview.Steps[i], step)
		}
	}
}
