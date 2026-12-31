package trendnetedge_test

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/cavanaug/lancontrol/internal/drivers/switching/trendnetedge"
	"github.com/cavanaug/lancontrol/internal/switchclient"
)

func TestConfiguredLAGInventory(t *testing.T) {
	tests := []struct {
		name     string
		ports    int
		slots    int
		enabled  int
		list     string
		fallback bool
		wantJSON string
	}{
		{name: "five-port profile", ports: 5, slots: 1, enabled: 1,
			list: "['00011']", wantJSON: `[{"lag_id":"po1","members":["4","5"],"mode":"static"}]`},
		{name: "eight-port profile with unused first slot", ports: 8, slots: 2, enabled: 1,
			list: "['00000000','00000011']", wantJSON: `[{"lag_id":"po2","members":["7","8"],"mode":"static"}]`},
		{name: "globally disabled", ports: 5, slots: 1, enabled: 0,
			list: "['00011']", wantJSON: `[]`},
		{name: "empty slot", ports: 5, slots: 1, enabled: 1,
			list: "['00000']", wantJSON: `[]`},
		{name: "fallback", ports: 5, slots: 1, enabled: 1, fallback: true,
			list: "['00011']", wantJSON: `[{"lag_id":"po1","members":["4","5"],"mode":"static"}]`},
		{name: "wrong slot count", ports: 8, slots: 2, enabled: 1, list: "['00000011']"},
		{name: "wrong bitmap width", ports: 5, slots: 1, enabled: 1, list: "['0011']"},
		{name: "invalid bitmap in fallback", ports: 5, slots: 1, enabled: 1, fallback: true, list: "['0001x']"},
		{name: "invalid bitmap while disabled", ports: 5, slots: 1, enabled: 0, list: "['0001x']"},
		{name: "invalid global flag", ports: 5, slots: 1, enabled: 2, list: "['00011']"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			target := trendnetedge.NewLAGFixture(t, tt.ports, tt.slots, tt.enabled, tt.list, tt.fallback)
			client, err := switchclient.Connect(t.Context(), switchclient.Config{
				Host: target, AllowHTTP: true, Username: "admin", Password: "test",
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)

			capabilities, err := client.Capabilities()
			if err != nil || !capabilities["lags"] {
				t.Fatalf("LAG capability = %v, %v", capabilities["lags"], err)
			}
			direct, directErr := client.LAGs(t.Context())
			snapshot, snapshotErr := client.Snapshot(t.Context())
			if tt.wantJSON == "" {
				if !errors.Is(directErr, switchclient.ErrUnsupported) || !errors.Is(snapshotErr, switchclient.ErrUnsupported) {
					t.Fatalf("malformed LAG table errors: direct = %v, snapshot = %v", directErr, snapshotErr)
				}
				return
			}
			if directErr != nil || snapshotErr != nil {
				t.Fatalf("LAG read errors: direct = %v, snapshot = %v", directErr, snapshotErr)
			}
			for name, rows := range map[string][]switchclient.LAG{"direct": direct, "snapshot": snapshot.LAGs} {
				got, err := json.Marshal(rows)
				if err != nil || string(got) != tt.wantJSON {
					t.Errorf("%s LAGs = %s, %v; want %s", name, got, err, tt.wantJSON)
				}
			}
		})
	}
}
