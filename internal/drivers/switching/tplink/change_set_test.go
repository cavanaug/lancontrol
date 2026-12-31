package tplink

import (
	"errors"
	"testing"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestChangeSetTPLinkVLANAndPVID(t *testing.T) {
	f := newWriteFixture(t)
	service := f.connection.ChangeSet
	if service == nil {
		t.Fatal("missing TL-SG108E change-set service")
	}
	name, ports, pvid := "Lab", []string{"2"}, 42
	ops := []changeset.Operation[switches.Mutation]{
		{Step: 1, Mutation: switches.Mutation{Resource: "vlan", Action: "create", VLAN: &switches.VLANIntent{ID: 42, Name: &name, Untagged: &ports}}},
		{Step: 2, Mutation: switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "2", PVID: &pvid}}},
	}
	preview, err := service.PreviewChangeSet(t.Context(), ops)
	if err != nil || f.writeCount() != 0 || len(preview.Steps) != 2 {
		t.Fatalf("preview = %+v, %v, writes %d", preview, err, f.writeCount())
	}
	result, err := service.CommitChangeSet(t.Context(), ops, &preview)
	if err != nil || f.writeCount() != 2 || len(result.Steps) != 2 || result.Steps[1].Status != "verified" {
		t.Fatalf("commit = %+v, %v, writes %d", result, err, f.writeCount())
	}
	if after := result.Steps[1].After.(switches.Interface); after.PVID == nil || *after.PVID != 42 {
		t.Fatalf("commit did not verify PVID: %+v", after)
	}
}

func TestChangeSetTPLinkRejectsUnqualifiedLaterStepBeforeWriting(t *testing.T) {
	f := newWriteFixture(t)
	service := f.connection.ChangeSet
	if service == nil {
		t.Fatal("missing TL-SG108E change-set service")
	}
	name, ports, pvid := "Lab", []string{"2"}, 43
	ops := []changeset.Operation[switches.Mutation]{
		{Step: 1, Mutation: switches.Mutation{Resource: "vlan", Action: "create", VLAN: &switches.VLANIntent{ID: 42, Name: &name, Untagged: &ports}}},
		{Step: 2, Mutation: switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "2", PVID: &pvid}}},
	}
	result, err := service.CommitChangeSet(t.Context(), ops, nil)
	if !errors.Is(err, switches.ErrConflict) || f.writeCount() != 0 || result.Attempted ||
		len(result.Steps) != 2 || result.Steps[0].Status != "not_attempted" || result.Steps[1].Status != "failed_before_write" {
		t.Fatalf("commit = %+v, %v, writes %d", result, err, f.writeCount())
	}
}
