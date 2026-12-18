package switchcli

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/cavanaug/switchctl/internal/switches"
)

type testLoopProtection struct{}

func (testLoopProtection) LoopProtection(context.Context) (switches.LoopStatus, error) {
	return switches.LoopStatus{Mode: "enabled on \"edge\" ports", Interval: "5 seconds", Recovery: "10\tseconds"}, nil
}

func TestShowLoopProtectionDisplaysUnquotedValues(t *testing.T) {
	var out bytes.Buffer
	c := console{out: &out, device: &switches.Connection{
		Session: testReadOnlySwitch{}, Services: switches.Services{Loop: testLoopProtection{}},
	}}
	if err := c.execute(t.Context(), []string{"show", "loop-protection"}); err != nil {
		t.Fatal(err)
	}
	const want = "Loop protection: enabled on \"edge\" ports\nDetection interval: 5 seconds\nRecovery time: 10\\tseconds\n"
	if got := out.String(); got != want {
		t.Fatalf("show loop-protection:\n%s\nwant:\n%s", got, want)
	}
}

type testBPDUPassthrough struct{}

func (testBPDUPassthrough) BPDUPassthrough(context.Context) ([]switches.BPDUPassthroughPort, error) {
	return []switches.BPDUPassthroughPort{{Port: "1", Enabled: true}, {Port: "2"}}, nil
}

func TestConsoleShowsBPDUPassthroughWhenSupported(t *testing.T) {
	const command = "show spanning-tree bpdu-passthrough"
	var out bytes.Buffer
	c := console{out: &out, device: &switches.Connection{Session: testReadOnlySwitch{}}}
	words := strings.Fields(command)
	if err := c.execute(t.Context(), words); err == nil || !strings.Contains(err.Error(), "not implemented") {
		t.Fatalf("unsupported command returned %v", err)
	}

	c.device.BPDUPassthroughRead = testBPDUPassthrough{}
	if err := c.execute(t.Context(), words); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(strings.Fields(out.String()), " "); got != "Port BPDU passthrough 1 enabled 2 disabled" {
		t.Fatalf("unexpected BPDU passthrough table:\n%s", &out)
	}

	out.Reset()
	if err := c.execute(t.Context(), []string{"show", "capabilities", "all"}); err != nil {
		t.Fatal(err)
	}
	for line := range strings.SplitSeq(out.String(), "\n") {
		if strings.Join(strings.Fields(line), " ") == command+" Available" {
			return
		}
	}
	t.Fatalf("missing capability in:\n%s", &out)
}

type testBPDUWriter struct {
	testBPDUPassthrough
	calls    []bool
	live     []string
	expected []switches.BPDUPassthroughPort
}

func (f *testBPDUWriter) MutateBPDUPassthrough(_ context.Context, intent switches.BPDUPassthroughIntent, apply bool) (switches.Result, error) {
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	if intent.ExpectedLivePorts != nil {
		f.live = *intent.ExpectedLivePorts
	}
	f.expected = intent.Expected
	f.calls = append(f.calls, apply)
	return switches.Result{Changed: true}, nil
}

func TestConsoleStagesBPDUPassthroughDisablement(t *testing.T) {
	var out bytes.Buffer
	f := &testBPDUWriter{}
	c := console{out: &out, device: &switches.Connection{
		Session: testReadOnlySwitch{}, Services: switches.Services{BPDUPassthroughRead: f, BPDUPassthroughWrite: f},
	}}
	for _, command := range []string{"configure session", "no spanning-tree bpdu-passthrough expected-live-ports 1,2", "show session-config diffs"} {
		if err := c.execute(t.Context(), strings.Fields(command)); err != nil {
			t.Fatalf("%s: %v", command, err)
		}
	}
	if len(f.calls) != 0 || !strings.Contains(out.String(), "Port 1 BPDU passthrough disabled") {
		t.Fatalf("unexpected staged result (calls %v): %s", f.calls, &out)
	}
	for _, command := range []string{"commit --dry-run", "commit"} {
		if err := c.execute(t.Context(), strings.Fields(command)); err != nil {
			t.Fatalf("%s: %v", command, err)
		}
	}
	if !slices.Equal(f.calls, []bool{false, true}) || !slices.Equal(f.live, []string{"1", "2"}) {
		t.Fatalf("unexpected native operation: apply flags %v, live ports %v", f.calls, f.live)
	}
	baseline, _ := f.BPDUPassthrough(t.Context())
	if !slices.Equal(f.expected, baseline) {
		t.Fatalf("native operation lost its original baseline: %+v", f.expected)
	}
}

func TestParseBPDUPassthroughEnable(t *testing.T) {
	for _, port := range []string{"", "2"} {
		request, handled, err := parseTopologyCommand(port, []string{"spanning-tree", "bpdu-passthrough"})
		if err != nil || !handled || request.BPDUPassthrough == nil ||
			request.BPDUPassthrough.Enabled == nil || !*request.BPDUPassthrough.Enabled {
			t.Fatalf("port %q: request=%+v handled=%t err=%v", port, request, handled, err)
		}
		target := request.BPDUPassthrough.Port
		if port == "" && target != nil || port != "" && (target == nil || *target != port) {
			t.Fatalf("port %q: wrong target %v", port, target)
		}
	}
}

func TestRSTPEnableAcceptsExplicitLivePorts(t *testing.T) {
	request, err := parseCommandMutation(strings.Fields("spanning-tree mode rstp expected-live-ports 7,24"))
	if err != nil || request.RSTP == nil || request.RSTP.Enabled == nil || !*request.RSTP.Enabled ||
		request.RSTP.ExpectedLivePorts == nil || !slices.Equal(*request.RSTP.ExpectedLivePorts, []string{"7", "24"}) {
		t.Fatalf("unexpected RSTP enable request: %+v, %v", request.RSTP, err)
	}
	for _, command := range []string{
		"spanning-tree mode rstp expected-live-ports 7,7",
		"spanning-tree mode rstp expected-live-ports",
	} {
		if _, err := parseCommandMutation(strings.Fields(command)); err == nil {
			t.Fatalf("accepted %q", command)
		}
	}
	for _, mode := range []string{"mstp", "none"} {
		request, err := parseCommandMutation(strings.Fields("spanning-tree mode " + mode + " expected-live-ports 7"))
		if err != nil || request.RSTP == nil || request.RSTP.Enabled == nil || *request.RSTP.Enabled != (mode == "mstp") ||
			request.RSTP.ExpectedLivePorts == nil || !slices.Equal(*request.RSTP.ExpectedLivePorts, []string{"7"}) {
			t.Fatalf("unexpected %s request: %+v, %v", mode, request.RSTP, err)
		}
	}
}

func TestRSTPPortOutputOmitsUnreportedAdminState(t *testing.T) {
	var out bytes.Buffer
	err := showRSTPPorts(&out, []switches.RSTPPortConfig{{
		Port: "8", Priority: 128, PathCost: 20000, PointToPoint: switches.RSTPPointToPointAuto,
	}})
	if err != nil || !strings.Contains(out.String(), "spanning-tree cost 20000") || strings.Contains(out.String(), "spanning-tree disable") {
		t.Fatalf("unexpected output for unknown administrative state: %q, %v", &out, err)
	}
	out.Reset()
	err = showRSTPPorts(&out, []switches.RSTPPortConfig{{Port: "8", Enabled: new(false)}})
	if err != nil || !strings.Contains(out.String(), "\n spanning-tree disable\n") {
		t.Fatalf("unexpected output for disabled port: %q, %v", &out, err)
	}
}

func TestShowPortVLANsSimpleIsolationColumn(t *testing.T) {
	isolated := false
	ports := []switches.PortVLAN{
		{Port: "gi1"},
		{Port: "gi2", PVID: 10, Admission: "tagged", Isolated: &isolated},
	}
	for _, test := range []struct {
		name  string
		ports []switches.PortVLAN
		want  string
	}{
		{
			name:  "missing isolation omits column",
			ports: ports[:1],
			want:  "Port  PVID  Accepted frames\ngi1   -     \n",
		},
		{
			name:  "mixed isolation keeps missing value blank",
			ports: ports,
			want: "Port  PVID  Accepted frames  Isolated\n" +
				"gi1   -     " + strings.Repeat(" ", 17) + "\n" +
				"gi2   10    tagged           false\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			var out bytes.Buffer
			if err := showPortVLANs(&out, test.ports); err != nil {
				t.Fatal(err)
			}
			if got := out.String(); got != test.want {
				t.Fatalf("switchport table = %q, want %q", got, test.want)
			}
		})
	}
}
