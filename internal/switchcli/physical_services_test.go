package switchcli

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cavanaug/switchctl/internal/switches"
)

func TestPhysicalCommandsProduceTypedIntents(t *testing.T) {
	request, handled, err := parsePhysicalCommand("", strings.Fields("monitor session 2 source interface 4-5,7 rx"))
	if err != nil || !handled || request.Resource != "mirror_sessions" || request.Action != "update" ||
		request.Mirror == nil || request.Mirror.ID != 2 || request.Mirror.RXSourcePorts == nil ||
		!slices.Equal(*request.Mirror.RXSourcePorts, []string{"4", "5", "7"}) || request.Mirror.TXSourcePorts != nil ||
		request.Mirror.Enabled != nil || request.Mirror.DestinationPort != nil {
		t.Fatalf("RX source: %+v, handled=%t, err=%v", request.Mirror, handled, err)
	}
	request, handled, err = parsePhysicalCommand("", strings.Fields("monitor session 2 source 4"))
	if err != nil || !handled || request.Mirror.RXSourcePorts == nil || request.Mirror.TXSourcePorts == nil ||
		!slices.Equal(*request.Mirror.RXSourcePorts, []string{"4"}) || !slices.Equal(*request.Mirror.TXSourcePorts, []string{"4"}) {
		t.Fatalf("default direction: %+v, handled=%t, err=%v", request.Mirror, handled, err)
	}
	request, handled, err = parsePhysicalCommand("", strings.Fields("monitor session 2 destination 9"))
	if err != nil || !handled || request.Mirror.DestinationPort == nil || *request.Mirror.DestinationPort != "9" ||
		request.Mirror.RXSourcePorts != nil || request.Mirror.TXSourcePorts != nil || request.Mirror.DestinationIngress != nil {
		t.Fatalf("destination: %+v, handled=%t, err=%v", request.Mirror, handled, err)
	}
	request, handled, err = parsePhysicalCommand("", strings.Fields("no monitor session 2"))
	if err != nil || !handled || request.Mirror.Enabled == nil || *request.Mirror.Enabled {
		t.Fatalf("disable mirroring: %+v, handled=%t, err=%v", request.Mirror, handled, err)
	}
	for _, command := range []string{"poe disabled", "no poe disabled"} {
		request, handled, err = parsePhysicalCommand("4", strings.Fields(command))
		if err != nil || !handled || request.Resource != "poe_ports" || request.PoE == nil ||
			request.PoE.Port != "4" || request.PoE.Enabled == nil || *request.PoE.Enabled != strings.HasPrefix(command, "no ") {
			t.Fatalf("%s: %+v, handled=%t, err=%v", command, request.PoE, handled, err)
		}
	}
	request, handled, err = parsePhysicalCommand("4", strings.Fields("poe priority critical"))
	if err != nil || !handled || request.PoE == nil || request.PoE.Priority == nil ||
		*request.PoE.Priority != 3 || request.PoE.Enabled != nil || request.PoE.PowerLimitWatts != nil {
		t.Fatalf("PoE priority: %+v, handled=%t, err=%v", request.PoE, handled, err)
	}
	request, handled, err = parsePhysicalCommand("4", strings.Fields("poe limit 17 watts"))
	if err != nil || !handled || request.PoE == nil || request.PoE.PowerLimitWatts == nil ||
		*request.PoE.PowerLimitWatts != 17 || request.PoE.Enabled != nil || request.PoE.Priority != nil {
		t.Fatalf("PoE power limit: %+v, handled=%t, err=%v", request.PoE, handled, err)
	}
}

func TestPhysicalCommandsRejectInvalidModeAndSyntax(t *testing.T) {
	for _, tc := range []struct{ port, command string }{
		{"", "poe disabled"},
		{"4", "monitor session 1 destination 9"},
		{"", "monitor session 0 source 4"},
		{"", "monitor session 1 source 4 tx rx"},
		{"", "monitor session 1 source 4,4 tx"},
		{"", "monitor session 1 destination 8,9"},
		{"", "no monitor session 1 source 4"},
		{"4", "poe limit 0 watts"},
		{"4", "no poe limit"},
		{"4", "poe priority urgent"},
	} {
		if _, handled, err := parsePhysicalCommand(tc.port, strings.Fields(tc.command)); !handled || err == nil {
			t.Errorf("accepted %q in port mode %q: handled=%t err=%v", tc.command, tc.port, handled, err)
		}
	}
}

func TestPhysicalMirrorDraftWaitsForCompleteCandidate(t *testing.T) {
	device := &physicalConsoleFixture{mirroring: switches.MirrorSession{ID: 1}}
	c := physicalConsole(device)

	configurePhysicalForTest(t, c, "monitor session 1 destination 9")
	if !c.pending() {
		t.Fatal("incomplete mirror candidate must remain pending")
	}
	if err := c.plan.Check(t.Context()); !errors.Is(err, switches.ErrInvalidRequest) {
		t.Fatalf("incomplete check: %v", err)
	}
	if device.mirrorWrites[0].Enabled != nil {
		t.Fatal("incomplete destination edit enabled mirroring")
	}
	configurePhysicalForTest(t, c, "monitor session 1 source 5 rx")
	configurePhysicalForTest(t, c, "monitor session 1 source 6 tx")
	if handled, err := c.configurePhysical(t.Context(), strings.Fields("monitor session 2 destination 10")); !handled || err == nil {
		t.Fatalf("moved pending draft to a different slot: handled=%t err=%v", handled, err)
	}
	if len(device.mirrorWrites) != 1 {
		t.Fatal("staging attempted a mutation")
	}
	delta := c.plan.Change()
	if delta.AfterSettings == nil || !slices.Equal(*delta.AfterSettings, []string{
		"monitor session 1 destination 9", "monitor session 1 source 5 rx", "monitor session 1 source 6 tx",
	}) {
		t.Fatalf("mirror diff: %+v", delta)
	}
	if err := c.plan.Check(t.Context()); err != nil {
		t.Fatalf("complete check: %v", err)
	}
	if changed, err := c.plan.Apply(t.Context()); err != nil || !changed {
		t.Fatalf("apply complete: changed=%t err=%v", changed, err)
	}
	check, apply := device.mirrorWrites[1], device.mirrorWrites[2]
	if !reflect.DeepEqual(check, apply) || !slices.Equal(device.applies, []bool{false, false, true}) ||
		apply.Enabled == nil || !*apply.Enabled || apply.Expected == nil || !apply.Expected.Equal(device.mirroring) {
		t.Fatalf("check/apply did not use the same enabled candidate and original baseline: %+v, %+v", check, apply)
	}
}

func TestPhysicalMirrorDraftDoesNotMoveOtherDirections(t *testing.T) {
	before := switches.MirrorSession{ID: 1, Enabled: true, DestinationPort: "9", DestinationIngress: true,
		RXSourcePorts: []string{"4"}, TXSourcePorts: []string{"5"}}
	device := &physicalConsoleFixture{mirroring: before}
	c := physicalConsole(device)

	configurePhysicalForTest(t, c, "monitor session 1 source 6 rx")
	configurePhysicalForTest(t, c, "monitor session 1 destination 10")
	if err := c.plan.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	last := device.mirrorWrites[0]
	if last.TXSourcePorts != nil || last.DestinationIngress != nil || last.Expected == nil || !last.Expected.Equal(before) {
		t.Fatalf("edited directions or baseline that were not requested: %+v", last)
	}
	configurePhysicalForTest(t, c, "no monitor session 1")
	if err := c.plan.Check(t.Context()); err != nil {
		t.Fatalf("disable retained previous fields: %v", err)
	}
	configurePhysicalForTest(t, c, "monitor session 1 source 7 rx")
	if err := c.plan.Check(t.Context()); !errors.Is(err, switches.ErrInvalidRequest) {
		t.Fatalf("restored old destination after staged disable: %v", err)
	}
	configurePhysicalForTest(t, c, "monitor session 1 destination 10")
	if err := c.plan.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	last = device.mirrorWrites[len(device.mirrorWrites)-1]
	if last.TXSourcePorts == nil || len(*last.TXSourcePorts) != 0 ||
		last.DestinationIngress == nil || *last.DestinationIngress {
		t.Fatalf("restored old TX or destination ingress after staged disable: %+v", last)
	}
}

func TestPhysicalPoEDraftRetainsProtectedConfiguration(t *testing.T) {
	before := switches.PoEConfig{Port: "4", Enabled: true, PowerLimitMode: "manual", PowerLimitWatts: 17, Priority: 2, ScheduleProfile: "night"}
	device := &physicalConsoleFixture{poe: switches.PoEPort{PoEConfig: before}}
	c := physicalConsole(device)
	c.configMode, c.stagedTarget = "config-if", "interface 4"
	configurePhysicalForTest(t, c, "poe disabled")
	configurePhysicalForTest(t, c, "poe priority critical")
	configurePhysicalForTest(t, c, "poe limit 15 watts")
	delta := c.plan.Change()
	if delta.AfterSettings == nil || !slices.Equal(*delta.AfterSettings, []string{
		"interface 4", " poe disabled", " poe priority critical", " poe limit 15 watts",
	}) {
		t.Fatalf("PoE diff: %+v", delta)
	}
	if err := c.plan.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	if changed, err := c.plan.Apply(t.Context()); err != nil || !changed {
		t.Fatalf("PoE apply: changed=%t err=%v", changed, err)
	}
	for _, intent := range device.poeWrites {
		if intent.Expected == nil || *intent.Expected != before || intent.Enabled == nil || *intent.Enabled ||
			intent.Priority == nil || *intent.Priority != 3 || intent.PowerLimitWatts == nil || *intent.PowerLimitWatts != 15 {
			t.Fatalf("PoE did not preserve full baseline and merge all edits: %+v", intent)
		}
	}
}

func TestPhysicalShowSeparatesPoEAdministrativeAndEffectiveState(t *testing.T) {
	var out bytes.Buffer
	err := showPoEPorts(&out, []switches.PoEPort{{
		PoEConfig: switches.PoEConfig{Port: "4", Enabled: true, PowerLimitMode: "manual",
			PowerLimitWatts: 17, ScheduleProfile: "night"},
		Status: "Time-based off",
	}})
	if err != nil || !strings.Contains(out.String(), "Time-based off") {
		t.Fatalf("PoE show: %q, %v", out.String(), err)
	}
	_, row, _ := strings.Cut(out.String(), "\n")
	fields := strings.Fields(row)
	if len(fields) < 3 || !slices.Equal(fields[:3], []string{"4", "true", "false"}) {
		t.Fatalf("PoE show did not separate administrative and effective state: %q", out.String())
	}
	out.Reset()
	err = showMirrorSessions(&out, []switches.MirrorSession{{ID: 1, Enabled: true, DestinationPort: "9",
		DestinationIngress: true, RXSourcePorts: []string{"4"}, TXSourcePorts: []string{"5", "6"}}})
	_, row, _ = strings.Cut(out.String(), "\n")
	fields = strings.Fields(row)
	if err != nil || !slices.Equal(fields, []string{"1", "true", "9", "true", "4", "5,6"}) {
		t.Fatalf("mirroring show: %q, %v", out.String(), err)
	}
}

type physicalConsoleFixture struct {
	mirroring    switches.MirrorSession
	poe          switches.PoEPort
	mirrorWrites []switches.MirrorIntent
	poeWrites    []switches.PoEIntent
	applies      []bool
}

func physicalConsole(f *physicalConsoleFixture) *console {
	return &console{configuring: true, device: &switches.Connection{Services: switches.Services{
		MirroringRead: f, MirroringWrite: f, PoERead: f, PoEWrite: f,
	}}}
}

func configurePhysicalForTest(t *testing.T, c *console, command string) {
	t.Helper()
	if handled, err := c.configurePhysical(t.Context(), strings.Fields(command)); err != nil || !handled {
		t.Fatalf("%q: handled=%t err=%v", command, handled, err)
	}
}

func (f *physicalConsoleFixture) PortMirroring(context.Context) ([]switches.MirrorSession, error) {
	return []switches.MirrorSession{f.mirroring}, nil
}

func (f *physicalConsoleFixture) SetPortMirroring(_ context.Context, intent switches.MirrorIntent, apply bool) (switches.Result, error) {
	f.mirrorWrites = append(f.mirrorWrites, intent)
	f.applies = append(f.applies, apply)
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	if !f.mirroring.Enabled && intent.Enabled == nil {
		return switches.Result{}, switches.ErrInvalidRequest
	}
	return switches.Result{Changed: true}, nil
}

func (f *physicalConsoleFixture) PoE(context.Context) ([]switches.PoEPort, error) {
	return []switches.PoEPort{f.poe}, nil
}

func (f *physicalConsoleFixture) SetPoE(_ context.Context, intent switches.PoEIntent, _ bool) (switches.Result, error) {
	f.poeWrites = append(f.poeWrites, intent)
	return switches.Result{Changed: true}, intent.Validate()
}
