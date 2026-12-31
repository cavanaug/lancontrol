package trendnetrest

import (
	"strconv"
	"testing"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestStockChangeSetVLANAndPVID(t *testing.T) {
	conn, fixture := newFirmwareFixture(t)
	checkChangeSetVLANAndPVID(t, conn, fixture)
}

func TestDraftChangeSetVLANAndPVID(t *testing.T) {
	for _, model := range draftFixtureModels {
		t.Run(model.model+"/"+model.firmware, func(t *testing.T) {
			profile := profileForFixture(t, model)
			if profile.writeBundle.path == "" {
				return // Demo-only route evidence does not qualify network writes.
			}
			conn, fixture := newFirmwareFixtureFor(t, profile, model.overrides(t), strconv.Itoa(model.total))
			checkChangeSetVLANAndPVID(t, conn, fixture)
		})
	}
}

func checkChangeSetVLANAndPVID(t *testing.T, conn *switches.Connection, fixture *firmwareFixture) {
	t.Helper()
	if conn.ChangeSet == nil {
		t.Fatal("missing change-set service for the stock write bundle")
	}
	name, members, id := "Guest", []string{fixture.port}, 300
	ops := []changeset.Operation[switches.Mutation]{
		{Step: 1, Mutation: switches.Mutation{Resource: "vlan", Action: "create", VLAN: &switches.VLANIntent{ID: id, Name: &name, Untagged: &members}}},
		{Step: 2, Mutation: switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: fixture.port, PVID: &id}}},
	}
	preview, err := conn.ChangeSet.PreviewChangeSet(t.Context(), ops)
	if err != nil || fixture.count() != 0 || len(preview.Steps) != 2 {
		t.Fatalf("preview = %+v, %v, requests %d", preview, err, fixture.count())
	}
	result, err := conn.ChangeSet.CommitChangeSet(t.Context(), ops, &preview)
	if err != nil || fixture.count() != 3 || len(result.Steps) != 2 ||
		result.Steps[0].Status != "verified" || result.Steps[1].Status != "verified" {
		t.Fatalf("commit = %+v, %v, requests %d", result, err, fixture.count())
	}
	after := result.Steps[1].After.(switches.Interface)
	if after.PVID == nil || *after.PVID != id {
		t.Fatalf("PVID readback = %+v", after)
	}
}
