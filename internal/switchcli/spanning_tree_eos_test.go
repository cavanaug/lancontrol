package switchcli

import (
	"bytes"
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

type spanningTreeEOSFixture struct {
	bridge switches.RSTPConfig
	ports  []switches.RSTPPortConfig
}

func (f spanningTreeEOSFixture) RSTPConfig(context.Context) (switches.RSTPConfig, error) {
	return f.bridge, nil
}

func (f spanningTreeEOSFixture) RSTPPorts(context.Context) ([]switches.RSTPPortConfig, error) {
	return f.ports, nil
}

func (spanningTreeEOSFixture) MutateRSTP(context.Context, switches.RSTPIntent, bool) (switches.Result, error) {
	panic("reading configuration must not invoke a writer")
}

func (spanningTreeEOSFixture) MutateRSTPPort(context.Context, switches.RSTPPortIntent, bool) (switches.Result, error) {
	panic("reading configuration must not invoke a writer")
}

func TestRunningSpanningTreeEOSRoundTrip(t *testing.T) {
	f := spanningTreeEOSFixture{
		bridge: switches.RSTPConfig{
			Enabled: true, Protocol: "rstp", Priority: 0, MaxAgeSeconds: 24,
			ForwardDelaySeconds: 16, TransmitHoldCount: 8, HelloTimeSeconds: 2,
		},
		ports: []switches.RSTPPortConfig{
			{Port: "1", Enabled: new(true), Priority: 0, PathCost: 20000, Edge: true, PointToPoint: switches.RSTPPointToPointYes},
			{Port: "2", Enabled: new(false), Priority: 64, PathCost: 2000, PointToPoint: switches.RSTPPointToPointNo},
			{Port: "3", Enabled: new(true), Priority: 128, PointToPoint: switches.RSTPPointToPointAuto},
			{Port: "4", Priority: 128, PathCost: 20000, PointToPoint: switches.RSTPPointToPointYes},
			{Port: "5", Enabled: new(true), Priority: 128, PathCost: 20000},
		},
	}
	services := switches.Services{
		RSTPConfigRead: f, RSTPConfigWrite: f, RSTPBridgeWrite: true, RSTPProtocolWrite: true,
		RSTPPortRead: f, RSTPPortWrite: f,
	}
	got := renderSpanningTreeEOS(t, services)
	for _, block := range []string{
		"spanning-tree mode rstp\nspanning-tree priority 0\nspanning-tree max-age 24\nspanning-tree forward-time 16\nspanning-tree bpdu tx hold-count 8\n",
		"interface 1\n   spanning-tree cost 20000\n   spanning-tree port-priority 0\n   spanning-tree portfast edge\n   spanning-tree link-type point-to-point\n",
		"interface 2\n   spanning-tree cost 2000\n   spanning-tree port-priority 64\n   no spanning-tree portfast\n   spanning-tree link-type shared\n",
		"interface 3\n   spanning-tree port-priority 128\n   no spanning-tree portfast\n   no spanning-tree link-type\n!\n",
		"interface 5\n   spanning-tree cost 20000\n   spanning-tree port-priority 128\n   no spanning-tree portfast\n!\n",
	} {
		if !strings.Contains(got, block) {
			t.Errorf("missing block %q in:\n%s", block, got)
		}
	}
	for _, text := range []string{"interface 4\n", "spanning-tree hello-time ", "spanning-tree disable", "spanning-tree link-type auto"} {
		if strings.Contains(got, text) {
			t.Errorf("unqualified command or interface %q in:\n%s", text, got)
		}
	}

	var bridge switches.RSTPConfig
	ports := map[string]switches.RSTPPortConfig{}
	port := ""
	for line := range strings.SplitSeq(got, "\n") {
		switch {
		case line == "!":
			port = ""
		case strings.HasPrefix(line, "interface "):
			port = strings.TrimPrefix(line, "interface ")
			ports[port] = switches.RSTPPortConfig{Port: port, Enabled: new(true), Priority: 16, PathCost: 100, Edge: true}
		default:
			command := strings.TrimSpace(line)
			if !strings.HasPrefix(command, "spanning-tree ") && !strings.HasPrefix(command, "no spanning-tree ") {
				continue
			}
			req, handled, err := parseTopologyCommand(port, strings.Fields(command))
			if !handled || err != nil {
				t.Fatalf("rendered command %q in interface %q cannot be edited: %v", command, port, err)
			}
			if port == "" {
				bridge = req.RSTP.Overlay(bridge)
			} else {
				ports[port] = req.RSTPPort.Overlay(ports[port])
			}
		}
	}
	wantBridge := f.bridge
	wantBridge.HelloTimeSeconds = 0
	if bridge != wantBridge {
		t.Errorf("round-trip bridge = %+v, want %+v", bridge, wantBridge)
	}
	wantPorts := map[string]switches.RSTPPortConfig{
		"1": f.ports[0],
		"2": {Port: "2", Enabled: new(true), Priority: 64, PathCost: 2000, PointToPoint: switches.RSTPPointToPointNo},
		"3": {Port: "3", Enabled: new(true), Priority: 128, PathCost: 100, PointToPoint: switches.RSTPPointToPointAuto},
		"5": f.ports[4],
	}
	if !reflect.DeepEqual(ports, wantPorts) {
		t.Errorf("round-trip ports = %+v, want %+v", ports, wantPorts)
	}
}

func TestRunningSpanningTreeEOSOmitsUnqualifiedSettings(t *testing.T) {
	for _, tt := range []struct {
		name           string
		enabled        bool
		protocol       string
		modeWritable   bool
		tuningWritable bool
		mode           string
	}{
		{"read-only RSTP", true, "rstp", false, false, "rstp"},
		{"mode-only RSTP", true, "rstp", true, false, "rstp"},
		{"MSTP with inactive RSTP port settings", true, "mstp", true, true, "mstp"},
		{"disabled MSTP", false, "mstp", true, true, "none"},
		{"legacy STP", true, "stp", true, true, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := spanningTreeEOSFixture{
				bridge: switches.RSTPConfig{
					Enabled: tt.enabled, Protocol: tt.protocol, Priority: 4096, MaxAgeSeconds: 24,
					ForwardDelaySeconds: 16, TransmitHoldCount: 8, HelloTimeSeconds: 2,
				},
				ports: []switches.RSTPPortConfig{{Port: "1", Enabled: new(true), Priority: 128, PathCost: 20000, Edge: true}},
			}
			services := switches.Services{RSTPConfigRead: f, RSTPPortRead: f}
			if tt.modeWritable {
				services.RSTPConfigWrite = f
			}
			if tt.tuningWritable {
				services.RSTPPortWrite = f
				services.RSTPBridgeWrite, services.RSTPProtocolWrite = true, true
			}
			var commands []string
			for line := range strings.SplitSeq(renderSpanningTreeEOS(t, services), "\n") {
				if line != "" && line != "end" && !strings.HasPrefix(line, "!") {
					commands = append(commands, strings.TrimSpace(line))
				}
			}
			var want []string
			if tt.mode != "" {
				want = []string{"spanning-tree mode " + tt.mode}
			}
			if !reflect.DeepEqual(commands, want) {
				t.Fatalf("got commands %q, want %q", commands, want)
			}
		})
	}
}

func renderSpanningTreeEOS(t *testing.T, services switches.Services) string {
	t.Helper()
	var view configurationView
	for _, read := range runningSpanningTreeConfigSources(services) {
		if err := read(t.Context(), &view); err != nil {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	if err := view.show(&out, "", ""); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestSpanningTreeEOSAliases(t *testing.T) {
	for _, tt := range []struct {
		port string
		line string
		want switches.Mutation
	}{
		{"", "spanning-tree BPDU TX HOLD-COUNT 8", switches.Mutation{
			Action: "update", Resource: "rstp", RSTP: &switches.RSTPIntent{TransmitHoldCount: new(8)},
		}},
		{"", "spanning-tree transmit-hold-count 8", switches.Mutation{
			Action: "update", Resource: "rstp", RSTP: &switches.RSTPIntent{TransmitHoldCount: new(8)},
		}},
		{"", "spanning-tree hello-time 2", switches.Mutation{
			Action: "update", Resource: "rstp", RSTP: &switches.RSTPIntent{HelloTimeSeconds: new(2)},
		}},
		{"3", "no spanning-tree LINK-TYPE", switches.Mutation{
			Action: "update", Resource: "rstp_ports", RSTPPort: &switches.RSTPPortIntent{
				Port: "3", PointToPoint: new(switches.RSTPPointToPointAuto),
			},
		}},
		{"3", "spanning-tree link-type auto", switches.Mutation{
			Action: "update", Resource: "rstp_ports", RSTPPort: &switches.RSTPPortIntent{
				Port: "3", PointToPoint: new(switches.RSTPPointToPointAuto),
			},
		}},
	} {
		t.Run(tt.line, func(t *testing.T) {
			got, handled, err := parseTopologyCommand(tt.port, strings.Fields(tt.line))
			if err != nil || !handled || !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("%q: got %+v (handled = %v, err = %v), want %+v", tt.line, got, handled, err, tt.want)
			}
		})
	}
	for _, tt := range []struct {
		port string
		line string
	}{
		{"", "spanning-tree bpdu tx hold-count"},
		{"", "spanning-tree bpdu tx hold-count 8 extra"},
		{"", "no spanning-tree bpdu tx hold-count"},
		{"3", "spanning-tree bpdu tx hold-count 8"},
		{"", "no spanning-tree link-type"},
		{"3", "no spanning-tree link-type shared"},
	} {
		t.Run(tt.line, func(t *testing.T) {
			if _, handled, err := parseTopologyCommand(tt.port, strings.Fields(tt.line)); err == nil || !handled {
				t.Fatalf("%q should be recognized and rejected; handled = %v, err = %v", tt.line, handled, err)
			}
		})
	}
}
