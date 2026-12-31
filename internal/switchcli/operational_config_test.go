package switchcli

import (
	"io"
	"slices"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestOperationalOnlyPortsDoNotProduceRunningConfig(t *testing.T) {
	conn := &switches.Connection{Session: testReadOnlySwitch{}, Services: switches.Services{
		Status:                testPortDescriptions{{Port: "eth0", Admin: "up", Enabled: new(true)}},
		StatusOperationalOnly: true,
		Counters:              testCounterSwitch{},
	}}
	s := NewLanConsole(conn, "fixture", nil, io.Discard, nil)
	defer s.Close()
	if !slices.Contains(s.Commands(), "show interfaces status") || !slices.Contains(s.Commands(), "show interfaces counters") {
		t.Fatal("operational status or counters were hidden")
	}
	d := s.RunningConfigDomain()
	if d.Show != nil || d.Export != nil || d.Preview != nil || slices.Contains(s.Commands(), "show running-config") {
		t.Fatal("operational-only ports incorrectly exposed running configuration")
	}
}
