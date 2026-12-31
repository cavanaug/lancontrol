package switchcli

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

type runningPoEFixture struct {
	rows          []switches.PoEPort
	reads, writes int
}

func (f *runningPoEFixture) PoE(context.Context) ([]switches.PoEPort, error) {
	f.reads++
	return slices.Clone(f.rows), nil
}

func (f *runningPoEFixture) SetPoE(_ context.Context, intent switches.PoEIntent, apply bool) (switches.Result, error) {
	for i, row := range f.rows {
		if row.Port != intent.Port {
			continue
		}
		if intent.Expected == nil || *intent.Expected != row.PoEConfig {
			return switches.Result{}, switches.ErrConflict
		}
		next := intent.Overlay(row.PoEConfig)
		changed := next != row.PoEConfig
		if apply && changed {
			f.rows[i].PoEConfig = next
			f.writes++
		}
		return switches.Result{Changed: changed, Before: row.PoEConfig, After: next}, nil
	}
	return switches.Result{}, switches.ErrNotFound
}

func (*runningPoEFixture) PortVLANs(context.Context) ([]switches.PortVLAN, error) {
	return []switches.PortVLAN{{Port: "4"}, {Port: "5"}}, nil
}

func (*runningPoEFixture) Mutate(context.Context, switches.Mutation, bool) (switches.Result, error) {
	return switches.Result{}, switches.ErrUnsupported
}

func TestRunningConfigPoERoundTrip(t *testing.T) {
	source := &runningPoEFixture{rows: []switches.PoEPort{
		{PoEConfig: switches.PoEConfig{Port: "4", Enabled: true, PowerLimitMode: "manual", PowerLimitWatts: 17,
			Priority: 3, ScheduleProfile: "overnight"}, Status: "Time-based off", PowerDrawWatts: 0.5},
		{PoEConfig: switches.PoEConfig{Port: "5", PowerLimitMode: "auto", PowerLimitWatts: 23}, Status: "Disabled"},
	}}
	inventory := &runningConfigFixture{inventory: switches.Inventory{
		Interfaces: []switches.Interface{{Port: "4", Description: new("Lobby")}},
	}}
	var exported bytes.Buffer
	c := console{out: &exported, device: &switches.Connection{Session: testReadOnlySwitch{}, Services: switches.Services{
		Inventory: inventory, PoERead: source, PoEWrite: source,
	}}}
	if err := c.execute(t.Context(), strings.Fields("show running-config")); err != nil {
		t.Fatal(err)
	}
	text := exported.String()
	for _, stanza := range []string{
		"interface 4\n   description Lobby\n   no poe disabled\n   poe limit 17 watts\n!\n",
		"interface 5\n   poe disabled\n!\n",
	} {
		if !strings.Contains(text, stanza) {
			t.Fatalf("missing stanza %q in:\n%s", stanza, text)
		}
	}
	for _, omitted := range []string{"poe priority", "overnight", "Time-based off", "0.5", "23 watts"} {
		if strings.Contains(text, omitted) {
			t.Fatalf("unexpected %q in:\n%s", omitted, text)
		}
	}
	if source.writes != 0 {
		t.Fatal("configuration export performed a write")
	}

	target := &runningPoEFixture{rows: []switches.PoEPort{
		{PoEConfig: switches.PoEConfig{Port: "4", PowerLimitMode: "auto", Priority: 1}},
		{PoEConfig: switches.PoEConfig{Port: "5", Enabled: true, PowerLimitMode: "auto", PowerLimitWatts: 22}},
	}}
	var out bytes.Buffer
	conn := &switches.Connection{Session: testReadOnlySwitch{}, Services: switches.Services{
		PoERead: target, PoEWrite: target, PortVLAN: target, InterfaceWrite: target,
	}}
	conn.BindStagedEdits()
	c = console{out: &out, device: conn}
	execute := func(command string) {
		t.Helper()
		if err := c.execute(t.Context(), strings.Fields(command)); err != nil {
			t.Fatalf("%s: %v", command, err)
		}
	}
	writes := 0
	for line := range strings.SplitSeq(text, "\n") {
		switch command := strings.TrimSpace(line); {
		case strings.HasPrefix(command, "interface "):
			execute("configure session replay-poe")
			execute(command)
		case strings.HasPrefix(command, "poe "), strings.HasPrefix(command, "no poe "):
			execute(command)
		case command == "!" && c.configuring:
			execute("commit check")
			if target.writes != writes {
				t.Fatalf("commit check wrote to PoE: got %d writes, want %d", target.writes, writes)
			}
			execute("commit")
			writes++
		}
	}
	want := []switches.PoEConfig{
		{Port: "4", Enabled: true, PowerLimitMode: "manual", PowerLimitWatts: 17, Priority: 1},
		{Port: "5", PowerLimitMode: "auto", PowerLimitWatts: 22},
	}
	if target.writes != len(want) {
		t.Fatalf("got %d PoE writes, want %d", target.writes, len(want))
	}
	for i, row := range target.rows {
		if row.PoEConfig != want[i] {
			t.Errorf("replayed PoE port %d = %+v, want %+v", i, row.PoEConfig, want[i])
		}
	}
}

func TestRunningConfigPoEOmitsReadOnlyProfile(t *testing.T) {
	f := &runningPoEFixture{rows: []switches.PoEPort{{
		PoEConfig: switches.PoEConfig{Port: "4", Enabled: true, PowerLimitMode: "manual", PowerLimitWatts: 17},
	}}}
	var out bytes.Buffer
	c := console{out: &out, device: &switches.Connection{Session: testReadOnlySwitch{}, Services: switches.Services{
		Inventory: &runningConfigFixture{}, PoERead: f,
	}}}
	if err := c.execute(t.Context(), strings.Fields("show running-config")); err != nil {
		t.Fatal(err)
	}
	if f.reads != 0 || strings.Contains(out.String(), "poe ") {
		t.Fatalf("running-config attempted to export PoE on a read-only profile:\n%s", &out)
	}
}
