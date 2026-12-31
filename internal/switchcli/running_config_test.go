package switchcli

import (
	"bytes"
	"context"
	"errors"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

type runningConfigFixture struct {
	inventory switches.Inventory
	err       error
}

func (f *runningConfigFixture) Inventory(context.Context) (switches.Inventory, error) {
	return f.inventory, f.err
}

func (*runningConfigFixture) LLDPConfig(context.Context) (switches.LLDPConfig, error) {
	return switches.LLDPConfig{Enabled: true, AdvertisementIntervalSeconds: 60, HoldMultiplier: 4}, nil
}

func (*runningConfigFixture) ManagementIPv4(context.Context) (switches.ManagementIPv4, error) {
	return switches.ManagementIPv4{
		Interface: "Vlan40", Mode: switches.IPv4DHCP, Effective: &switches.IPv4Network{Address: "192.0.2.20/24"},
	}, nil
}

func (*runningConfigFixture) NTP(context.Context) (switches.NTPConfig, error) {
	return switches.NTPConfig{Mode: "local", Servers: []switches.NTPServer{{Host: "inactive.example"}}}, nil
}

func (*runningConfigFixture) Syslog(context.Context) (switches.SyslogConfig, error) {
	return switches.SyslogConfig{Enabled: new(true), Destinations: []switches.SyslogDestination{
		{Host: "collector.example", Port: 5140, Transport: "udp"},
		{Host: "unknown.example"},
		{Host: "disabled.example", Port: 514, Transport: "udp", Enabled: new(false)},
	}}, nil
}

func TestShowRunningConfigWarnsAndShowsOtherPortSettings(t *testing.T) {
	f := &runningConfigFixture{inventory: switches.Inventory{
		VLANs: []switches.VLAN{
			{ID: 60, Name: "Tagged", Tagged: []string{"g7"}},
			{ID: 50, Name: "Guest Wi-Fi", Untagged: []string{"g7"}},
			{ID: 40, Name: "IoT", Untagged: []string{"g7", "g8"}},
		},
		Interfaces: []switches.Interface{
			{Port: "g7", PVID: new(40), Enabled: new(false), LinkUp: new(true), Description: new("IoT access port")},
			{Port: "g8", PVID: new(40), LinkUp: new(false)},
		},
	}}
	var out bytes.Buffer
	c := console{out: &out, device: &switches.Connection{Session: testReadOnlySwitch{}, Services: switches.Services{
		Inventory: f, LLDPRead: f, ManagementIPv4Read: f, NTPRead: f, SyslogRead: f,
	}}}
	if !slices.Contains(c.completionCommands(), "show running-config") {
		t.Error("running configuration missing from command completion")
	}
	if err := c.execute(t.Context(), strings.Fields("show running-config")); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, line := range []string{
		"Port g7 has multiple untagged VLANs (40, 50).",
		"see show vlan and show interfaces switchport",
		"lldp run\n", "lldp timer 60\n",
		"Remote syslog settings are read-only",
		"! NTP client mode: local\n", "! NTP peer inactive.example\n",
		"vlan 40\n   name IoT\n!\nvlan 50\n",
		"interface g7\n   description IoT access port\n   shutdown\n",
		"interface Vlan40\n   ip address dhcp\n",
		"!\nend\n",
	} {
		if !strings.Contains(got, line) {
			t.Errorf("missing %q in:\n%s", line, got)
		}
	}
	for _, line := range []string{
		"interface g8", "192.0.2.20", "switchport access", "switchport trunk", "switchport pvid", "hold-multiplier",
		"ntp server inactive.example", "collector.example", "unknown.example", "disabled.example", "name Guest Wi-Fi",
		"! Management IPv4 mode:",
	} {
		if strings.Contains(got, line) {
			t.Errorf("unexpected %q in:\n%s", line, got)
		}
	}

	f.inventory.Interfaces[0].Description = new("Live change")
	out.Reset()
	if err := c.execute(t.Context(), strings.Fields("show running-config")); err != nil || !strings.Contains(out.String(), "description Live change") {
		t.Fatalf("configuration was not reread: %v\n%s", err, &out)
	}
}

func TestRunningConfigKeepsManagementIPv4ModeWithoutAddressCommand(t *testing.T) {
	view := configurationView{ports: make(map[string]switches.Interface)}
	view.addManagementIPv4(switches.ManagementIPv4{
		Interface: "Vlan1", Mode: "bootp", Effective: &switches.IPv4Network{Address: "192.0.2.20/24"},
	})
	var out bytes.Buffer
	if err := view.show(&out, "", ""); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if !strings.Contains(got, "! Management IPv4 mode: bootp on Vlan1\n") || strings.Contains(got, "ip address") {
		t.Fatalf("BOOTP mode should be shown without an address command:\n%s", got)
	}
}

func TestRunningConfigUsesReportedManagementVLAN(t *testing.T) {
	view := configurationView{ports: make(map[string]switches.Interface)}
	view.addManagementIPv4(switches.ManagementIPv4{Interface: "management", VLAN: 1, Mode: switches.IPv4DHCP})
	var out bytes.Buffer
	if err := view.show(&out, "", ""); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if !strings.Contains(got, "interface Vlan1\n   ip address dhcp\n") || strings.Contains(got, "interface management") {
		t.Errorf("management address was not exported on its reported VLAN:\n%s", got)
	}
	for _, port := range []string{"Vlan1", "management"} {
		assertion := configCopyAssertion{port: port, text: "ip address dhcp"}
		if !assertion.matches(view) {
			t.Errorf("copy did not recognize the management address on %s", port)
		}
	}
	wrongVLAN := configCopyAssertion{port: "Vlan2", text: "ip address dhcp"}
	if wrongVLAN.matches(view) {
		t.Fatal("copy matched the management address on a different VLAN")
	}
}

func TestShowRunningConfigWithSeparateReaders(t *testing.T) {
	f := &runningConfigFixture{inventory: switches.Inventory{VLANs: []switches.VLAN{
		{ID: 1, Name: "Default", Untagged: []string{"9"}},
		{ID: 2, Untagged: []string{"9"}},
	}}}
	var out bytes.Buffer
	c := console{out: &out, device: &switches.Connection{Session: testReadOnlySwitch{}, Services: switches.Services{
		VLAN: f, Status: testPortDescriptions{{Port: "9", Description: new("Patch panel"), Enabled: new(true)}},
	}}}
	if err := c.execute(t.Context(), strings.Fields("show running-config")); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.Contains(got, "Port 9 has multiple untagged VLANs (1, 2).") ||
		!strings.Contains(got, "interface 9\n   description Patch panel\n   no shutdown\n") {
		t.Fatalf("separate reads did not supply VLAN and port configuration:\n%s", got)
	}
}

type runningLAGFixture []switches.LAG

func (f runningLAGFixture) LinkAggregation(context.Context) ([]switches.LAG, error) {
	return f, nil
}

func TestShowRunningConfigReportsConfiguredLAGMembers(t *testing.T) {
	var out bytes.Buffer
	c := console{out: &out, device: &switches.Connection{Session: testReadOnlySwitch{}, Services: switches.Services{
		LAG: runningLAGFixture{
			{ID: "l1", Mode: "lacp", Members: []string{"g21", "g22"}, ActiveMembers: []string{"g21"}},
			{ID: "l2", Mode: "lacp", ChannelGroup: 2, LACPRole: "active",
				Members: []string{"g23", "g24"}, ActiveMembers: []string{"g23"}},
			{ID: "3", Mode: "lacp", ChannelGroup: 3, LACPRole: "passive", Members: []string{"9", "10"}},
			{ID: "2", Mode: "static", Members: []string{"7", "8"}},
		},
	}}}
	if err := c.execute(t.Context(), strings.Fields("show running-config")); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{
		"! LAG l1 (LACP): configured members g21, g22; active/passive role not reported.",
		"interface g23\n   channel-group 2 mode active\n",
		"interface g24\n   channel-group 2 mode active\n",
		"interface 9\n   channel-group 3 mode passive\n",
		"interface 10\n   channel-group 3 mode passive\n",
		"interface 7\n   channel-group 2 mode on\n",
		"interface 8\n   channel-group 2 mode on\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Count(got, "mode active") != 2 || strings.Count(got, "mode passive") != 2 {
		t.Fatalf("running config guessed a negotiated LACP role:\n%s", got)
	}
}

type runningConfigIdentityFixture switches.Identity

func (id runningConfigIdentityFixture) Identity() switches.Identity { return switches.Identity(id) }
func (runningConfigIdentityFixture) Close()                         {}

func TestShowRunningConfigStartsWithDeviceIdentityComments(t *testing.T) {
	var out bytes.Buffer
	c := console{out: &out, device: &switches.Connection{
		Session: runningConfigIdentityFixture{
			Brand: "Example", Model: "Switch\nreload", Hardware: "v1.0R", Firmware: "1.2.3", Boot: "2.0",
		},
		Services: switches.Services{Inventory: &runningConfigFixture{
			inventory: switches.Inventory{VLANs: []switches.VLAN{{ID: 20, Name: "Office"}}},
		}},
	}}
	if err := c.execute(t.Context(), strings.Fields("show running-config")); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	const header = "! Vendor: Example\n! Model: Switch\\nreload\n! Hardware: v1.0R\n! Firmware: 1.2.3\n! Bootloader: 2.0\n"
	if !strings.HasPrefix(got, header) {
		t.Fatalf("missing device identity at the top of the export:\n%s", got)
	}
	ops, checks, issues := compileConfigCopy(got, configCopyScope{writes: switches.CopyVLAN})
	if len(ops) != 1 || len(checks) != 0 || len(issues) != 0 {
		t.Fatalf("expected a single VLAN command: %v, %v, %v", ops, checks, issues)
	}
}

func TestExportOmitsInterfaceDescriptionsThatWouldChangeOnCopy(t *testing.T) {
	view := configurationView{ports: map[string]switches.Interface{
		"g1": {Description: new("break\nroom"), Enabled: new(false)},
		"g2": {Description: new(" leading space")},
		"g3": {Description: new(`Patch  "panel"`)},
	}}
	var out bytes.Buffer
	if err := view.show(&out, "", ""); err != nil {
		t.Fatal(err)
	}
	ops, checks, issues := compileConfigCopy(out.String(), configCopyScope{writes: switches.CopyPortDescription | switches.CopyPortAdmin})
	if len(issues) != 0 || len(checks) != 0 || len(ops) != 2 {
		t.Fatalf("expected only two replayable settings, got %v (%v):\n%s", ops, issues, &out)
	}
	first, second := ops[0].Mutation.Interface, ops[1].Mutation.Interface
	if first.Port != "g1" || first.Enabled == nil || *first.Enabled ||
		second.Port != "g3" || second.Description == nil || *second.Description != `Patch  "panel"` {
		t.Fatalf("export did not preserve the usable settings:\n%s", &out)
	}
}

func (f *runningConfigFixture) VLANs(context.Context) ([]switches.VLAN, error) {
	return f.inventory.VLANs, f.err
}

func TestShowRunningConfigReturnsReadFailureWithoutRendering(t *testing.T) {
	failure := errors.New("fixture read failure")
	f := &runningConfigFixture{err: failure}
	var out bytes.Buffer
	c := console{out: &out, device: &switches.Connection{Session: testReadOnlySwitch{}, Services: switches.Services{
		VLAN: f, LLDPRead: f,
	}}}
	if err := c.execute(t.Context(), strings.Fields("show running-config")); !errors.Is(err, failure) || out.Len() != 0 {
		t.Fatalf("read error: %v; partial output: %q", err, &out)
	}
}

func TestCommandShowsRunningConfigFromReplayInventory(t *testing.T) {
	dir, err := filepath.Abs("../drivers/switching/tplinkjetstream/testdata/sg2008")
	if err != nil {
		t.Fatal(err)
	}
	target := (&url.URL{Scheme: "jetstream-fixture", Path: dir}).String()
	var out, stderr bytes.Buffer
	args := []string{"command", "--host", target, "show", "running-config"}
	if err := run(t.Context(), args, nil, &out, &stderr); err != nil {
		t.Fatalf("show running-config: %v (%s)", err, &stderr)
	}
	if got := out.String(); !strings.Contains(got, "Port 1/0/7 has multiple untagged VLANs (20, 30).") ||
		!strings.Contains(got, "vlan 20\n   name lab\n") || strings.Contains(got, "hostname SG2008 fixture") {
		t.Fatalf("unexpected replay configuration:\n%s", got)
	}
}

func TestRunningConfigOrdersAddressBeforeManagementRoute(t *testing.T) {
	var view configurationView
	view.addManagementIPv4(switches.ManagementIPv4{
		Interface: "Vlan40", Mode: switches.IPv4Static,
		Configured: &switches.IPv4Network{Address: "192.0.2.20/24", Gateway: "192.0.2.1"},
	})
	var out bytes.Buffer
	if err := view.show(&out, "", ""); err != nil {
		t.Fatal(err)
	}
	const want = "interface Vlan40\n   ip address 192.0.2.20/24\n!\nip route 0.0.0.0/0 192.0.2.1\n"
	if !strings.Contains(out.String(), want) {
		t.Fatalf("the static address must precede its route in the export:\n%s", &out)
	}
}
