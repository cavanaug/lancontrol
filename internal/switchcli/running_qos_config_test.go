package switchcli

import (
	"bytes"
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

type runningQoSFixture []switches.PortQoS

func (f runningQoSFixture) PortQoS(context.Context) ([]switches.PortQoS, error) {
	return f, nil
}

func (runningQoSFixture) StormControl(context.Context) ([]switches.StormControl, error) {
	return []switches.StormControl{{
		Port: "1", BroadcastKbps: 1000, UnknownMulticastKbps: 2000, UnknownUnicastKbps: 3000,
	}}, nil
}

func TestRunningQoSConfigEmitsQualifiedPortCommands(t *testing.T) {
	fixture := runningQoSFixture{
		{Port: "1", COS: 0},
		{Port: "2", COS: 7, Trust: true},
		{Port: "3", COS: 8},
		{Port: "4", COS: -1, Trust: true},
		{Port: "invalid port", COS: 3},
		{COS: 4},
	}
	writer := &layer2Fixture{}
	global := &advancedQoSTestDevice{baseline: switches.QoSGlobal{
		Enabled: true, TrustMode: switches.QoSTrustCoSDSCP, Scheduler: switches.QoSSchedulerWRR,
	}}
	read := runningQoSConfigSource(switches.Services{
		PortQoSRead: fixture, PortQoSWrite: writer,
		QoSGlobalRead: global, QoSGlobalWrite: global,
		StormControlRead: fixture, StormControlWrite: writer,
	})
	if read == nil {
		t.Fatal("missing port QoS configuration source")
	}
	view := configurationView{ports: map[string]switches.Interface{
		"1": {Port: "1", Description: new("Lobby")},
	}}
	if err := read(t.Context(), &view); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := view.show(&out, "", ""); err != nil {
		t.Fatal(err)
	}
	want := `!
interface 1
   description Lobby
   qos cos 0
   no qos trust
!
interface 2
   qos cos 7
!
interface 3
   no qos trust
!
end
`
	if got := out.String(); got != want {
		t.Fatalf("running QoS configuration:\n%s\nwant:\n%s", got, want)
	}

	var gotIntents []switches.PortQoSIntent
	var port string
	for line := range strings.SplitSeq(out.String(), "\n") {
		switch line := strings.TrimSpace(line); {
		case strings.HasPrefix(line, "interface "):
			port = strings.TrimPrefix(line, "interface ")
		case strings.HasPrefix(line, "qos "), strings.HasPrefix(line, "no qos "):
			mutation, handled, err := parsePortPolicy(port, strings.Fields(line))
			if err != nil || !handled || mutation.Resource != "qos_ports" || mutation.Action != "update" || mutation.PortQoS == nil {
				t.Fatalf("could not parse port QoS intent for %q on %s: %+v, %v", line, port, mutation, err)
			}
			gotIntents = append(gotIntents, *mutation.PortQoS)
		}
	}
	wantIntents := []switches.PortQoSIntent{
		{Port: "1", COS: new(0)},
		{Port: "1", Trust: new(false)},
		{Port: "2", COS: new(7)},
		{Port: "3", Trust: new(false)},
	}
	if !reflect.DeepEqual(gotIntents, wantIntents) {
		t.Errorf("parsed QoS intents = %+v; want %+v", gotIntents, wantIntents)
	}
}

func TestRunningQoSConfigRequiresReadAndWrite(t *testing.T) {
	for _, tc := range []struct {
		name     string
		services switches.Services
	}{
		{"read-only", switches.Services{PortQoSRead: runningQoSFixture{{Port: "1", COS: 5}}}},
		{"write-only", switches.Services{PortQoSWrite: &layer2Fixture{}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if runningQoSConfigSource(tc.services) != nil {
				t.Fatal("QoS configuration source requires both read and write")
			}
		})
	}
}
