package switchcli

import (
	"bytes"
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

type layer2Fixture struct {
	testReadOnlySwitch
	calls []bool
	got   switches.Mutation
}

func (*layer2Fixture) LLDPConfig(context.Context) (switches.LLDPConfig, error) {
	return switches.LLDPConfig{Enabled: true, AdvertisementIntervalSeconds: 30, HoldMultiplier: 4}, nil
}

func (*layer2Fixture) RSTPConfig(context.Context) (switches.RSTPConfig, error) {
	return switches.RSTPConfig{Protocol: "mstp", Priority: 32768}, nil
}

func (f *layer2Fixture) MutateRSTP(ctx context.Context, intent switches.RSTPIntent, apply bool) (switches.Result, error) {
	return f.Mutate(ctx, switches.Mutation{Resource: "rstp", RSTP: &intent}, apply)
}

func (*layer2Fixture) StormControl(context.Context) ([]switches.StormControl, error) {
	return []switches.StormControl{{Port: "4"}}, nil
}

func (*layer2Fixture) PortQoS(context.Context) ([]switches.PortQoS, error) {
	return []switches.PortQoS{{Port: "4", COS: 0}}, nil
}

func (*layer2Fixture) PortVLANs(context.Context) ([]switches.PortVLAN, error) {
	isolated := false
	return []switches.PortVLAN{{Port: "4", PVID: 1, Isolated: &isolated}}, nil
}

func (f *layer2Fixture) Mutate(_ context.Context, intent switches.Mutation, apply bool) (switches.Result, error) {
	f.calls = append(f.calls, apply)
	f.got = intent
	return switches.Result{Changed: true}, nil
}

func TestLayer2SessionCommands(t *testing.T) {
	for _, tc := range []struct {
		resource string
		commands []string
		diff     string
		verify   func(*testing.T, switches.Mutation)
	}{
		{"lldp", []string{"no lldp run", "lldp timer 20"}, "+no lldp run\n+lldp timer 20", func(t *testing.T, req switches.Mutation) {
			if i := req.LLDP; i == nil || i.Expected == nil || !i.Expected.Enabled ||
				i.Enabled == nil || *i.Enabled || i.AdvertisementIntervalSeconds == nil || *i.AdvertisementIntervalSeconds != 20 {
				t.Fatalf("unexpected LLDP intent: %+v", i)
			}
		}},
		{"storm_control", []string{"interface 4", "storm-control broadcast level kbps 32", "storm-control unknown-unicast level kbps 16"},
			"+ storm-control broadcast level kbps 32", func(t *testing.T, req switches.Mutation) {
				if i := req.StormControl; i == nil || i.Expected == nil || i.Expected.Port != "4" || *i.BroadcastKbps != 32 ||
					*i.UnknownUnicastKbps != 16 || i.UnknownMulticastKbps != nil {
					t.Fatalf("unexpected storm-control intent: %+v", i)
				}
			}},
		{"interface", []string{"interface 4", "no storm-control broadcast", "switchport isolated"}, "+ switchport isolated", func(t *testing.T, req switches.Mutation) {
			if i := req.Interface; i == nil || i.Expected == nil || *i.Expected.Isolated || !*i.Isolated {
				t.Fatalf("unexpected isolation intent: %+v", i)
			}
		}},
		{"qos_ports", []string{"interface 4", "qos cos 5"}, "+ qos cos 5", func(t *testing.T, req switches.Mutation) {
			if i := req.PortQoS; i == nil || i.Expected == nil || i.Expected.COS != 0 || *i.COS != 5 {
				t.Fatalf("unexpected QoS intent: %+v", i)
			}
		}},
		{"rstp", []string{"spanning-tree mode rstp"}, "+spanning-tree mode rstp", func(t *testing.T, req switches.Mutation) {
			i := req.RSTP
			if i == nil || i.Expected == nil || i.Expected.Enabled || i.Expected.Protocol != "mstp" ||
				i.Enabled == nil || !*i.Enabled || i.Protocol == nil || *i.Protocol != "rstp" {
				t.Fatalf("unexpected RSTP transition: %+v", i)
			}
		}},
	} {
		t.Run(tc.resource, func(t *testing.T) {
			f := &layer2Fixture{}
			device := &switches.Connection{Session: f, Services: switches.Services{
				PortVLAN: f, InterfaceWrite: f, PortIsolationWrite: true, LLDPRead: f, LLDPWrite: f,
				StormControlRead: f, StormControlWrite: f, PortQoSRead: f, PortQoSWrite: f,
				RSTPConfigRead: f, RSTPConfigWrite: f, RSTPBridgeWrite: true, RSTPProtocolWrite: true,
			}}
			device.BindStagedEdits()
			var out bytes.Buffer
			c := console{device: device, out: &out}
			commands := append([]string{"configure session test"}, tc.commands...)
			for _, command := range append(commands, "show session-config diffs", "commit --dry-run", "commit") {
				if err := c.execute(t.Context(), strings.Fields(command)); err != nil {
					t.Fatalf("%q: %v (%s)", command, err, out.String())
				}
			}
			if !strings.Contains(out.String(), tc.diff) || !reflect.DeepEqual(f.calls, []bool{false, true}) ||
				f.got.Resource != tc.resource || c.pending() {
				t.Fatalf("diff=%q calls=%v mutation=%+v", out.String(), f.calls, f.got)
			}
			tc.verify(t, f.got)
		})
	}
}
