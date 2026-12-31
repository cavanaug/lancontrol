package wificli

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/cavanaug/lancontrol/internal/shellio"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

func TestRadioAndNeighborTablesShowReportedDetails(t *testing.T) {
	for _, tc := range []struct {
		name string
		rows any
		want string
	}{
		{"radios", []wireless.Radio{
			{ID: "radio0", Band: "2ghz", Channel: new(6), MAC: "02:00:00:00:00:01", Country: "US"},
		}, "RADIO BAND CHANNEL WIDTH (MHz) POWER (dBm) MAC COUNTRY radio0 2ghz 6 - - 02:00:00:00:00:01 US"},
		{"neighbors", wireless.Scan{Cached: true, Complete: true, Neighbors: []wireless.Neighbor{
			{SSID: new("lab"), BSSID: "02:00:00:00:00:02", RadioID: "radio0", FrequencyMHz: new(2437), WidthMHz: new(20), SignalDBm: new(-50)},
		}}, "Cached: true; complete: true SSID BSSID RADIO FREQUENCY (MHz) SIGNAL (dBm) WIDTH (MHz) lab 02:00:00:00:00:02 radio0 2437 -50 20"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			if err := printObservation(&out, tc.rows); err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(strings.Fields(out.String()), " "); got != tc.want {
				t.Fatalf("observation = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestHumanCommandsUseConnectedProfile(t *testing.T) {
	const table = "SSID          SECURITY       BANDS  VLAN  BSSs  STATUS\n" +
		"Fixture WLAN  wpa2-personal  5ghz   -     0     \n"
	const connected = "Connected to fixture. Enter ? for commands.\n"
	for _, tc := range []struct {
		name  string
		args  []string
		input string
		want  string
	}{
		{"shell", []string{"shell"}, "connect ap\nshow wlans\ndisconnect\nexit\n", connected + table},
		{"shell pretty piped", []string{"--output", "pretty", "connect", "ap"}, "show wlans\ndisconnect\nexit\n", connected + table},
		{"command", []string{"command", "--host", "ap", "show", "wlans"}, "", table},
		{"command simple", []string{"command", "--output", "simple", "--host", "ap", "show", "wlans"}, "", table},
		{"command pretty piped", []string{"command", "--output=pretty", "--host", "ap", "show", "wlans"}, "", table},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ap := &consoleAP{}
			var out, errOut bytes.Buffer
			cli := CLI{Connect: func(_ context.Context, target Target) (wireless.Backend, error) {
				if target != (Target{Host: "ap"}) {
					t.Fatalf("target = %+v", target)
				}
				return ap, nil
			}}
			exit := cli.Run(t.Context(), tc.args, strings.NewReader(tc.input), &out, &errOut)
			got := out.String()
			if strings.HasPrefix(tc.want, connected) {
				panel, after, found := strings.Cut(got, connected)
				if !found || !strings.HasPrefix(panel, "╔") || !strings.Contains(panel, "Fixture WLAN") {
					t.Fatalf("missing connection visual in %q", got)
				}
				got = connected + after
			}
			if exit != 0 || got != tc.want || ap.closed != 1 || errOut.Len() != 0 {
				t.Fatalf("exit %d, closes %d, stdout %q, stderr %q", exit, ap.closed, &out, &errOut)
			}
		})
	}
}

func TestConsoleConnectReplacesAPAfterPendingChangesAreResolved(t *testing.T) {
	old := &passphraseConsoleAP{}
	replay := &consoleAP{}
	var out bytes.Buffer
	s := console{
		out: &out, interactive: true,
		cli: CLI{Connect: func(_ context.Context, target Target) (wireless.Backend, error) {
			switch {
			case target.Host == "ap":
				return old, nil
			case target.Replay == "fixture" && old.closed == 1:
				return replay, nil
			case target.Host == "missing":
				return nil, wireless.OperationFailed("access point not found")
			default:
				t.Fatalf("opened %+v before closing the previous session", target)
				return nil, nil
			}
		}},
	}
	defer s.disconnect()
	if err := s.execute(t.Context(), []string{"connect", "ap"}); err != nil || s.passphrases == nil {
		t.Fatalf("initial connection did not bind passphrase reads: %v", err)
	}
	s.configuring, s.draft = true, &wireless.Mutation{}
	target := []string{"connect", "--replay", "fixture"}
	if err := s.execute(t.Context(), target); err == nil ||
		!strings.Contains(err.Error(), "disconnect") || old.closed != 0 || s.draft == nil {
		t.Fatalf("connect with pending edits: %v (closed %d times)", err, old.closed)
	}
	if err := s.execute(t.Context(), []string{"disconnect"}); err == nil || old.closed != 0 || s.draft == nil {
		t.Fatalf("disconnect with pending edits: %v (closed %d times)", err, old.closed)
	}
	if err := s.execute(t.Context(), []string{"abort"}); err != nil {
		t.Fatal(err)
	}
	s.configuring = true
	if err := s.execute(t.Context(), target); err != nil || s.backend != replay || s.passphrases != nil ||
		s.configuring || s.caps.WLANWrite {
		t.Fatalf("replacement did not reset the old session: %v", err)
	}
	if err := s.execute(t.Context(), []string{"connect", "missing"}); err == nil ||
		s.backend != nil || replay.closed != 1 || s.prompt() != "lanctl# " {
		t.Fatalf("failed replacement left an active session: %v (prompt %q)", err, s.prompt())
	}
}

func TestInvalidOutputModeDoesNotConnect(t *testing.T) {
	cli := CLI{Connect: func(context.Context, Target) (wireless.Backend, error) {
		t.Fatal("invalid output mode reached a connector")
		return nil, nil
	}}
	for _, args := range [][]string{
		{"shell", "--output", "json", "connect", "ap"},
		{"--output=json", "connect", "ap"},
		{"command", "--output", "json", "--host", "ap", "show", "wlans"},
		{"command", "--output=", "--host", "ap", "show", "wlans"},
	} {
		var out, errOut bytes.Buffer
		exit := cli.Run(t.Context(), args, strings.NewReader(""), &out, &errOut)
		if exit != 1 || out.Len() != 0 || !strings.Contains(errOut.String(), "simple or pretty") {
			t.Errorf("%v: exit %d, stdout %q, stderr %q", args, exit, &out, &errOut)
		}
	}
}

func TestWLANInventoryShowsPPSKCredentialCount(t *testing.T) {
	var output bytes.Buffer
	err := printObservation(&output, []wireless.WLANState{
		{SSID: "Single", Security: wireless.WPA2, CredentialCount: new(1)},
		{SSID: "Multiple", Security: wireless.WPA2, CredentialCount: new(2)},
		{SSID: "Unknown", Security: wireless.WPA2},
	})
	if err != nil || strings.Count(output.String(), "PPSK") != 1 ||
		!strings.Contains(output.String(), "PPSK: 2 credentials") {
		t.Fatalf("unexpected WLAN inventory output:\n%s\n%v", &output, err)
	}
}

func TestHelpDoesNotConnect(t *testing.T) {
	cli := CLI{Connect: func(context.Context, Target) (wireless.Backend, error) {
		t.Fatal("help reached a connector")
		return nil, nil
	}}
	for _, args := range [][]string{{"-h"}, {"api", "-h"}, {"api", "wlans", "--help"}, {"connect", "--help"}} {
		var out, errOut bytes.Buffer
		exit := cli.Run(t.Context(), args, strings.NewReader(""), &out, &errOut)
		if exit != 0 || !strings.Contains(out.String(), "Usage:") || errOut.Len() != 0 {
			t.Fatalf("%v: exit %d, stdout %q, stderr %q", args, exit, &out, &errOut)
		}
	}
}

func TestPassphraseIsOnlyReadByExplicitInteractiveCommand(t *testing.T) {
	ap := &passphraseConsoleAP{}
	cli := CLI{Connect: func(context.Context, Target) (wireless.Backend, error) { return ap, nil }}
	args := []string{"show", "wlan", "Fixture WLAN", "passphrase"}
	var output bytes.Buffer
	status := cli.Run(t.Context(), []string{"shell"}, strings.NewReader("connect ap\nshow wlan \"Fixture WLAN\" passphrase\n"), &output, &output)
	if status != 1 || ap.reads != 0 || !strings.Contains(output.String(), "interactive terminal") {
		t.Fatalf("piped shell: exit %d, reads %d, output %q", status, ap.reads, &output)
	}
	for _, argv := range [][]string{
		{"command", "--host", "ap", "show", "wlan", "Fixture WLAN", "passphrase"},
		{"api", "wlans/passphrase", "--host", "ap"},
	} {
		output.Reset()
		status := cli.Run(t.Context(), argv, strings.NewReader(""), &output, &output)
		if status != 1 || ap.reads != 0 || strings.Contains(output.String(), fixturePassphrase) {
			t.Fatalf("%v: exit %d, reads %d, output %q", argv, status, ap.reads, &output)
		}
	}
	output.Reset()
	shell := console{cli: cli, out: &output, interactive: true}
	if err := shell.connect(t.Context(), Target{Host: "ap"}); err != nil {
		t.Fatal(err)
	}
	defer shell.disconnect()
	if err := shell.execute(t.Context(), []string{"show", "wlans"}); err != nil {
		t.Fatal(err)
	}
	if ap.reads != 0 || strings.Contains(output.String(), fixturePassphrase) {
		t.Fatal("inventory read retrieved a passphrase")
	}
	if err := shell.execute(t.Context(), args); err != nil {
		t.Fatal(err)
	}
	if ap.reads != 1 || ap.ssid != "Fixture WLAN" || !strings.Contains(output.String(), fixturePassphrase) {
		t.Fatal("explicit command did not display the saved passphrase for the exact SSID")
	}
	shell.disconnect()
	if err := shell.connect(t.Context(), Target{Replay: "fixture"}); err != nil {
		t.Fatal(err)
	}
	if err := shell.execute(t.Context(), args); err == nil || ap.reads != 1 {
		t.Fatal("replay permitted a passphrase read")
	}
}

const fixturePassphrase = "synthetic-fixture-passphrase"

type passphraseConsoleAP struct {
	consoleAP
	reads int
	ssid  string
}

func (*passphraseConsoleAP) SupportsWLANPassphrase() bool { return true }

func (ap *passphraseConsoleAP) WLANPassphrase(_ context.Context, ssid string) (string, error) {
	ap.reads++
	ap.ssid = ssid
	return fixturePassphrase, nil
}

func TestConsolePreviewsAndAppliesOnlyOnCommit(t *testing.T) {
	ap := &consoleAP{}
	cli := CLI{Connect: func(context.Context, Target) (wireless.Backend, error) {
		return ap, nil
	}}
	const input = "connect ap\nconfigure session\nno wlan \"Fixture WLAN\"\nend\ncommit --dry-run\ncommit\nexit\n"
	var out, errOut bytes.Buffer
	exit := cli.Run(t.Context(), []string{"shell"}, strings.NewReader(input), &out, &errOut)
	if exit != 0 || ap.previews != 1 || ap.writes != 1 || ap.request.SSID != "Fixture WLAN" {
		t.Fatalf("exit %d, previews %d, writes %d, selector %q, stdout %q, stderr %q",
			exit, ap.previews, ap.writes, ap.request.SSID, &out, &errOut)
	}
	if !strings.Contains(out.String(), "Preview: wlan.delete Fixture WLAN\n") {
		t.Fatalf("preview did not identify the target: %q", &out)
	}
}

func TestPreviewOnlyBlocksWirelessCommitBeforeBackendAccess(t *testing.T) {
	var s console // No backend or draft is needed to reject apply.
	ctx := shellio.WithPreviewOnly(t.Context())
	if err := s.commit(ctx, true); err == nil || !strings.Contains(err.Error(), "preview-only") {
		t.Fatalf("preview-only boundary: expected apply rejection, got %v", err)
	}
}

func TestConsoleRadioPreviewIncludesResolvedSettingsAndStationAdvisory(t *testing.T) {
	ap := &consoleAP{change: &wireless.Change{
		Resource: "radio", Changed: true,
		Proposed:           &wireless.RadioUpdate{ID: "radio1", Channel: new(40), WidthMHz: new(80)},
		AssociatedStations: new(1),
	}}
	cli := CLI{Connect: func(context.Context, Target) (wireless.Backend, error) { return ap, nil }}
	const input = "connect ap\nconfigure session\nradio 5ghz\nchannel 40\nexit\nshow pending\nend\ncommit --dry-run\nabort\nexit\n"
	var out, errOut bytes.Buffer
	exit := cli.Run(t.Context(), []string{"shell"}, strings.NewReader(input), &out, &errOut)
	if exit != 0 || ap.writes != 0 || !strings.Contains(out.String(), "channel 40, width 80 MHz") ||
		!strings.Contains(out.String(), "Associated stations before change: 1. Clients may briefly disconnect and reassociate.") {
		t.Fatalf("exit %d, writes %d, stdout %q, stderr %q", exit, ap.writes, &out, &errOut)
	}
}

func TestShellCancellationUnblocksInput(t *testing.T) {
	input, writer := io.Pipe()
	defer input.Close()
	defer writer.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan int, 1)
	cli := CLI{}
	go func() { done <- cli.Run(ctx, []string{"shell"}, input, io.Discard, io.Discard) }()
	if _, err := io.WriteString(writer, "help\n"); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case status := <-done:
		if status != 1 {
			t.Fatalf("canceled shell returned %d", status)
		}
	case <-time.After(time.Second):
		t.Fatal("shell waited for more input after cancellation")
	}
}

func TestConsoleStagesPassphraseThroughPromptAndAborts(t *testing.T) {
	const secret = "synthetic-console-key"
	ap := &consoleAP{}
	caps, _ := ap.Capabilities(t.Context())
	var out bytes.Buffer
	prompts := 0
	s := console{
		out: &out, backend: ap, caps: caps, configuring: true,
		readKey: func() (string, error) {
			prompts++
			return secret, nil
		},
	}
	for _, line := range []string{
		`wlan "New WLAN"`,
		`radio policy dot11 5ghz`,
		`no security wpa akm dot1x`,
		`security wpa wpa2`,
		`security wpa akm psk`,
		`vlan 50`,
		`security wpa psk set-key`,
		`show pending`,
		`commit --dry-run`,
		`abort`,
	} {
		args, err := splitLine(line)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.execute(t.Context(), args); err != nil {
			t.Fatal(err)
		}
	}
	if prompts != 1 || ap.previews != 1 || ap.writes != 0 || s.draft != nil {
		t.Fatalf("prompts %d, previews %d, writes %d, draft retained %t", prompts, ap.previews, ap.writes, s.draft != nil)
	}
	if len(ap.request.WLAN.Credentials) != 1 || ap.request.WLAN.Credentials[0].Passphrase != secret {
		t.Fatal("the typed preview did not receive the prompted credential")
	}
	if strings.Contains(out.String(), secret) {
		t.Fatal("the console exposed the prompted credential")
	}
	for _, summary := range []string{"Pending:", "Preview:", "New WLAN;", "VLAN 50", "passphrase: set"} {
		if !strings.Contains(out.String(), summary) {
			t.Fatalf("missing summary %q in %q", summary, &out)
		}
	}
}

func TestCachedNeighborsAndTriggeredScanAreSeparate(t *testing.T) {
	ap := &rfConsoleAP{}
	cli := CLI{Connect: func(context.Context, Target) (wireless.Backend, error) {
		return ap, nil
	}}
	var out bytes.Buffer
	const emptyNeighbors = "Cached: true; complete: true\nSSID  BSSID  RADIO  FREQUENCY (MHz)  SIGNAL (dBm)\n"
	if status := cli.Run(t.Context(), []string{"command", "--host", "ap", "show", "neighbors"},
		strings.NewReader(""), &out, io.Discard); status != 0 || ap.scans != 0 || out.String() != emptyNeighbors {
		t.Fatalf("cached read: exit %d, scans %d, output %q", status, ap.scans, &out)
	}
	for _, tc := range []struct {
		method string
		exit   int
	}{{"GET", 1}, {"POST", 0}} {
		out.Reset()
		status := cli.Run(t.Context(), []string{"api", "scan", "--host", "ap", "-X", tc.method, "--radio", "radio1"},
			strings.NewReader(""), &out, io.Discard)
		if status != tc.exit {
			t.Fatalf("scan %s: exit %d, want %d, output %q", tc.method, status, tc.exit, &out)
		}
	}
	if ap.scans != 1 || ap.radio != "radio1" {
		t.Fatalf("scans %d, last radio %q; want one scan of radio1", ap.scans, ap.radio)
	}
}

type rfConsoleAP struct {
	consoleAP
	scans int
	radio string
}

func (*rfConsoleAP) Capabilities(context.Context) (wireless.Capabilities, error) {
	return wireless.Capabilities{Neighbors: true, Scan: true}, nil
}

func (*rfConsoleAP) Neighbors(context.Context) (wireless.Scan, error) {
	return wireless.Scan{Cached: true, Complete: true}, nil
}

func (ap *rfConsoleAP) Scan(_ context.Context, radio string, frequencies ...int) (wireless.Scan, error) {
	ap.scans++
	ap.radio = radio
	return wireless.Scan{RadioID: radio, Complete: true}, nil
}

type consoleAP struct {
	closed, previews, writes int
	request                  wireless.Mutation
	change                   *wireless.Change
}

func (*consoleAP) Device(context.Context) (wireless.Device, error) {
	return wireless.Device{Model: "fixture"}, nil
}

func (*consoleAP) Capabilities(context.Context) (wireless.Capabilities, error) {
	return wireless.Capabilities{WLANs: true, WLANWrite: true, Radios: true, RadioWrite: true, Bands: []wireless.Band{wireless.Band5GHz}}, nil
}

func (*consoleAP) WLANs(context.Context) ([]wireless.WLANState, error) {
	return []wireless.WLANState{{SSID: "Fixture WLAN", Security: wireless.WPA2, Bands: []wireless.Band{wireless.Band5GHz}}}, nil
}

func (*consoleAP) Radios(context.Context) ([]wireless.Radio, error) {
	return []wireless.Radio{{ID: "radio1", Band: wireless.Band5GHz}}, nil
}

func (ap *consoleAP) Close() { ap.closed++ }

func (ap *consoleAP) Mutate(_ context.Context, m wireless.Mutation, apply bool) (wireless.Change, error) {
	ap.request = m
	if apply {
		ap.writes++
	} else {
		ap.previews++
	}
	if ap.change != nil {
		return *ap.change, nil
	}
	return wireless.Change{Changed: true, Applied: apply, Resource: "wlan"}, nil
}
