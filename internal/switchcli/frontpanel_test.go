package switchcli

import (
	"bytes"
	"context"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/cavanaug/switchctl/internal/switches"
)

func TestFrontPanelOneShotReplay(t *testing.T) {
	dir, err := filepath.Abs("../drivers/switching/tplinkjetstream/testdata/sg2008")
	if err != nil {
		t.Fatal(err)
	}
	target := (&url.URL{Scheme: "jetstream-fixture", Path: dir}).String()
	var out, stderr bytes.Buffer
	err = run(t.Context(), []string{"command", "--host", target, "show", "visual"}, os.Stdin, &out, &stderr)
	if err != nil {
		t.Fatalf("show visual: %v (%s)", err, stderr.String())
	}
	for _, text := range []string{"TP-Link", "SG2008", "draft", "1/0/07"} {
		if !strings.Contains(out.String(), text) {
			t.Errorf("front panel missing %q:\n%s", text, out.String())
		}
	}
	assertPanelHeading(t, out.String(), "At-A-Glance")
	if strings.Contains(out.String(), "\x1b") {
		t.Errorf("redirected front panel contains terminal escapes: %q", out.String())
	}
	panel, footer, ok := strings.Cut(out.String(), "╝\n")
	if !ok {
		t.Fatalf("front panel frame missing:\n%s", out.String())
	}
	for _, label := range []string{"Hardware:", "Firmware:", "Bootloader:"} {
		if strings.Contains(panel, label) || !strings.Contains(footer, label) {
			t.Errorf("%s should only appear below the frame:\n%s", label, out.String())
		}
	}
	if !strings.Contains(footer, "Hardware: 4.30  Firmware:") {
		t.Errorf("hardware and firmware should share a line:\n%s", footer)
	}
}

func TestFrontPanelVLANOneShotReplay(t *testing.T) {
	dir, err := filepath.Abs("../drivers/switching/tplinkjetstream/testdata/sg2008")
	if err != nil {
		t.Fatal(err)
	}
	target := (&url.URL{Scheme: "jetstream-fixture", Path: dir}).String()
	var out, stderr bytes.Buffer
	if err := run(t.Context(), []string{"command", "--host", target, "show", "visual", "vlan"}, os.Stdin, &out, &stderr); err != nil {
		t.Fatalf("show visual vlan: %v (%s)", err, stderr.String())
	}
	assertPanelHeading(t, out.String(), "VLAN untagged")
	// 1/0/07 has two untagged memberships and PVID 20; 1/0/08
	// is untagged in 1 and tagged in 20.
	top := strings.Repeat("██▀▀██ ", 7) + "██▀▀██"
	labels := strings.Repeat("▌  1 ▐ ", 6) + "▌++++▐ ▌  1 ▐"
	rim := strings.Repeat("▙▄▄▄▄▟ ", 7) + "▙▄▄▄▄▟"
	// Ignore anything to the right of the chassis when checking the jacks.
	frame := regexp.MustCompile(`(?m)^(║[^║]+║).*`).ReplaceAllString(out.String(), "$1")
	if !strings.Contains(frame, "║ "+top+" ║\n║ "+labels+" ║\n║ "+rim+" ║") {
		t.Errorf("expected padded egress VLAN IDs in three-line jacks:\n%s", out.String())
	}
	for _, entry := range []string{" 1: System-VLAN", "20: lab", "30: test"} {
		beside := strings.Contains(out.String(), "║  "+entry+"\n") || strings.Contains(out.String(), "╗  "+entry+"\n")
		if !beside || strings.Count(out.String(), entry) != 1 {
			t.Errorf("expected %q once, to the right of the chassis:\n%s", entry, out.String())
		}
	}
	frameTop, frameBottom, legendTop, legendBottom := -1, -1, -1, -1
	for i, line := range strings.Split(out.String(), "\n") {
		if strings.HasPrefix(line, "╔") {
			frameTop = i
		}
		if strings.HasPrefix(line, "╚") {
			frameBottom = i
		}
		if strings.HasSuffix(line, "1: System-VLAN") {
			legendTop = i
		}
		if strings.HasSuffix(line, "30: test") {
			legendBottom = i
		}
	}
	alignment := (legendTop - frameTop) - (frameBottom - legendBottom)
	if frameTop < 0 || frameBottom < 0 || legendTop < 0 || legendBottom < 0 || alignment < -1 || alignment > 1 {
		t.Errorf("expected the VLAN legend to be vertically centered:\n%s", out.String())
	}
	if strings.Contains(out.String(), "VLANs:") {
		t.Errorf("unexpected VLAN legend heading:\n%s", out.String())
	}
	if strings.Contains(out.String(), "Hardware:") ||
		strings.Contains(out.String(), "Firmware:") || strings.Contains(out.String(), "Bootloader:") {
		t.Errorf("unexpected hardware or version information in the VLAN view:\n%s", out.String())
	}
}

func TestFrontPanelVLANAllOneShotReplay(t *testing.T) {
	dir, err := filepath.Abs("../drivers/switching/tplinkjetstream/testdata/sg2008")
	if err != nil {
		t.Fatal(err)
	}
	target := (&url.URL{Scheme: "jetstream-fixture", Path: dir}).String()
	var out, stderr bytes.Buffer
	if err := run(t.Context(), []string{"command", "--host", target, "show", "visual", "vlan", "all"}, os.Stdin, &out, &stderr); err != nil {
		t.Fatalf("show visual vlan all: %v (%s)", err, stderr.String())
	}
	text := out.String()
	assertPanelHeading(t, text, "VLAN all")
	for _, part := range []string{
		"▌++++▐ ▌  1 ▐",
		"▙▄▄▄▄▟ ├────┤",
		"│ 20 │",
		"╰────╯",
	} {
		if !strings.Contains(text, part) {
			t.Errorf("missing %q:\n%s", part, text)
		}
	}
	if strings.Count(text, "├────┤") != 1 || strings.Contains(text, "│ 30 │") {
		t.Errorf("untagged VLANs must not grow a tagged section:\n%s", text)
	}
}

func TestFrontPanelVLANAllPlacesLegendBesideOrCenteredBelowChassis(t *testing.T) {
	ports := []switches.PortStatus{{Port: "1", LinkUp: new(true), Negotiated: "1G"}, {Port: "2"}}
	view := panelView{
		untagged:  map[string]string{"1": "1", "2": "20"},
		tagged:    map[string][]int{"1": {20}},
		vlanNames: map[int]string{1: "default", 20: "lab"},
	}
	var out bytes.Buffer
	id := switches.Identity{Model: "Fixture"}
	ansi := regexp.MustCompile(`\x1b\[[0-9;]*m`)
	if err := renderFrontPanel(&out, id, "", false, ports, 100, true, view); err != nil {
		t.Fatal(err)
	}
	text := ansi.ReplaceAllString(out.String(), "")
	for _, entry := range []string{"port-body: untagged", "port-tail: tagged"} {
		if !strings.Contains(text, "║  "+entry+"\n") {
			t.Errorf("expected %q beside the chassis:\n%s", entry, text)
		}
	}
	for _, gap := range []string{
		`║  port-tail: tagged\n[^\n]*║\n[^\n]*║   1: default`,
		`║  20: lab\n[^\n]*║\n[^\n]*║  \[  \] 1G`,
	} {
		if !regexp.MustCompile(gap).MatchString(text) {
			t.Errorf("expected a blank line between legend groups beside the chassis:\n%s", text)
		}
	}
	out.Reset()
	if err := renderFrontPanel(&out, id, "", false, ports, 64, true, view); err != nil {
		t.Fatal(err)
	}
	_, footer, ok := strings.Cut(ansi.ReplaceAllString(out.String(), ""), "╝\n")
	if !ok || !strings.Contains(footer, "port-body: untagged  port-tail: tagged    [  ] 1G\n") {
		t.Errorf("expected the jack labels and speed legend on one line below the chassis:\n%s", footer)
	}
	view.vlanNames[30] = "guest"
	view.vlanNames[40] = "storage"
	view.vlanNames[70] = "工房"
	const vlanRows = " 1: default  20: lab  30: guest\n     40: storage  70: 工房\n"
	const speedRow = "            [  ] 1G\n"
	for _, viewName := range []string{"VLAN all", "VLAN untagged"} {
		t.Run(viewName, func(t *testing.T) {
			want := vlanRows + speedRow
			if viewName == "VLAN all" {
				want = vlanRows + "      port-body: untagged\n  port-tail: tagged    [  ] 1G\n"
			} else {
				view.tagged = nil
			}
			out.Reset()
			if err := renderFrontPanel(&out, id, "", false, ports, 32, true, view); err != nil {
				t.Fatal(err)
			}
			text := ansi.ReplaceAllString(out.String(), "")
			_, footer, ok := strings.Cut(text, "╝\n")
			if !ok || footer != want {
				t.Errorf("expected centered rows below the chassis, got:\n%s", text)
			}
		})
	}
}

func TestFrontPanelVLANAllExtendsTailsOppositeJackLatches(t *testing.T) {
	var view panelView
	if err := view.setVLANs(switches.Inventory{
		VLANs: []switches.VLAN{
			{ID: 70, Tagged: []string{"g1"}},
			{ID: 20, Tagged: []string{"g1"}},
			{ID: 40, Tagged: []string{"g2"}},
			{ID: 30, Tagged: []string{"g2"}},
			{ID: 90, Tagged: []string{"g25"}},
			{ID: 1, Untagged: []string{"g1", "g2"}},
		},
		Interfaces: []switches.Interface{{Port: "g1"}, {Port: "g2"}, {Port: "g25"}},
	}, true); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	ports := []switches.PortStatus{{Port: "g1"}, {Port: "g2"}, {Port: "g25"}}
	if err := renderFrontPanel(&out, switches.Identity{Brand: "NETGEAR", Model: "GS324T"}, "", false, ports, 150, false, view); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	var firstColumn []string
	for line := range strings.SplitSeq(text, "\n") {
		if content, ok := strings.CutPrefix(line, "║ "); ok {
			firstColumn = append(firstColumn, string([]rune(content)[:6]))
		}
	}
	const want = "██▀▀██\n▌  1 ▐\n├────┤\n│ 20 │\n│ 70 │\n╰────╯\n      \n╭────╮\n│ 30 │\n│ 40 │\n├────┤\n▌  1 ▐\n██▄▄██"
	if !strings.Contains(strings.Join(firstColumn, "\n"), want) {
		t.Fatalf("expected tails to grow away from their latches, with VLAN IDs ascending top to bottom:\n%s", text)
	}
	if !regexp.MustCompile(`(?m)^║ │ 40 │[^\n]*│ 90 │`).MatchString(text) {
		t.Errorf("expected the lower SFP tail to grow upward alongside the copper tail:\n%s", text)
	}

	out.Reset()
	if err := renderFrontPanel(&out, switches.Identity{Brand: "NETGEAR", Model: "GS324T"}, "", false, ports, 150, true, view); err != nil {
		t.Fatal(err)
	}
	const regularTail = "\x1b[0m\x1b[38;2;219;229;243;48;2;30;36;44m"
	for _, id := range []string{"20", "30", "90"} {
		if !strings.Contains(out.String(), regularTail+" "+id+" \x1b[0m") {
			t.Errorf("tagged VLAN %s should be regular weight on the shaded tail", id)
		}
	}
}

func assertPanelHeading(t *testing.T, drawing, subtitle string) {
	t.Helper()
	lines := strings.Split(drawing, "\n")
	heading, _, _ := strings.Cut(strings.TrimPrefix(lines[1], "║"), "║")
	spacer, _, _ := strings.Cut(strings.TrimPrefix(lines[2], "║"), "║")
	if !strings.HasPrefix(heading, " TP-Link SG2008") || !strings.HasSuffix(heading, " "+subtitle+" ") ||
		strings.TrimSpace(spacer) != "" {
		t.Errorf("expected a right-aligned %q heading and blank line:\n%s", subtitle, drawing)
	}
}

func TestFrontPanelBoldHeadingLeavesBorderUnchanged(t *testing.T) {
	for _, test := range []struct {
		view     panelView
		subtitle string
	}{
		{panelView{}, "At-A-Glance"},
		{panelView{untagged: map[string]string{"1": "20"}}, "VLAN untagged"},
	} {
		var out bytes.Buffer
		id := switches.Identity{Brand: "Fixture", Model: "Switch"}
		if err := renderFrontPanel(&out, id, "", false, []switches.PortStatus{{Port: "1"}}, 100, true, test.view); err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(out.String(), "\n")
		const boldHeading = "\x1b[1m\x1b[38;2;219;229;243;48;2;37;49;65m"
		if strings.Contains(lines[0], "\x1b[1m") ||
			!strings.Contains(lines[1], boldHeading+"Fixture Switch") ||
			!strings.Contains(lines[1], test.subtitle+"\x1b[0m") ||
			strings.Contains(lines[2], "\x1b[1m") {
			t.Fatalf("%s should bold the heading only:\n%q", test.subtitle, lines[:3])
		}
	}
}

func TestFrontPanelVLANLegendBelowNarrowChassis(t *testing.T) {
	ports := []switches.PortStatus{{Port: "1/0/1"}, {Port: "1/0/2"}, {Port: "1/0/3"}}
	view := panelView{
		untagged:  map[string]string{"1/0/1": "20"},
		vlanNames: map[int]string{4094: "trunk", 20: "lab", 1: "default for lab devices"},
	}
	var out bytes.Buffer
	if err := renderFrontPanel(&out, switches.Identity{Model: "Fixture"}, "", false, ports, 24, true, view); err != nil {
		t.Fatal(err)
	}
	text := regexp.MustCompile(`\x1b\[[0-9;]*m`).ReplaceAllString(out.String(), "")
	_, footer, ok := strings.Cut(text, "╝\n")
	if !ok || footer != "   1: default for lab\n   devices\n  20: lab  4094: trunk\n" {
		t.Errorf("expected only the VLAN ID-to-name legend below the narrow chassis:\n%s", text)
	}
	for line := range strings.SplitSeq(text, "\n") {
		if utf8.RuneCountInString(line) > 24 {
			t.Errorf("line exceeded terminal width: %q", line)
		}
	}
}

func TestFrontPanelVLANUsesMembershipAndPhysicalLayout(t *testing.T) {
	device := testPanelTelnet{}
	var out bytes.Buffer
	c := console{out: &out, device: &switches.Connection{
		Session: device, Services: switches.Services{VLAN: device, PortVLAN: device},
	}}
	if err := c.execute(t.Context(), []string{"show", "visual", "vlan"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "▌4094▐ ▌none▐ ▌ ?? ▐") || strings.Contains(out.String(), "l1") {
		t.Errorf("expected VLAN 4094, no untagged VLAN, and an unreported socket without an LAG jack:\n%s", out.String())
	}
}

func TestFrontPanelVLANDoesNotRequireFullInventory(t *testing.T) {
	device := testPanelUnavailableInventory{}
	for _, args := range [][]string{{"show", "visual", "vlan"}, {"show", "visual", "vlan", "all"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			var out bytes.Buffer
			c := console{out: &out, device: &switches.Connection{
				Session: device, Services: switches.Services{Inventory: device, VLAN: device, PortVLAN: device},
			}}
			if err := c.execute(t.Context(), args); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out.String(), "▌4094▐ ▌none▐") {
				t.Fatalf("expected physical VLAN memberships:\n%s", out.String())
			}
		})
	}
}

func TestFrontPanelVLANJackUsesNegotiatedSpeedColor(t *testing.T) {
	up, down := true, false
	jack := panelJack{id: "1", untagged: "20", latchDown: true}
	ansi := regexp.MustCompile(`\x1b\[[0-9;]*m`)
	for _, test := range []struct {
		name   string
		status switches.PortStatus
		fill   string
	}{
		{"1G link", switches.PortStatus{LinkUp: &up, Negotiated: "1G"}, "90;140;99"},
		{"10G link", switches.PortStatus{LinkUp: &up, Negotiated: "10G"}, "132;100;136"},
		{"up without speed", switches.PortStatus{LinkUp: &up}, "30;36;44"},
		{"down", switches.PortStatus{LinkUp: &down}, "16;22;30"},
		{"unknown", switches.PortStatus{}, "16;22;30"},
		{"disabled", switches.PortStatus{Enabled: &down, LinkUp: &up}, "16;22;30"},
	} {
		t.Run(test.name, func(t *testing.T) {
			lines := drawPanelJack(jack, test.status, 6, true)
			if !strings.Contains(lines[2], "48;2;"+test.fill+"m 20 ") {
				t.Errorf("VLAN label row should have %s fill, got %q", test.fill, lines[2])
			}
			if label, rim := ansi.ReplaceAllString(lines[2], ""), ansi.ReplaceAllString(lines[3], ""); label != "▌ 20 ▐" || rim != "██▄▄██" {
				t.Errorf("want a two-digit VLAN label above the lower latch, got %q and %q", label, rim)
			}
		})
	}
}

func TestFrontPanelShownOnShellConnect(t *testing.T) {
	dir, err := filepath.Abs("../drivers/switching/tplinkjetstream/testdata/sg2008")
	if err != nil {
		t.Fatal(err)
	}
	target := (&url.URL{Scheme: "jetstream-fixture", Path: dir}).String()
	in, err := os.CreateTemp(t.TempDir(), "stdin")
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	if _, err := in.WriteString("exit\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := in.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	var out, stderr bytes.Buffer
	if err := run(t.Context(), []string{"shell", "connect", target}, in, &out, &stderr); err != nil {
		t.Fatalf("connect: %v (%s)", err, stderr.String())
	}
	if !strings.Contains(out.String(), "╔") || !strings.Contains(out.String(), "1/0/07") {
		t.Errorf("connect did not show the front panel:\n%s", out.String())
	}
}

func TestFrontPanelRejectsUplinkOverride(t *testing.T) {
	dir, err := filepath.Abs("../drivers/switching/tplinkjetstream/testdata/sg2008")
	if err != nil {
		t.Fatal(err)
	}
	target := (&url.URL{Scheme: "jetstream-fixture", Path: dir}).String()
	var out, stderr bytes.Buffer
	err = run(t.Context(), []string{"command", "--host", target, "show", "visual", "uplink", "1/0/2"}, os.Stdin, &out, &stderr)
	if err == nil || !strings.Contains(err.Error(), "unknown command") {
		t.Fatalf("expected the removed uplink override to fail, got %v (%s)", err, stderr.String())
	}
}

type frontPanelTreeFixture struct {
	testReadOnlySwitch
	ports   []switches.PortStatus
	tree    switches.STPStatus
	treeErr error
}

type frontPanelNeighborFixture struct {
	frontPanelTreeFixture
	neighbors []switches.Neighbor
	err       error
}

func (f *frontPanelNeighborFixture) LLDPNeighbors(context.Context) ([]switches.Neighbor, error) {
	return f.neighbors, f.err
}

func (f *frontPanelNeighborFixture) Inventory(context.Context) (switches.Inventory, error) {
	interfaces := make([]switches.Interface, 0, len(f.ports))
	for _, port := range f.ports {
		interfaces = append(interfaces, switches.Interface{Port: port.Port, PVID: new(20)})
	}
	return switches.Inventory{Interfaces: interfaces}, nil
}

func (f *frontPanelTreeFixture) PortStatus(context.Context) ([]switches.PortStatus, error) {
	return f.ports, nil
}

func (f *frontPanelTreeFixture) SpanningTree(context.Context) (switches.STPStatus, error) {
	return f.tree, f.treeErr
}

func (*frontPanelTreeFixture) ManagementUplink(context.Context) (string, error) {
	return "4", nil
}

func (*frontPanelTreeFixture) Inventory(context.Context) (switches.Inventory, error) {
	return switches.Inventory{
		VLANs:      []switches.VLAN{{ID: 20, Name: "Lab", Untagged: []string{"4", "8"}}},
		Interfaces: []switches.Interface{{Port: "4", PVID: new(20)}, {Port: "8", PVID: new(20)}},
	}, nil
}

func TestFrontPanelUsesCurrentRSTPUplink(t *testing.T) {
	f := &frontPanelTreeFixture{
		ports: []switches.PortStatus{
			{Port: "4", LinkUp: new(true)},
			{Port: "8", LinkUp: new(true), Description: new("old downlink")},
		},
	}
	var out bytes.Buffer
	c := console{out: &out, device: &switches.Connection{Session: f, Services: switches.Services{
		Status: f, STP: f, ManagementUplink: f, Inventory: f,
	}}}
	for _, test := range []struct {
		name, uplink, downlink string
		tree                   switches.STPStatus
		err                    error
	}{
		{
			name: "root role overrides management and stale description", uplink: "▲ 08 ▲",
			tree: switches.STPStatus{Enabled: true, Version: " RSTP ", Ports: []switches.STPPort{{Port: "8", Role: "Root"}}},
		},
		{
			name: "refresh uses new root port", uplink: "▲ 04 ▲", downlink: "▼ 08 ▼",
			tree: switches.STPStatus{Enabled: true, Version: "rstp", RootPort: "4"},
		},
		{
			name: "local root has no automatic uplink", downlink: "▼ 08 ▼",
			tree: switches.STPStatus{Enabled: true, Version: "rstp", BridgeID: "self", RootBridgeID: "self"},
		},
		{
			name: "conflicting root ports are not guessed", downlink: "▼ 08 ▼",
			tree: switches.STPStatus{Enabled: true, Version: "rstp", RootPort: "4", Ports: []switches.STPPort{{Port: "8", Role: "root"}}},
		},
		{
			name: "unavailable spanning tree keeps management fallback", uplink: "▲ 04 ▲", downlink: "▼ 08 ▼",
			err: switches.ErrUnsupported,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			f.tree, f.treeErr = test.tree, test.err
			for _, command := range []liveCommand{c.frontPanelCommand(), c.frontPanelVLANCommand(false), c.frontPanelVLANCommand(true)} {
				out.Reset()
				if err := command.run(t.Context()); err != nil {
					t.Fatal(err)
				}
				for _, arrow := range []string{"▲ 04 ▲", "▲ 08 ▲", "▼ 08 ▼"} {
					if want := arrow == test.uplink || arrow == test.downlink; strings.Contains(out.String(), arrow) != want {
						t.Errorf("%s: presence of %q should be %t:\n%s", command.name, arrow, want, out.String())
					}
				}
			}
		})
	}
}

func TestFrontPanelInfersLLDPDownlinksFromRSTP(t *testing.T) {
	f := &frontPanelNeighborFixture{
		frontPanelTreeFixture: frontPanelTreeFixture{ports: []switches.PortStatus{
			{Port: "4", LinkUp: new(true)},
			{Port: "6", LinkUp: new(true)},
			{Port: "7", LinkUp: new(true)},
			{Port: "8", LinkUp: new(true)},
			{Port: "9", LinkUp: new(false)},
			{Port: "10", LinkUp: new(true), Description: new("manual uplink")},
			{Port: "11", LinkUp: new(true)},
		}},
		neighbors: []switches.Neighbor{
			{LocalPort: "4"}, {LocalPort: "6"}, {LocalPort: "8"}, {LocalPort: "9"}, {LocalPort: "10"}, {LocalPort: "11"},
		},
	}
	base := switches.STPStatus{
		Enabled: true, Version: "RSTP", BridgeID: "local", RootBridgeID: "core", RootPort: "4",
		Ports: []switches.STPPort{
			{Port: "6", Role: "Alternate", State: "Discarding"},
			{Port: "7", Role: "Designated", State: "Forwarding"},
			{Port: "8", Role: " Designated ", State: "Forwarding"},
			{Port: "9", Role: "Designated", State: "Forwarding"},
			{Port: "10", Role: "Designated", State: "Forwarding"},
			{Port: "11", Role: "Designated", State: "Discarding"},
		},
	}
	var out bytes.Buffer
	c := console{out: &out, device: &switches.Connection{Session: f, Services: switches.Services{
		Status: f, STP: f, LLDP: f, Inventory: f, ManagementUplink: f,
	}}}
	for _, test := range []struct {
		name, version    string
		root, rootPort   string
		lldpErr          error
		uplink, downlink bool
	}{
		{name: "forwarding downstream neighbor", root: "core", rootPort: "4", uplink: true, downlink: true},
		{name: "local root can have downlinks", root: "local", downlink: true},
		{name: "GS324T reports IEEE 802.1w", version: "IEEE 802.1w", root: "local", downlink: true},
		{name: "IEEE 802.1D is not RSTP", version: "IEEE 802.1D", root: "local", uplink: true},
		{name: "missing path to a remote root", root: "core"},
		{name: "unmapped logical root", root: "core", rootPort: "po1"},
		{name: "LLDP read failed", root: "core", rootPort: "4", lldpErr: switches.ErrUnsupported, uplink: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			f.tree, f.err = base, test.lldpErr
			f.tree.RootBridgeID, f.tree.RootPort = test.root, test.rootPort
			if test.version != "" {
				f.tree.Version = test.version
			}
			for _, command := range []liveCommand{c.frontPanelCommand(), c.frontPanelVLANCommand(false), c.frontPanelVLANCommand(true)} {
				out.Reset()
				if err := command.run(t.Context()); err != nil {
					t.Fatal(err)
				}
				for arrow, want := range map[string]bool{
					"▲ 04 ▲": test.uplink, "▲ 10 ▲": true, "▼ 08 ▼": test.downlink,
					"▼ 04 ▼": false, "▼ 06 ▼": false, "▼ 07 ▼": false, "▼ 09 ▼": false,
					"▼ 10 ▼": false, "▼ 11 ▼": false,
				} {
					if strings.Contains(out.String(), arrow) != want {
						t.Errorf("%s: presence of %q should be %t", command.name, arrow, want)
					}
				}
			}
		})
	}
}

func TestFrontPanelGS324TPhysicalRowsAndSpeed(t *testing.T) {
	id := switches.Identity{Brand: "NETGEAR", Model: "GS324T", Firmware: "1.0.0.44", Boot: "B1.0.0.6"}
	up, down := true, false
	uplink, downlink := "Core UPLINK", "Lab downlink"
	ports := []switches.PortStatus{
		{Port: "g25", LinkUp: &up, Speed: "10G", Negotiated: "1000M Full"},
		{Port: "g4", LinkUp: &up, Speed: "1G", Description: &downlink},
		{Port: "g2", LinkUp: &down, Speed: "1G"},
		{Port: "g1", LinkUp: &up, Negotiated: "2.5Gbps Full", Description: &uplink},
	}
	var out bytes.Buffer
	if err := renderFrontPanel(&out, id, "", false, ports, 200, false, panelView{managementUplink: "g25"}); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"▲ 01 ▲",
		"▼ 04 ▼",
		"▲ 25F ▲",
		"Bootloader: B1.0.0.6",
		"2.5G", "1G", "▌ up ▐", "▌ ○○ ▐",
	}
	for _, text := range want {
		if !strings.Contains(out.String(), text) {
			t.Errorf("missing %q:\n%s", text, out.String())
		}
	}
	if strings.Count(out.String(), "╔") != 1 {
		t.Errorf("expected one chassis:\n%s", out.String())
	}
	if strings.Contains(out.String(), "▌ ▲▲ ▐") || strings.Contains(out.String(), "▌▼▼up▐") ||
		strings.Contains(out.String(), "▌▲▲○○▐") {
		t.Errorf("direction marks should appear only around the labels:\n%s", out.String())
	}
	upperLatch := strings.Index(out.String(), "██▀▀██ ██▀▀██")
	lowerLatch := strings.Index(out.String(), "██▄▄██ ██▄▄██")
	upperLabels := strings.Index(out.String(), want[0])
	lowerLabels := strings.Index(out.String(), want[1])
	sfpLabel := strings.Index(out.String(), want[2])
	if !(0 <= upperLabels && upperLabels < upperLatch && upperLatch < lowerLatch && lowerLatch < lowerLabels &&
		lowerLabels < sfpLabel) {
		t.Errorf("expected upper labels above their jacks and lower labels below, including SFP:\n%s", out.String())
	}
	for _, text := range []string{"Generic", "10G", "g25", "Left bank", "Right bank"} {
		if strings.Contains(out.String(), text) {
			t.Errorf("unexpected %q:\n%s", text, out.String())
		}
	}
	out.Reset()
	if err := renderFrontPanel(&out, id, "", false, ports, 80, true, panelView{}); err != nil {
		t.Fatal(err)
	}
	if strings.Count(out.String(), "╔") != 1 || strings.Contains(out.String(), "Left bank") {
		t.Errorf("a narrow 24-port chassis should wrap without bank labels:\n%s", out.String())
	}
	const lowerLatchOnDownPort = "\x1b[38;2;80;94;112;48;2;80;94;112m██\x1b[0m" +
		"\x1b[38;2;80;94;112;48;2;0;0;0m▄▄\x1b[0m" +
		"\x1b[38;2;80;94;112;48;2;80;94;112m██\x1b[0m"
	if !strings.Contains(out.String(), lowerLatchOnDownPort) {
		t.Errorf("expected grey shoulders and the link-state fill on the lower latch")
	}
	for _, fill := range []string{"48;2;62;128;124", "48;2;90;140;99", "48;2;0;0;0"} {
		found := false
		for line := range strings.SplitSeq(out.String(), "\n") {
			if strings.Contains(line, "║") && strings.Contains(line, fill) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("%s was not used inside a socket", fill)
		}
	}
}

func TestFrontPanelBoldPortLabelsKeepDirectionArrowsAmber(t *testing.T) {
	const amber = "\x1b[38;2;245;194;107;48;2;37;49;65m"
	const neutralNumber = "\x1b[1m\x1b[38;2;219;229;243;48;2;37;49;65m 09 \x1b[0m"
	for _, arrow := range []string{"▲", "▼"} {
		label := arrow + " 09 " + arrow
		jack := panelJack{id: "9", label: label}
		colored := drawPanelJack(jack, switches.PortStatus{}, 6, true)[0]
		accent := amber + arrow + "\x1b[0m"
		if want := accent + neutralNumber + accent; colored != want {
			t.Errorf("colored %s label = %q, want %q", arrow, colored, want)
		}
		if plain := drawPanelJack(jack, switches.PortStatus{}, 6, false)[0]; plain != label {
			t.Errorf("plain label = %q, want %q", plain, label)
		}
	}
}

func TestFrontPanelBoldsJackContentsWithoutBoldingRim(t *testing.T) {
	up := switches.PortStatus{LinkUp: new(true)}
	for _, test := range []struct {
		jack  panelJack
		value string
		fill  string
	}{
		{panelJack{id: "1"}, "up", "30;36;44"},
		{panelJack{id: "1", untagged: "20"}, "20", "30;36;44"},
		{panelJack{id: "9", sfp: true}, "○○", "30;36;44"},
	} {
		lines := drawPanelJack(test.jack, up, 6, true)
		middle := lines[2]
		want := "\x1b[1m\x1b[38;2;219;229;243;48;2;" + test.fill + "m " + test.value + " \x1b[0m"
		if !strings.Contains(middle, want) || strings.Count(middle, "\x1b[1m") != 1 ||
			strings.Contains(lines[1]+lines[3], "\x1b[1m") {
			t.Errorf("expected bold %q inside a regular-weight rim: %q", test.value, lines)
		}
	}
}

func TestFrontPanelUnknownLayoutAndNarrowPanel(t *testing.T) {
	id := switches.Identity{Brand: "NETGEAR", Model: "GS324T", Firmware: "unrecognized"}
	ports := []switches.PortStatus{{Port: "g10"}, {Port: "g2"}, {Port: "g1"}, {Port: "g03"}, {Port: "g4"}}
	var out bytes.Buffer
	if err := renderFrontPanel(&out, id, "", false, ports, 25, false, panelView{}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Generic port map", "g01    g02    g03", "g04    g10"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q:\n%s", want, out.String())
		}
	}
	for line := range strings.SplitSeq(out.String(), "\n") {
		if utf8.RuneCountInString(line) > 25 {
			t.Errorf("output exceeded terminal width: %q", line)
		}
	}
	if strings.Count(out.String(), "╔") != 1 {
		t.Errorf("a narrow map should wrap inside the frame:\n%s", out.String())
	}
}

func TestFrontPanelReadsCompactNegotiatedSpeed(t *testing.T) {
	up := true
	for _, test := range []struct{ negotiated, want string }{
		{"10GFull", "10G"}, {"2.5Gbps Full", "2.5G"}, {"1000/Full", "1G"}, {"", "up"},
	} {
		port := switches.PortStatus{Enabled: &up, LinkUp: &up, Speed: "100M", Negotiated: test.negotiated}
		if got := jackState(port).label; got != test.want {
			t.Errorf("negotiated %q: got %q, want %q", test.negotiated, got, test.want)
		}
	}
}

func TestFrontPanelShowsUnknownSpeedInsideJack(t *testing.T) {
	up := true
	status := switches.PortStatus{LinkUp: &up}
	lines := drawPanelJack(panelJack{id: "1"}, status, 6, false)
	if lines[1] != "██▀▀██" || lines[2] != "▌ up ▐" || lines[3] != "▙▄▄▄▄▟" {
		t.Errorf("up should be inside the three-line copper jack: %q", lines)
	}
	const greyShoulder = "\x1b[38;2;80;94;112;48;2;80;94;112m██\x1b[0m"
	top := drawPanelJack(panelJack{id: "1"}, status, 6, true)[1]
	if !strings.HasPrefix(top, greyShoulder) || !strings.HasSuffix(top, greyShoulder) {
		t.Errorf("the grey rim should fill both sides of the copper latch: %q", top)
	}
}

func TestFrontPanelShowsNAInsideDisabledJack(t *testing.T) {
	disabled := false
	for _, color := range []bool{false, true} {
		for _, sfp := range []bool{false, true} {
			lines := drawPanelJack(panelJack{id: "2", sfp: sfp}, switches.PortStatus{Enabled: &disabled, LinkUp: &disabled}, 6, color)
			if got := regexp.MustCompile(`\x1b\[[0-9;]*m`).ReplaceAllString(lines[2], ""); got != "▌ na ▐" {
				t.Errorf("disabled port should show na inside its jack, got %q", got)
			}
		}
	}
}

func TestFrontPanelLeavesUnpluggedJackBlank(t *testing.T) {
	enabled, linkDown := true, false
	status := switches.PortStatus{Enabled: &enabled, LinkUp: &linkDown}
	ansi := regexp.MustCompile(`\x1b\[[0-9;]*m`)
	for _, color := range []bool{false, true} {
		lines := drawPanelJack(panelJack{id: "2"}, status, 6, color)
		if got := ansi.ReplaceAllString(lines[2], ""); got != "▌    ▐" || strings.TrimSpace(lines[4]) != "" {
			t.Errorf("unplugged port should have a blank jack: %q", lines)
		}
	}
}

func TestFrontPanelShowsUnknownStatusInsideJack(t *testing.T) {
	lines := drawPanelJack(panelJack{id: "1"}, switches.PortStatus{}, 6, false)
	if lines[2] != "▌ ?? ▐" {
		t.Errorf("unknown status should appear inside the socket: %q", lines)
	}
}

func TestFrontPanelUsesFiberGlyphForUnknownSFPModule(t *testing.T) {
	up, down := true, false
	jack := panelJack{id: "25", sfp: true}
	port := switches.PortStatus{LinkUp: &up, Negotiated: "10G Full"}
	if lines := drawPanelJack(jack, port, 6, false); lines[2] != "▌ ○○ ▐" || strings.TrimSpace(lines[4]) != "10G" {
		t.Errorf("connected SFP should show the default glyph and speed: %q", lines)
	}
	if lines := drawPanelJack(jack, port, 6, true); !strings.Contains(lines[2], "132;100;136m ○○ ") {
		t.Errorf("unknown media should keep the negotiated-speed color: %q", lines[2])
	}
	port.Negotiated = ""
	if lines := drawPanelJack(jack, port, 6, false); lines[2] != "▌ ○○ ▐" || strings.TrimSpace(lines[4]) != "" {
		t.Errorf("active SFP with unknown media and speed should show only the default glyph: %q", lines)
	}
	port.LinkUp = nil
	if got := drawPanelJack(jack, port, 6, false)[2]; got != "▌ ?? ▐" {
		t.Errorf("unreported SFP link state = %q, want ??", got)
	}
	port.LinkUp = &down
	if got := drawPanelJack(jack, port, 6, false)[2]; got != "▌    ▐" {
		t.Errorf("disconnected SFP center = %q, want blank", got)
	}
}

func TestFrontPanelShowsReportedSFPModule(t *testing.T) {
	up := true
	for _, test := range []struct {
		module      switches.SFPModule
		top, middle string
	}{
		{switches.SFPModuleFiber, "▛▀▀▀▀▜", "▌ ○○ ▐"},
		{switches.SFPModuleRJ45, "██▀▀██", "▌    ▐"},
		{switches.SFPModuleDAC, "▛▀▀▀▀▜", "▌ ▪▪ ▐"},
	} {
		status := switches.PortStatus{LinkUp: &up, Negotiated: "10G Full", SFPModule: test.module}
		lines := drawPanelJack(panelJack{id: "25", sfp: true}, status, 6, false)
		if lines[1] != test.top || lines[2] != test.middle || lines[3] != "▙▄▄▄▄▟" || lines[4] != " 10G  " {
			t.Errorf("module %v rendered %q", test.module, lines)
		}
	}

	description := "Downlink to lab"
	status := switches.PortStatus{LinkUp: &up, SFPModule: switches.SFPModuleFiber, Description: &description}
	if got := panelLinkArrow(status, panelUplink); got != "▼" {
		t.Errorf("the description should set the direction even on the management uplink, got %q", got)
	}
	lines := drawPanelJack(panelJack{id: "25", sfp: true}, status, 6, false)
	if lines[2] != "▌ ○○ ▐" || strings.TrimSpace(lines[4]) != "up" {
		t.Errorf("reported fiber without negotiated speed should show the module and up label: %q", lines)
	}
}

func TestFrontPanelUsesSFPDescriptionHintOnlyForUnknownMedia(t *testing.T) {
	for _, test := range []struct {
		name, description string
		sfp               bool
		reported          switches.SFPModule
		top, middle       string
	}{
		{"RJ45", "Lab sfp-rj45", true, switches.SFPModuleUnknown, "██▀▀██", "▌    ▐"},
		{"LC", "downlink SFP-LC", true, switches.SFPModuleUnknown, "▛▀▀▀▀▜", "▌ ○○ ▐"},
		{"DAC", "uplink sfp-dac", true, switches.SFPModuleUnknown, "▛▀▀▀▀▜", "▌ ▪▪ ▐"},
		{"conflicting hints", "sfp-lc sfp-dac", true, switches.SFPModuleUnknown, "▛▀▀▀▀▜", "▌    ▐"},
		{"partial token", "sfp-dac-spare", true, switches.SFPModuleUnknown, "▛▀▀▀▀▜", "▌    ▐"},
		{"reported module", "sfp-dac", true, switches.SFPModuleFiber, "▛▀▀▀▀▜", "▌ ○○ ▐"},
		{"empty cage", "sfp-rj45", true, switches.SFPModuleEmpty, "▛▀▀▀▀▜", "▌    ▐"},
		{"fixed copper", "sfp-dac", false, switches.SFPModuleUnknown, "██▀▀██", "▌    ▐"},
	} {
		t.Run(test.name, func(t *testing.T) {
			status := switches.PortStatus{LinkUp: new(false), Description: &test.description, SFPModule: test.reported}
			lines := drawPanelJack(panelJack{id: "9", sfp: test.sfp}, status, 6, false)
			if lines[1] != test.top || lines[2] != test.middle {
				t.Fatalf("rendered %q, want top %q and middle %q", lines, test.top, test.middle)
			}
		})
	}
}

func TestFrontPanelLeavesConfirmedEmptySFPCageBlank(t *testing.T) {
	down := false
	status := switches.PortStatus{LinkUp: &down, SFPModule: switches.SFPModuleEmpty}
	jack := panelJack{id: "10", sfp: true, label: "10"}
	lines := drawPanelJack(jack, status, 6, false)
	if lines[1] != "▛▀▀▀▀▜" || lines[2] != "▌    ▐" || lines[3] != "▙▄▄▄▄▟" ||
		strings.TrimSpace(lines[4]) != "" {
		t.Fatalf("want an empty cage with its normal rim, got %q", lines)
	}
	if middle := drawPanelJack(jack, status, 6, true)[2]; !strings.Contains(middle, "48;2;0;0;0m    ") {
		t.Errorf("empty cage should have a black background, got %q", middle)
	}
}

func TestFrontPanelShowsDetectedSFPWhenLinkIsDown(t *testing.T) {
	down := false
	ansi := regexp.MustCompile(`\x1b\[[0-9;]*m`)
	for module, want := range map[switches.SFPModule]string{
		switches.SFPModuleFiber: "▌ ○○ ▐",
		switches.SFPModuleDAC:   "▌ ▪▪ ▐",
	} {
		for _, color := range []bool{false, true} {
			status := switches.PortStatus{LinkUp: &down, SFPModule: module}
			lines := drawPanelJack(panelJack{id: "9", sfp: true}, status, 6, color)
			if got := ansi.ReplaceAllString(lines[2], ""); got != want {
				t.Errorf("module %v, color %v: got %q, want %q", module, color, got, want)
			}
			if color {
				if !strings.Contains(lines[2], ";48;2;0;0;0m") || strings.TrimSpace(lines[4]) != "" {
					t.Errorf("module %v should use black with no down label in color mode: %q", module, lines)
				}
			} else if strings.TrimSpace(lines[4]) != "down" {
				t.Errorf("module %v should show down in text mode: %q", module, lines)
			}
		}
	}
}

func TestFrontPanelPlacesSpeedLegendBesideChassis(t *testing.T) {
	id := switches.Identity{Brand: "NETGEAR", Model: "GS308T", Hardware: "1", Firmware: "1.0.5.12", Boot: "1.0.0.1"}
	ansi := regexp.MustCompile(`\x1b\[[0-9;]*m`)
	for _, test := range []struct {
		width int
		side  bool
	}{{80, true}, {46, false}} {
		var out bytes.Buffer
		if err := renderFrontPanel(&out, id, "", false, nil, test.width, true, panelView{}); err != nil {
			t.Fatal(err)
		}
		text := ansi.ReplaceAllString(out.String(), "")
		top, bottom, firstSpeed, lastSpeed := -1, -1, -1, -1
		for i, line := range strings.Split(text, "\n") {
			switch {
			case strings.HasPrefix(line, "╔"):
				top = i
			case strings.HasPrefix(line, "╚"):
				bottom = i
			}
			if strings.Contains(line, "[  ] 10M") {
				firstSpeed = i
			}
			if strings.Contains(line, "[  ] 1G") {
				lastSpeed = i
			}
		}
		alignment := (firstSpeed - top) - (bottom - lastSpeed)
		if strings.Count(text, "[  ] 10M") != 1 || firstSpeed < 0 || lastSpeed < firstSpeed ||
			test.side && (firstSpeed <= top || lastSpeed >= bottom || alignment < -1 || alignment > 1) ||
			!test.side && firstSpeed <= bottom {
			t.Errorf("width %d: misplaced speed legend:\n%s", test.width, text)
		}
		for line := range strings.SplitSeq(text, "\n") {
			if utf8.RuneCountInString(line) > test.width {
				t.Errorf("width %d: line exceeded available space: %q", test.width, line)
			}
		}
		if strings.Index(text, "Firmware:") < strings.Index(text, "[  ] 1G") {
			t.Errorf("width %d: firmware precedes the legend:\n%s", test.width, text)
		}
		for _, explanation := range []string{
			"Nothing connected", "nothing connected", "Disabled", "speed unavailable", "No reading",
			"[  ] 2.5G", "[  ] 5G", "[  ] 10G",
		} {
			if strings.Contains(text, explanation) {
				t.Errorf("width %d: legend includes status explanation %q", test.width, explanation)
			}
		}
	}
}

func TestFrontPanelGenericLegendOnlyShowsNegotiatedRates(t *testing.T) {
	up := true
	ports := []switches.PortStatus{
		{Port: "1", LinkUp: &up, Negotiated: "2.5Gbps Full"},
		{Port: "2", LinkUp: &up, Speed: "10G"},
	}
	var out bytes.Buffer
	if err := renderFrontPanel(&out, switches.Identity{Model: "Fixture"}, "", false, ports, 80, true, panelView{}); err != nil {
		t.Fatal(err)
	}
	text := regexp.MustCompile(`\x1b\[[0-9;]*m`).ReplaceAllString(out.String(), "")
	if !strings.Contains(text, "[  ] 2.5G") || strings.Count(text, "[  ]") != 1 {
		t.Errorf("generic legend should show just the observed speed:\n%s", text)
	}
}

func TestFrontPanel48PortLegendBelowChassis(t *testing.T) {
	id := switches.Identity{Brand: "TRENDnet", Model: "TEG-3524S"}
	for _, width := range []int{80, 160, 200} {
		var out bytes.Buffer
		if err := renderFrontPanel(&out, id, "", true, nil, width, true, panelView{}); err != nil {
			t.Fatal(err)
		}
		text := regexp.MustCompile(`\x1b\[[0-9;]*m`).ReplaceAllString(out.String(), "")
		frameEnd := strings.LastIndex(text, "╝\n")
		legend := strings.Index(text, "[  ] 10M")
		if frameEnd < 0 || legend <= frameEnd {
			t.Errorf("width %d: speed legend should start below the last frame:\n%s", width, text)
		}
		if width == 200 {
			if strings.Count(text, "╔") != 1 || strings.Contains(text, "Left bank") {
				t.Errorf("full-width chassis should fit in one frame:\n%s", text)
			}
		} else {
			left, right, split := strings.Cut(text, "Right bank")
			if !split || strings.Count(text, "╔") != 2 || !strings.Contains(left, "Left bank") ||
				!strings.Contains(left, "23") || !strings.Contains(left, "24") ||
				!strings.Contains(right, "25") || !strings.Contains(right, "26") ||
				!strings.Contains(right, "49     51") || !strings.Contains(right, "50     52") {
				t.Errorf("width %d: two physical halves did not preserve the stacked port pairs:\n%s", width, text)
			}
		}
		for line := range strings.SplitSeq(text, "\n") {
			if utf8.RuneCountInString(line) > width {
				t.Errorf("width %d: line exceeded available space: %q", width, line)
			}
		}
	}
}

func TestFrontPanelDoesNotDrawNETGEARTelnetLAGs(t *testing.T) {
	device := testPanelTelnet{}
	var out bytes.Buffer
	c := console{out: &out, promptHost: "rack-switch:2323", device: &switches.Connection{
		Session: device, Family: "NETGEAR GS308T Remote Diagnostics CLI", Services: switches.Services{PortVLAN: device},
	}}
	if err := c.execute(t.Context(), []string{"show", "visual"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "NETGEAR GS308T (rack-switch)") {
		t.Errorf("missing management hostname in chassis header:\n%s", out.String())
	}
	for _, unexpected := range []string{"l1", "Generic", ":2323"} {
		if strings.Contains(out.String(), unexpected) {
			t.Errorf("unexpected %q:\n%s", unexpected, out.String())
		}
	}
}

func TestFrontPanelFlintRearLabels(t *testing.T) {
	id := switches.Identity{Brand: "OpenWrt", Model: "GL.iNet GL-MT6000"}
	var out bytes.Buffer
	if err := renderFrontPanel(&out, id, "", false, []switches.PortStatus{{Port: "lan1"}}, 80, false, panelView{}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"GL.iNet GL-MT6000", "WAN/LAN01", "LAN02", "LAN05"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "Generic") || strings.Contains(out.String(), "rear panel") {
		t.Fatalf("rear layout should have an ordinary device title:\n%s", out.String())
	}
}

type testPanelTelnet struct{}

type testPanelUnavailableInventory struct{ testPanelTelnet }

func (testPanelUnavailableInventory) Inventory(context.Context) (switches.Inventory, error) {
	return switches.Inventory{}, errors.New("LAG inventory unavailable")
}

func (testPanelTelnet) Identity() switches.Identity {
	return switches.Identity{Brand: "NETGEAR", Model: "GS308T", Firmware: "1.0.5.12", Boot: "1.0.0.1"}
}

func (testPanelTelnet) Close() {}

func (testPanelTelnet) PortVLANs(_ context.Context) ([]switches.PortVLAN, error) {
	return []switches.PortVLAN{{Port: "g1", PVID: 1}, {Port: "g2", PVID: 20}, {Port: "l1", PVID: 10}}, nil
}

func (testPanelTelnet) VLANs(context.Context) ([]switches.VLAN, error) {
	return []switches.VLAN{
		{ID: 10, Untagged: []string{"l1"}},
		{ID: 20, Tagged: []string{"g2"}},
		{ID: 4094, Untagged: []string{"g1"}},
	}, nil
}
