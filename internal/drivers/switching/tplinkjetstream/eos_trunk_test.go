package tplinkjetstream

import (
	"testing"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestReplayTrunkClearsOnlyRequestedPortMembership(t *testing.T) {
	fixture := replayFixture{t: t, responses: sg2008(t), expected: []replayRequest{
		{replayVLANPath, []byte(`{"operation":"update","new":[{"key":20,"vlanid":20,"name":"lab","member1":"1/0/4","member2":"1/0/7"}]}`)},
	}}
	replay := fixture.mutator()
	want := switches.TrunkVLAN{Port: "1/0/8", Native: 1, Allowed: []int{1}}
	ops := []changeset.Operation[switches.Mutation]{{Step: 2, Mutation: switches.Mutation{
		Resource: "trunk_vlan", Action: "update", TrunkVLAN: &want,
	}}}
	for i, status := range []string{"verified", "unchanged"} {
		preview, err := replay.PreviewChangeSet(t.Context(), ops)
		if err != nil || fixture.writes != i {
			t.Fatalf("attempt %d preview: %v, writes=%d", i, err, fixture.writes)
		}
		result, err := replay.CommitChangeSet(t.Context(), ops, &preview)
		if err != nil || fixture.writes != 1 || result.Attempted != (i == 0) {
			t.Fatalf("attempt %d commit: %+v, %v, writes=%d", i, result, err, fixture.writes)
		}
		if len(result.Steps) != 1 || result.Steps[0].Status != status {
			t.Fatalf("attempt %d: want %s, got %+v", i, status, result.Steps)
		}
		if after, ok := result.Steps[0].After.(switches.TrunkVLAN); !ok || !after.Equal(want) {
			t.Fatalf("attempt %d: readback did not match intent: %+v", i, result.Steps[0].After)
		}
	}
}
