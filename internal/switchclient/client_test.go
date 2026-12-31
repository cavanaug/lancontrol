package switchclient

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	model "github.com/cavanaug/lancontrol/internal/switches"
)

func TestDeviceMarksDraftQualificationInJSON(t *testing.T) {
	for _, draft := range []bool{false, true} {
		client := &Client{connection: &model.Connection{Session: legacyReaders{}, Draft: draft}}
		payload, err := json.Marshal(client.Device())
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]any
		if err := json.Unmarshal(payload, &fields); err != nil {
			t.Fatal(err)
		}
		marker, ok := fields["draft"]
		if ok != draft || draft && marker != true {
			t.Fatalf("Draft=%t produced %s", draft, payload)
		}
	}
}

type legacyReaders struct{}

func (legacyReaders) VLANs(context.Context) ([]model.VLAN, error) {
	return []model.VLAN{{ID: 42, Name: "Test", Tagged: []string{"g8"}}}, nil
}

func (legacyReaders) PortVLANs(context.Context) ([]model.PortVLAN, error) {
	return []model.PortVLAN{{Port: "g8", PVID: 1, Admission: "Tag-only"}}, nil
}

func (legacyReaders) Identity() model.Identity {
	return model.Identity{Brand: "Mock", Model: "Test", Firmware: "1"}
}

func (legacyReaders) Close() {}

func TestSnapshotNormalizesLegacyReadersAndGatesUnavailableOperations(t *testing.T) {
	driver := legacyReaders{}
	client := &Client{connection: &model.Connection{
		Session:  driver,
		Services: model.Services{VLAN: driver, PortVLAN: driver},
	}}
	ctx := context.Background()
	snapshot, err := client.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !snapshot.Capabilities["vlans"] || !snapshot.Capabilities["interfaces"] || snapshot.Capabilities["lags"] ||
		snapshot.Capabilities["vlan_write"] || snapshot.Capabilities["interface_write"] {
		t.Fatalf("wrong read or write capabilities: %v", snapshot.Capabilities)
	}
	if len(snapshot.VLANs) != 1 || snapshot.VLANs[0].Tagged[0] != "g8" || snapshot.VLANs[0].Untagged == nil ||
		snapshot.LAGs == nil || len(snapshot.LAGs) != 0 {
		t.Fatalf("unexpected inventory: %+v", snapshot.Inventory)
	}
	if len(snapshot.Interfaces) != 1 || snapshot.Interfaces[0].Port != "g8" ||
		snapshot.Interfaces[0].Admission != "tagged-only" || snapshot.Interfaces[0].Enabled != nil {
		t.Fatalf("unexpected interface fields: %+v", snapshot.Interfaces)
	}
	if _, err := client.LAGs(ctx); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("direct LAG read should be unsupported, got %v", err)
	}
	if _, err := client.Apply(ctx, Mutation{Resource: "vlan", Action: "delete", VLAN: &VLANIntent{ID: 42}}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("a console-only reader must not allow machine apply, got %v", err)
	}
}
