package wificli

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"charm.land/lipgloss/v2"

	"github.com/cavanaug/lancontrol/internal/firmware"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

func TestShowVisual(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		in   string
	}{
		{"command", []string{"command", "--host", "ssh://root@ap:2222", "show", "visual"}, ""},
		{"shell", []string{"shell", "connect", "ap"}, "show capabilities\nshow visual\nexit\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cli := CLI{Connect: func(context.Context, Target) (wireless.Backend, error) {
				return &visualAP{}, nil
			}}
			var out, stderr bytes.Buffer
			if code := cli.Run(t.Context(), tc.args, strings.NewReader(tc.in), &out, &stderr); code != 0 {
				t.Fatalf("exit %d: %s", code, &stderr)
			}
			for _, want := range []string{
				`FixtureCo Lab "AP" (ap)`, "Visual-Wireless ║", "▛▀", "▀▜", "╭╴     ╶╮", "━━┻━━", "2.4 GHz", "5 GHz", "6 GHz",
				"■ UP", "CH 6  20 MHz", "CH ?  ?", `Guest "IoT"`, "WPA2 PPSK", "VLAN 30 - Sensors", "VLAN 70", "VLAN ?",
				"Open", "WPA3", "TX 17 dBm", "23% busy",
			} {
				if !strings.Contains(out.String(), want) {
					t.Errorf("missing %q in:\n%s", want, &out)
				}
			}
			if strings.Contains(out.String(), "\x1b") || strings.Contains(out.String(), "2 credentials") ||
				strings.Contains(out.String(), "2437 MHz") || strings.Contains(out.String(), "WIDTH") {
				t.Fatalf("unexpected output:\n%s", &out)
			}
			if strings.Contains(out.String(), "91% busy") || strings.Contains(out.String(), "95% busy") {
				t.Fatalf("included survey values from another channel:\n%s", &out)
			}
			if tc.name == "shell" && !strings.Contains(out.String(), "\nshow visual\n") {
				t.Fatal("show visual is missing from capabilities")
			}
			view := out.String()
			if strings.Index(view, "6 GHz") > strings.Index(view, "5 GHz") ||
				strings.Index(view, "5 GHz") > strings.Index(view, "2.4 GHz") {
				t.Errorf("expected 6 GHz, 5 GHz, then 2.4 GHz:\n%s", view)
			}
			if !strings.Contains(view, "▜  ▛") || !strings.Contains(view, "┐  ┌") || !strings.Contains(view, "│  │") {
				t.Errorf("expected a two-space gap between adjacent radio bays and their SSID columns:\n%s", view)
			}
			var frameWidth int
			lines := strings.Split(view, "\n")
			for i, row := range lines {
				if strings.HasPrefix(row, "╔") {
					frameWidth = lipgloss.Width(row)
				}
				if strings.HasPrefix(row, "║") && lipgloss.Width(row) != frameWidth {
					t.Errorf("row width %d instead of %d: %q", lipgloss.Width(row), frameWidth, row)
				}
				if strings.Contains(row, "Visual-Wireless") && (i+1 == len(lines) ||
					strings.Trim(lines[i+1], "║ ") != "" || lipgloss.Width(lines[i+1]) != frameWidth) {
					t.Errorf("expected a blank frame row below the device heading:\n%s", view)
				}
			}
			bays := 3
			if tc.name == "shell" {
				bays *= 2 // Automatic connection view and explicit refresh.
			}
			assertEqualVisualWidths(t, view, bays)
			for _, want := range []string{"WPA2 PPSK 1", "Open 0", "VLAN 1 - LAN 0 │", "WPA3 ?", "VLAN 30 - Sensors │", "VLAN 70 │"} {
				if !strings.Contains(strings.Join(strings.Fields(out.String()), " "), want) {
					t.Errorf("missing state %q in:\n%s", want, &out)
				}
			}
		})
	}
}

func TestShowVisualPPSKStationCountsRequireVLANAttribution(t *testing.T) {
	for _, tc := range []struct {
		name       string
		second     int
		singleVLAN bool
		want       []string
	}{
		{"known VLANs", 30, false, []string{"├ VLAN 30 - Sensors 2", "└ VLAN 70 0"}},
		{"partly unknown", 0, false, []string{"├ VLAN 30 - Sensors", "└ VLAN 70"}},
		{"shared VLAN", 0, true, []string{"└ VLAN 30 - Sensors 2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cli := CLI{Connect: func(context.Context, Target) (wireless.Backend, error) {
				return &visualVLANAP{second: tc.second, singleVLAN: tc.singleVLAN}, nil
			}}
			var out, stderr bytes.Buffer
			if code := cli.Run(t.Context(), []string{"command", "--host", "ssh://root@ap", "show", "visual"},
				strings.NewReader(""), &out, &stderr); code != 0 {
				t.Fatalf("exit %d: %s", code, &stderr)
			}
			cells := make(map[string]bool)
			for line := range strings.SplitSeq(out.String(), "\n") {
				for cell := range strings.SplitSeq(line, "│") {
					cells[strings.Join(strings.Fields(cell), " ")] = true
				}
			}
			for _, want := range append(tc.want, `Guest "IoT" WPA2 PPSK 2`) {
				if !cells[want] {
					t.Errorf("missing cell %q in:\n%s", want, &out)
				}
			}
		})
	}
}

func TestVisualAlignsPPSKVLANNameSeparators(t *testing.T) {
	card := &visualCard{
		wlan: wireless.WLANState{SSID: "Fixture PPSK"},
		instances: []wireless.Instance{{
			Security: wireless.WPA2, CredentialCount: new(3),
			VLANDestinations: []wireless.VLANDestination{
				{ID: 1, Name: "LAN"}, {ID: 40, Name: "IoT"}, {ID: 100, Name: "Guest"},
			},
		}},
	}
	var out bytes.Buffer
	if err := renderVisual(&out, "Fixture", []*visualLane{{cards: []*visualCard{card}}}, true, nil, 0, false); err != nil {
		t.Fatal(err)
	}
	view := out.String()
	for _, want := range []string{"├ VLAN 1   - LAN", "├ VLAN 40  - IoT", "└ VLAN 100 - Guest"} {
		if !strings.Contains(view, want) {
			t.Errorf("missing aligned VLAN label %q in:\n%s", want, view)
		}
	}
}

type visualVLANAP struct {
	visualAP
	second     int
	singleVLAN bool
}

func (ap *visualVLANAP) WLANs(ctx context.Context) ([]wireless.WLANState, error) {
	wlans, err := ap.visualAP.WLANs(ctx)
	if ap.singleVLAN {
		wlans[0].Instances[0].VLANDestinations = []wireless.VLANDestination{{ID: 30, Name: "Sensors"}}
	}
	return wlans, err
}

func (ap *visualVLANAP) Clients(context.Context) ([]wireless.Client, error) {
	return []wireless.Client{
		{RadioID: "radio0", Interface: "ap0", MAC: "02:00:00:00:00:01", VLAN: 30},
		{RadioID: "radio0", Interface: "ap0", MAC: "02:00:00:00:00:02", VLAN: ap.second},
		{RadioID: "radio0", Interface: "ap0", MAC: "02:00:00:00:00:01", VLAN: 30},
	}, nil
}

func TestShellShowsVisualOnConnect(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		in   string
	}{
		{"connect in shell", []string{"shell"}, "connect ap\nexit\n"},
		{"connect at startup", []string{"connect", "ap"}, "exit\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cli := CLI{Connect: func(context.Context, Target) (wireless.Backend, error) {
				return &visualAP{}, nil
			}}
			var out, stderr bytes.Buffer
			if code := cli.Run(t.Context(), tc.args, strings.NewReader(tc.in), &out, &stderr); code != 0 {
				t.Fatalf("exit %d: %s", code, &stderr)
			}
			if view, _, found := strings.Cut(out.String(), "Connected to "); !found ||
				strings.Count(view, "╔") != 1 || !strings.Contains(view, "VLAN 30 - Sensors") {
				t.Fatalf("expected the visual before the connection banner:\n%s", &out)
			}
		})
	}
}

func TestShellShowsAvailableFirmwareAfterVisual(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want bool
	}{
		{"live", []string{"connect", "ap"}, true},
		{"replay", []string{"connect", "--replay", "fixture"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ap := &visualReleaseAP{}
			cli := CLI{Connect: func(context.Context, Target) (wireless.Backend, error) { return ap, nil }}
			var out, stderr bytes.Buffer
			if code := cli.Run(t.Context(), tc.args, strings.NewReader("exit\n"), &out, &stderr); code != 0 {
				t.Fatalf("exit %d: %s", code, &stderr)
			}
			view := strings.Index(out.String(), "Visual-Wireless")
			notice := strings.Index(out.String(), "New OpenWrt firmware release available:")
			if tc.want {
				if view < 0 || notice < view || !strings.Contains(out.String(), "25.12.7") ||
					!strings.Contains(out.String(), "Use lanctl to perform firmware upgrades.") || ap.checks != 1 {
					t.Fatalf("expected a release notice after the visual:\n%s", &out)
				}
			} else if notice >= 0 || ap.checks != 0 {
				t.Fatalf("replay unexpectedly checked for releases:\n%s", &out)
			}
		})
	}
}

func TestShowImagesCommands(t *testing.T) {
	for _, tc := range []struct {
		name   string
		args   []string
		input  string
		checks int
		want   string
	}{
		{"available", []string{"command", "--host", "ap", "show", "images", "available"}, "", 1, "25.12.7"},
		{"available in shell", []string{"connect", "ap"}, "show images available\nexit\n", 2, "25.12.7"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ap := &visualReleaseAP{}
			cli := CLI{Connect: func(context.Context, Target) (wireless.Backend, error) { return ap, nil }}
			var out, stderr bytes.Buffer
			if code := cli.Run(t.Context(), tc.args, strings.NewReader(tc.input), &out, &stderr); code != 0 {
				t.Fatalf("exit %d: %s", code, &stderr)
			}
			if ap.checks != tc.checks || !strings.Contains(out.String(), tc.want) ||
				!strings.Contains(out.String(), "Use lanctl to perform firmware upgrades.") {
				t.Fatalf("unexpected images output (%d release lookups):\n%s", ap.checks, &out)
			}
		})
	}
}

func TestInteractiveConnectDoesNotWaitForFirmwareCatalog(t *testing.T) {
	ap := &visualReleaseAP{releaseGate: make(chan struct{})}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var out bytes.Buffer
	s := console{
		cli: CLI{Connect: func(context.Context, Target) (wireless.Backend, error) { return ap, nil }},
		out: &out, interactive: true,
	}
	t.Cleanup(s.disconnect)

	connected := make(chan error, 1)
	go func() { connected <- s.execute(ctx, []string{"connect", "ap"}) }()
	select {
	case err := <-connected:
		if err != nil || !strings.Contains(out.String(), "Connected to ") ||
			!strings.Contains(out.String(), "Checking OpenWrt firmware releases in the background.") {
			t.Fatalf("connect failed: %v\n%s", err, &out)
		}
	case <-time.After(time.Second):
		t.Error("interactive connect waited for the firmware catalog")
		cancel()
		<-connected
	}
}

type visualReleaseAP struct {
	visualAP
	checks      int
	releaseGate chan struct{}
}

func (ap *visualReleaseAP) OpenWrtReleases(ctx context.Context) (firmware.OpenWrtReleaseInventory, error) {
	ap.checks++
	if ap.releaseGate != nil {
		select {
		case <-ap.releaseGate:
		case <-ctx.Done():
			return firmware.OpenWrtReleaseInventory{}, ctx.Err()
		}
	}
	return firmware.OpenWrtReleaseInventory{
		Running: firmware.ImageBuild{Version: "25.12.6"}, Latest: firmware.ImageBuild{Version: "25.12.7"}, SingleImage: true,
	}, nil
}

func TestShellConnectionSurvivesAnUnavailableVisual(t *testing.T) {
	cli := CLI{Connect: func(context.Context, Target) (wireless.Backend, error) {
		return &unavailableVisualAP{}, nil
	}}
	var out, stderr bytes.Buffer
	if code := cli.Run(t.Context(), []string{"connect", "ap"}, strings.NewReader("show device\nexit\n"), &out, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, &stderr)
	}
	if !strings.Contains(out.String(), "Visual unavailable: radio or WLAN inventory failed") ||
		!strings.Contains(out.String(), "FixtureCo Lab \"AP\"\nFirmware:") {
		t.Fatalf("expected a visual error and a usable connection:\n%s", &out)
	}
}

type unavailableVisualAP struct{ visualAP }

func (*unavailableVisualAP) Radios(context.Context) ([]wireless.Radio, error) {
	return nil, wireless.OperationFailed("radio or WLAN inventory failed")
}

func (*unavailableVisualAP) WLANs(context.Context) ([]wireless.WLANState, error) {
	return nil, wireless.OperationFailed("radio or WLAN inventory failed")
}

func TestVisualFitsNarrowTerminal(t *testing.T) {
	ap := &visualAP{}
	radios, _ := ap.Radios(t.Context())
	radios[1].Up = new(false)
	wlans, _ := ap.WLANs(t.Context())
	wlans[0].SSID = "非常に長いSSID「引用符」"
	var out bytes.Buffer
	if err := renderVisual(&out, "test", visualLanes(radios, wlans), true, nil, 34, true); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "\x1b[") || strings.Count(out.String(), "╔") != 3 {
		t.Fatalf("expected one colored panel per radio:\n%s", &out)
	}
	for row := range strings.SplitSeq(out.String(), "\n") {
		if lipgloss.Width(row) > 34 {
			t.Errorf("row exceeds terminal width: %q", row)
		}
	}
}

func TestVisualWPASecurityLabelsShareColor(t *testing.T) {
	for _, tc := range []struct {
		label    string
		security wireless.Security
		keys     int
	}{
		{"WPA2", wireless.WPA2, 1},
		{"WPA2 PPSK", wireless.WPA2, 2},
		{"WPA3", wireless.WPA3, 1},
		{"WPA2/WPA3", wireless.Transition, 1},
	} {
		card := &visualCard{
			wlan:      wireless.WLANState{SSID: "Fixture"},
			instances: []wireless.Instance{{Security: tc.security, CredentialCount: &tc.keys}},
		}
		rows := visualPalette(true).ssidCard(card, wireless.Radio{}, nil, visualCardColumns{}, 40)
		if !strings.Contains(strings.Join(rows, "\n"), "\x1b[38;2;233;202;155m"+tc.label+"\x1b[0m") {
			t.Errorf("%s did not use the shared WPA color", tc.label)
		}
	}
}

func TestRadioBayAlignsTelemetry(t *testing.T) {
	lane := &visualLane{radio: wireless.Radio{
		Band: wireless.Band5GHz, Up: new(true), Channel: new(36), FrequencyMHz: new(5180), WidthMHz: new(80),
		TxPowerDBm: new(20),
	}, utilization: new(14.0)}
	rows := visualPalette(false).radioBay(lane, 42)
	columns := func(row, left, right string) (int, int) {
		t.Helper()
		l, r := strings.Index(row, left), strings.Index(row, right)
		if l < 0 || r < 0 {
			t.Fatalf("missing %q or %q in %q", left, right, row)
		}
		return lipgloss.Width(row[:l]) + lipgloss.Width(left), lipgloss.Width(row[:r])
	}
	if strings.ContainsAny(rows[1]+rows[5], "0123456789") {
		t.Errorf("expected a blank information row above and below the radio details: %q / %q", rows[1], rows[5])
	}
	left, right := columns(rows[2], "5 GHz", "■ UP")
	if l, r := columns(rows[3], "CH 36", "80 MHz"); l != left || r != right || r-l != 2 {
		t.Errorf("channel and width should align with band and state, two columns apart: %q", rows[3])
	}
	if l, r := columns(rows[4], "TX 20 dBm", "14% busy"); l != left || r != right {
		t.Errorf("power and utilization are not aligned with band and state: %q", rows[4])
	}
	colored := visualPalette(true).radioBay(lane, 42)[2]
	if !strings.Contains(colored, "\x1b[1;38;2;139;225;161m■ UP\x1b[0m") {
		t.Errorf("UP is not bold and green: %q", colored)
	}
}

func TestVisualSizesBaysToKeepCardHeadersOnOneLine(t *testing.T) {
	radios := []wireless.Radio{
		{ID: "r0", Band: wireless.Band2GHz}, {ID: "r1", Band: wireless.Band5GHz},
	}
	wlans := []wireless.WLANState{
		{SSID: "Fixture-IoT-Lab", NativeSecurity: "psk-mixed", Instances: []wireless.Instance{
			{RadioID: "r0", Interface: "ap0"},
		}},
		{SSID: "Fixture-Guest", Security: wireless.WPA2, Instances: []wireless.Instance{
			{RadioID: "r0", Interface: "ap1"},
		}},
		{SSID: "Fixture", Security: wireless.WPA2, Instances: []wireless.Instance{
			{RadioID: "r1", Interface: "ap2"},
		}},
	}
	stations := map[visualBSS][]wireless.Client{{"r0", "ap0"}: {{MAC: "02:00:00:00:00:01"}}}
	lanes := visualLanes(radios, wlans)
	for _, tc := range []struct {
		name   string
		width  int
		panels int
	}{
		{"wide terminal", 100, 1},
		{"narrower terminal", 76, 2},
		{"redirected output", 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			if err := renderVisual(&out, "fixture", lanes, true, stations, tc.width, false); err != nil {
				t.Fatal(err)
			}
			if got := strings.Count(out.String(), "╔"); got != tc.panels {
				t.Errorf("got %d panels; want %d", got, tc.panels)
			}
			assertEqualVisualWidths(t, out.String(), 2)
			got := make(map[string]bool)
			var headings []string
			var securityOffsets []int
			for line := range strings.SplitSeq(out.String(), "\n") {
				if tc.width != 0 && lipgloss.Width(line) > tc.width {
					t.Errorf("row exceeds terminal width: %q", line)
				}
				for cell := range strings.SplitSeq(line, "│") {
					words := strings.Join(strings.Fields(cell), " ")
					got[words] = true
					switch words {
					case "SSID Security Stations":
						headings = append(headings, cell)
					case "Fixture-Guest WPA2 0", "Fixture WPA2 0":
						securityOffsets = append(securityOffsets, strings.Index(cell, "WPA2"))
					}
				}
			}
			if len(headings) != 2 || headings[0] != headings[1] {
				t.Errorf("card headings are not aligned across bays: %q", headings)
			}
			if len(securityOffsets) != 2 || securityOffsets[0] != securityOffsets[1] {
				t.Errorf("WPA2 is not aligned across bays: column offsets %v", securityOffsets)
			}
			for _, want := range []string{"Fixture-IoT-Lab psk-mixed 1", "Fixture-Guest WPA2 0", "Fixture WPA2 0"} {
				if !got[want] {
					t.Errorf("card header %q is split or missing:\n%s", want, &out)
				}
			}
		})
	}
}

func assertEqualVisualWidths(t *testing.T, view string, radios int) {
	t.Helper()
	bayWidth, cardWidth, bays := 0, 0, 0
	for line := range strings.SplitSeq(view, "\n") {
		for field := range strings.FieldsSeq(line) {
			switch {
			case strings.HasPrefix(field, "▛"):
				width := lipgloss.Width(field)
				if bays == 0 {
					bayWidth = width
				} else if width != bayWidth {
					t.Errorf("radio bay is %d columns wide; first bay is %d", width, bayWidth)
				}
				bays++
			case strings.HasPrefix(field, "┌") && strings.HasSuffix(field, "┐") && !strings.Contains(field, "┬"):
				// The table frame on a single-bay row ends with another border.
				if !strings.Contains(line, "│") {
					continue
				}
				width := lipgloss.Width(field)
				if cardWidth == 0 {
					cardWidth = width
				} else if width != cardWidth {
					t.Errorf("SSID card is %d columns wide; first card is %d", width, cardWidth)
				}
			}
		}
	}
	if bays != radios || cardWidth == 0 {
		t.Errorf("expected %d radio bays and at least one SSID card; saw %d bays and card width %d", radios, bays, cardWidth)
	}
}

type visualAP struct{ consoleAP }

func (*visualAP) Device(context.Context) (wireless.Device, error) {
	return wireless.Device{Vendor: "FixtureCo", Model: `Lab "AP"`, Hostname: "fixture-host"}, nil
}

func (*visualAP) Capabilities(context.Context) (wireless.Capabilities, error) {
	return wireless.Capabilities{WLANs: true, Radios: true, Clients: true, Survey: true}, nil
}

func (*visualAP) Radios(context.Context) ([]wireless.Radio, error) {
	return []wireless.Radio{
		{ID: "radio1", Band: wireless.Band5GHz, Up: new(false)},
		{ID: "radio0", Band: wireless.Band2GHz, Up: new(true), Channel: new(6), FrequencyMHz: new(2437), WidthMHz: new(20), TxPowerDBm: new(17)},
	}, nil
}

func (*visualAP) WLANs(context.Context) ([]wireless.WLANState, error) {
	return []wireless.WLANState{
		{SSID: `Guest "IoT"`, Security: wireless.WPA2, CredentialCount: new(2), Instances: []wireless.Instance{
			{RadioID: "radio0", Band: wireless.Band2GHz, Interface: "ap0", VLAN: new(30),
				VLANDestinations: []wireless.VLANDestination{{ID: 70}, {ID: 30, Name: "Sensors"}}},
		}},
		{SSID: "Missing radio", Security: wireless.WPA3, Instances: []wireless.Instance{
			{RadioID: "radio2", Band: wireless.Band6GHz},
		}},
		{SSID: "Guest", Instances: []wireless.Instance{
			{RadioID: "radio0", Band: wireless.Band2GHz, Interface: "ap-empty", NativeSecurity: "none",
				VLANDestinations: []wireless.VLANDestination{{ID: 1, Name: "LAN"}}},
		}},
	}, nil
}

func (*visualAP) Clients(context.Context) ([]wireless.Client, error) {
	return []wireless.Client{{RadioID: "radio0", Interface: "ap0", MAC: "02:00:00:00:00:01"}}, nil
}

func (*visualAP) Survey(context.Context) ([]wireless.Survey, error) {
	return []wireless.Survey{
		{RadioID: "radio0", FrequencyMHz: 2412, InUse: true, Utilization: new(91.0)},
		{RadioID: "radio0", FrequencyMHz: 2437, Utilization: new(95.0)},
		{RadioID: "radio0", FrequencyMHz: 2437, InUse: true, Utilization: new(22.8)},
	}, nil
}
