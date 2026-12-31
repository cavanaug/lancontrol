package trendnetedge

import (
	"fmt"
	"testing"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestChangeSetEdgeSmartMembershipThenPVID(t *testing.T) {
	for _, ports := range []int{5, 8} {
		t.Run(fmt.Sprint(ports), func(t *testing.T) {
			f, target := newFixture(t, ports)
			conn := openFixture(t, target)
			if conn.ChangeSet == nil {
				t.Fatal("missing EdgeSmart change-set service")
			}
			name, tagged, pvid := "video", []string{"5"}, 20
			ops := []changeset.Operation[switches.Mutation]{
				{Step: 1, Mutation: switches.Mutation{Resource: "vlan", Action: "create", VLAN: &switches.VLANIntent{ID: 20, Name: &name, Tagged: &tagged}}},
				{Step: 2, Mutation: switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "5", PVID: &pvid}}},
			}
			preview, err := conn.ChangeSet.PreviewChangeSet(t.Context(), ops)
			f.mu.Lock()
			writes := f.writes
			f.mu.Unlock()
			if err != nil || writes != 0 || len(preview.Steps) != 2 {
				t.Fatalf("preview = %+v, %v, writes %d", preview, err, writes)
			}
			result, err := conn.ChangeSet.CommitChangeSet(t.Context(), ops, &preview)
			f.mu.Lock()
			writes = f.writes
			f.mu.Unlock()
			if err != nil || writes != 2 || len(result.Steps) != 2 ||
				result.Steps[0].Status != "verified" || result.Steps[1].Status != "verified" {
				t.Fatalf("commit = %+v, %v, writes %d", result, err, writes)
			}
			after := result.Steps[1].After.(switches.Interface)
			if after.PVID == nil || *after.PVID != pvid {
				t.Fatalf("PVID did not match: %+v", after)
			}
		})
	}
}
