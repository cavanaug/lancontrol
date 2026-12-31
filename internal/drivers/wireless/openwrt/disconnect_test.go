package openwrt

import (
	"context"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/wireless"
)

type disconnectFixture struct {
	*wirelessFixtureRunner
	status, after, script string
}

func (f *disconnectFixture) RunTransaction(ctx context.Context, label, bootID, script string, readback func(context.Context, string)) (string, error) {
	if label != "Disconnect client" || bootID != mutationBootID {
		f.t.Fatalf("unexpected write target: %q, %q", label, bootID)
	}
	f.script = script
	if f.status == "disconnected" {
		for command, out := range f.outputs {
			if out == "associated" {
				f.outputs[command] = f.after
			}
		}
	}
	readback(ctx, f.status)
	return f.status, nil
}

func TestClientDisconnectChecksAssociationAndBan(t *testing.T) {
	for _, tc := range []struct {
		name, before, status, after, failure string
		apply                                bool
	}{
		{name: "preview", before: "associated"},
		{name: "verified", before: "associated", apply: true, status: "disconnected", after: "banned"},
		{name: "target absent", before: "absent", apply: true, failure: "conflict"},
		{name: "ban not read back", before: "associated", apply: true, status: "disconnected", after: "absent", failure: "apply_uncertain"},
		{name: "station moved before write", before: "associated", apply: true, status: "stale", failure: "conflict"},
		{name: "write failed", before: "associated", apply: true, status: "write_failed", failure: "apply_uncertain"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := wireless.ClientDisconnect{MAC: "02:00:5E:00:53:01", Interface: "ap-a"}
			f := &disconnectFixture{wirelessFixtureRunner: newReadFixture(t), status: tc.status, after: tc.after}
			f.outputs[clientBootCommand] = mutationBootID
			f.outputs[wlanMutationRuntimeCommand] = `{"radio0":{"up":true,"pending":false,"interfaces":[{"section":"sample","ifname":"ap-a","mode":"ap"}]}}`
			f.outputs["ubus -v list hostapd.ap-a"] = `	"del_client":{"addr":"String","reason":"Integer","deauth":"Boolean","ban_time":"Integer"}`
			normalized := wireless.ClientDisconnect{MAC: strings.ToLower(client.MAC), Interface: client.Interface}
			f.outputs[clientAssociationCommand(normalized)] = tc.before
			device := Device{session: f, identity: wireless.Device{Board: qualifiedBoard, Firmware: "25.12.6 r33311-981c978eff"}}
			request := wireless.Mutation{Version: 1, Operation: wireless.DisconnectClient, Client: &client}
			got, err := device.Mutate(t.Context(), request, tc.apply)
			if tc.failure != "" {
				assertMutationCode(t, err, tc.failure)
			} else if err != nil || got.Applied != tc.apply || !got.Changed || got.ClientDisconnect == nil ||
				*got.ClientDisconnect != normalized || got.ReconnectBlockSeconds != 60 {
				t.Fatalf("disconnect = %+v, %v", got, err)
			}
			if got.SavedConfigurationVerified || (f.script != "") != (tc.status != "") {
				t.Fatalf("unexpected persistence claim or attempted write: %+v, %q", got, f.script)
			}
			if f.script != "" {
				write := `ubus call hostapd.ap-a del_client '{"addr":"02:00:5e:00:53:01","deauth":true,"reason":5,"ban_time":60000}'`
				guard := strings.Index(f.script, `[ "$station" = associated ]`)
				if guard == -1 || strings.Index(f.script, write) <= guard || strings.Count(f.script, " del_client ") != 1 ||
					strings.Contains(f.script, "uci commit") {
					t.Fatalf("missing exact native target, guard, or single attempt:\n%s", f.script)
				}
			}
		})
	}
}
