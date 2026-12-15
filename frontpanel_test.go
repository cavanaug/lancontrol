package main

import (
	"bytes"
	"context"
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
	dir, err := filepath.Abs("internal/tplinkjetstream/testdata/sg2008")
	if err != nil {
		t.Fatal(err)
	}
	target := (&url.URL{Scheme: "jetstream-fixture", Path: dir}).String()
	var out, stderr bytes.Buffer
	err = run(t.Context(), []string{"command", "--host", target, "show", "front-panel"}, os.Stdin, &out, &stderr)
	if err != nil {
		t.Fatalf("show front-panel: %v (%s)", err, stderr.String())
	}
	for _, text := range []string{"TP-Link", "SG2008", "draft", "1/0/7"} {
		if !strings.Contains(out.String(), text) {
			t.Errorf("front panel missing %q:\n%s", text, out.String())
		}
	}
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

func TestFrontPanelShownOnShellConnect(t *testing.T) {
	dir, err := filepath.Abs("internal/tplinkjetstream/testdata/sg2008")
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
	if !strings.Contains(out.String(), "╔") || !strings.Contains(out.String(), "1/0/7") {
		t.Errorf("connect did not show the front panel:\n%s", out.String())
	}
}

func TestFrontPanelMarksSelectedUplinkInsideJack(t *testing.T) {
	dir, err := filepath.Abs("internal/tplinkjetstream/testdata/sg2008")
	if err != nil {
		t.Fatal(err)
	}
	target := (&url.URL{Scheme: "jetstream-fixture", Path: dir}).String()
	var out, stderr bytes.Buffer
	err = run(t.Context(), []string{"command", "--host", target, "show", "front-panel", "uplink", "1/0/2"}, os.Stdin, &out, &stderr)
	if err != nil {
		t.Fatalf("show front-panel uplink: %v (%s)", err, stderr.String())
	}
	if !strings.Contains(out.String(), "▛▲ ▜") || !strings.Contains(out.String(), "▙up▟") {
		t.Errorf("uplink marker should be inside the same socket as up:\n%s", out.String())
	}
}

func TestFrontPanelPhysicalOrderAndSpeed(t *testing.T) {
	id := switches.Identity{Brand: "NETGEAR", Model: "GS324T", Firmware: "1.0.0.43", Boot: "B1.0.0.5"}
	up, down := true, false
	ports := []switches.PortStatus{
		{Port: "g25", LinkUp: &up, Speed: "10G", Negotiated: "1000M Full"},
		{Port: "g4", LinkUp: &up, Speed: "1G"},
		{Port: "g2", LinkUp: &down, Speed: "1G"},
		{Port: "g1", LinkUp: &up, Negotiated: "2.5Gbps Full"},
	}
	var out bytes.Buffer
	if err := renderFrontPanel(&out, id, "", false, ports, 80, false, ""); err != nil {
		t.Fatal(err)
	}
	want := []string{"1    3    5", "2    4    6", "25F  26F", "▛▘▝▜", "▙▖▗▟", "2.5G", "1G", "up"}
	for _, text := range want {
		if !strings.Contains(out.String(), text) {
			t.Errorf("missing %q:\n%s", text, out.String())
		}
	}
	topLabels := strings.Index(out.String(), "1    3    5")
	upperJacks := strings.Index(out.String(), "▛▘▝▜")
	lowerJacks := strings.Index(out.String(), "▙▖▗▟")
	bottomLabels := strings.Index(out.String(), "2    4    6")
	if topLabels < 0 || upperJacks <= topLabels || lowerJacks <= upperJacks || bottomLabels <= lowerJacks {
		t.Errorf("port numbers should sit outside the stacked jacks:\n%s", out.String())
	}
	if !regexp.MustCompile(`▛▀▀▜ ▛up▜[^\n]*\n║ ▙▖▗▟ ▙▖▗▟`).MatchString(out.String()) {
		t.Errorf("copper jacks should stay two lines tall next to SFP cages:\n%s", out.String())
	}
	for _, text := range []string{"Generic", "10G", "g25"} {
		if strings.Contains(out.String(), text) {
			t.Errorf("unexpected %q:\n%s", text, out.String())
		}
	}
	out.Reset()
	if err := renderFrontPanel(&out, id, "", false, ports, 80, true, ""); err != nil {
		t.Fatal(err)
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

func TestFrontPanelUnknownLayoutAndNarrowPanel(t *testing.T) {
	id := switches.Identity{Brand: "NETGEAR", Model: "GS324T", Firmware: "unrecognized"}
	ports := []switches.PortStatus{{Port: "g10"}, {Port: "g2"}, {Port: "g1"}, {Port: "g3"}, {Port: "g4"}}
	var out bytes.Buffer
	if err := renderFrontPanel(&out, id, "", false, ports, 25, false, ""); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Generic port map", "g1   g2   g3   g4", "g10", "continued"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q:\n%s", want, out.String())
		}
	}
	for line := range strings.SplitSeq(out.String(), "\n") {
		if utf8.RuneCountInString(line) > 25 {
			t.Errorf("output exceeded terminal width: %q", line)
		}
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
	for _, test := range []struct {
		jack        panelJack
		top, bottom string
	}{
		{panelJack{id: "1", tabUp: true}, "▛▘▝▜", "▙up▟"},
		{panelJack{id: "2"}, "▛up▜", "▙▖▗▟"},
		{panelJack{id: "25", fiber: true}, " up ", "╶──╴"},
		{panelJack{id: "25", fiber: true, uplink: true}, " up ", "╶▲─╴"},
	} {
		lines := drawPanelJack(test.jack, status, 4, false)
		if lines[1] != test.top || lines[2] != test.bottom || strings.TrimSpace(lines[3]) != "" {
			t.Errorf("port %s: up should be inside the jack with its latch preserved, got %q", test.jack.id, lines)
		}
	}
}

func TestFrontPanelShowsNAInsideDisabledJack(t *testing.T) {
	disabled := false
	for _, color := range []bool{false, true} {
		lines := drawPanelJack(panelJack{id: "2"}, switches.PortStatus{Enabled: &disabled}, 4, color)
		if got := regexp.MustCompile(`\x1b\[[0-9;]*m`).ReplaceAllString(lines[1], ""); got != "▛na▜" {
			t.Errorf("disabled port should show na inside its jack, got %q", got)
		}
		fiber := drawPanelJack(panelJack{id: "25", fiber: true}, switches.PortStatus{Enabled: &disabled}, 4, color)
		if got := regexp.MustCompile(`\x1b\[[0-9;]*m`).ReplaceAllString(fiber[1], ""); got != " na " {
			t.Errorf("disabled fiber port should center na inside its cage, got %q", got)
		}
	}
}

func TestFrontPanelShowsUnknownStatusInsideJack(t *testing.T) {
	lines := drawPanelJack(panelJack{id: "1", tabUp: true}, switches.PortStatus{}, 4, false)
	if lines[2] != "▙??▟" || strings.TrimSpace(lines[3]) != "" {
		t.Errorf("unknown status should appear inside the socket: %q", lines)
	}
}

func TestFrontPanelShowsModuleInConnectedSFP(t *testing.T) {
	up, down := true, false
	jack := panelJack{id: "25", fiber: true}
	port := switches.PortStatus{LinkUp: &up, Negotiated: "10G Full"}
	if got := drawPanelJack(jack, port, 4, false)[1]; got != "▕▪▪▏" {
		t.Errorf("connected SFP center = %q, want the twin-opening glyph", got)
	}
	port.LinkUp = &down
	if got := drawPanelJack(jack, port, 4, false)[1]; got != "    " {
		t.Errorf("disconnected SFP center = %q, want an empty slot", got)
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
		if err := renderFrontPanel(&out, id, "", false, nil, test.width, true, ""); err != nil {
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
	if err := renderFrontPanel(&out, switches.Identity{Model: "Fixture"}, "", false, ports, 80, true, ""); err != nil {
		t.Fatal(err)
	}
	text := regexp.MustCompile(`\x1b\[[0-9;]*m`).ReplaceAllString(out.String(), "")
	if !strings.Contains(text, "[  ] 2.5G") || strings.Count(text, "[  ]") != 1 {
		t.Errorf("generic legend should show just the observed speed:\n%s", text)
	}
}

func TestFrontPanel48PortLegendBelowChassis(t *testing.T) {
	id := switches.Identity{Brand: "TRENDnet", Model: "TEG-3524S", Hardware: "v1.0R"}
	for _, width := range []int{80, 160} {
		var out bytes.Buffer
		if err := renderFrontPanel(&out, id, "", true, nil, width, true, ""); err != nil {
			t.Fatal(err)
		}
		text := regexp.MustCompile(`\x1b\[[0-9;]*m`).ReplaceAllString(out.String(), "")
		frameEnd := strings.LastIndex(text, "╝\n")
		legend := strings.Index(text, "[  ] 10M")
		if frameEnd < 0 || legend <= frameEnd {
			t.Errorf("width %d: speed legend should start below the last frame:\n%s", width, text)
		}
	}
}

func TestFrontPanelDoesNotDrawNETGEARTelnetLAGs(t *testing.T) {
	device := testPanelTelnet{}
	var out bytes.Buffer
	c := console{out: &out, promptHost: "rack-switch:2323", device: &switches.Connection{
		Session: device, Family: "NETGEAR GS308T Remote Diagnostics CLI", Services: switches.Services{PortVLAN: device},
	}}
	if err := c.execute(t.Context(), []string{"show", "front-panel"}); err != nil {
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
	id := switches.Identity{Brand: "OpenWrt", Model: "GL.iNet GL-MT6000", Hardware: "glinet,gl-mt6000"}
	var out bytes.Buffer
	if err := renderFrontPanel(&out, id, "", false, []switches.PortStatus{{Port: "lan1"}}, 80, false, ""); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"GL.iNet GL-MT6000", "WAN/LAN1", "LAN2", "LAN5"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "Generic") || strings.Contains(out.String(), "rear panel") {
		t.Fatalf("rear layout should have an ordinary device title:\n%s", out.String())
	}
}

type testPanelTelnet struct{}

func (testPanelTelnet) Identity() switches.Identity {
	return switches.Identity{Brand: "NETGEAR", Model: "GS308T", Firmware: "1.0.5.12", Boot: "1.0.0.1"}
}

func (testPanelTelnet) Close() {}

func (testPanelTelnet) PortVLANs(_ context.Context) ([]switches.PortVLAN, error) {
	return []switches.PortVLAN{{Port: "g1"}, {Port: "l1"}}, nil
}
