package wificli

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/shellio"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

type editorConsoleAP struct {
	consoleAP
	caps   wireless.Capabilities
	wlans  []wireless.WLANState
	radios []wireless.Radio
}

func (ap *editorConsoleAP) Capabilities(context.Context) (wireless.Capabilities, error) {
	return ap.caps, nil
}

func (ap *editorConsoleAP) WLANs(context.Context) ([]wireless.WLANState, error) { return ap.wlans, nil }
func (ap *editorConsoleAP) Radios(context.Context) ([]wireless.Radio, error)    { return ap.radios, nil }

type apiOnlyWLANEditorAP struct{ *editorConsoleAP }

func (*apiOnlyWLANEditorAP) SupportsWLANEditor() bool { return false }

func TestAPIOnlyWLANWriterDoesNotAdvertiseIncompatibleEditor(t *testing.T) {
	ap := &apiOnlyWLANEditorAP{&editorConsoleAP{caps: wireless.Capabilities{WLANs: true, WLANWrite: true}}}
	var out bytes.Buffer
	s := &console{out: &out, backend: ap, caps: ap.caps}
	if slices.Contains(s.commands(), "configure session") {
		t.Fatal("configuration session advertised for API-only WLAN writes")
	}
	var failure *wireless.Failure
	if err := s.configure(t.Context(), []string{"configure", "session"}); !errors.As(err, &failure) || failure.Code != "unsupported" {
		t.Fatalf("configuration session returned %v", err)
	}
}

func shellEditor(t *testing.T, ap *editorConsoleAP) (*console, func(...string), func(string, string)) {
	t.Helper()
	var out bytes.Buffer
	s := &console{out: &out, device: wireless.Device{Model: "Fixture"}, backend: ap, caps: ap.caps}
	invoke := func(line string) error {
		words, err := splitLine(line)
		if err != nil {
			return err
		}
		return s.execute(t.Context(), words)
	}
	return s, func(lines ...string) {
			t.Helper()
			for _, line := range lines {
				if err := invoke(line); err != nil {
					t.Fatalf("%s: %v", line, err)
				}
			}
		}, func(line, code string) {
			t.Helper()
			var failure *wireless.Failure
			if err := invoke(line); !errors.As(err, &failure) || failure.Code != code {
				t.Fatalf("%s: wanted %s but received %v", line, code, err)
			}
		}
}

func TestWLANEditorBuildsQualifiedPersonalSecurityCombinations(t *testing.T) {
	for _, tc := range []struct {
		start, want wireless.Security
		commands    []string
	}{
		{wireless.WPA2, wireless.Transition, []string{"security wpa wpa3", "security wpa akm sae"}},
		{wireless.WPA2, wireless.WPA3, []string{"no security wpa wpa2", "security wpa wpa3", "security wpa akm sae"}},
		{wireless.Transition, wireless.WPA3, []string{"no security wpa wpa2"}},
		{wireless.WPA3, wireless.WPA2, []string{"no security wpa wpa3", "security wpa wpa2", "security wpa akm psk"}},
	} {
		t.Run(string(tc.start)+" to "+string(tc.want), func(t *testing.T) {
			ap := &editorConsoleAP{
				caps:  wireless.Capabilities{WLANs: true, WLANWrite: true, Bands: []wireless.Band{wireless.Band5GHz}},
				wlans: []wireless.WLANState{{SSID: "Case Sensitive", Security: tc.start, Bands: []wireless.Band{wireless.Band5GHz}, VLAN: new(50), CredentialCount: new(1)}},
			}
			s, ok, rejected := shellEditor(t, ap)
			rejected("configure terminal", "invalid_request")
			rejected("configure", "invalid_request")
			ok("configure session")
			rejected(`wlan "Case Sensitive" 1 "Case Sensitive"`, "invalid_request")
			ok(`wlan "Case Sensitive"`)
			if s.prompt() != "Fixture(config-wlan)# " || !slices.Contains(s.commands(), "security wpa akm sae") {
				t.Fatalf("WLAN mode did not expose its prompt and help: %q", s.prompt())
			}
			for i, line := range tc.commands {
				ok(line)
				if i < len(tc.commands)-1 {
					rejected("commit", "invalid_request")
				}
			}
			ok("exit")
			if s.prompt() != "Fixture(config)# " || ap.writes+ap.previews != 0 {
				t.Fatal("exit left the wrong mode or reached the mutator")
			}
			rejected(`no wlan "Case Sensitive"`, "invalid_request")
			rejected(`wlan "case sensitive"`, "invalid_request")
			ok(`wlan "Case Sensitive"`, "end", "commit --dry-run")
			if s.prompt() != "Fixture# " || ap.previews != 1 || ap.writes != 0 || ap.request.Operation != wireless.UpdateWLAN ||
				ap.request.WLAN.Security != tc.want || ap.request.WLAN.Credentials != nil || *ap.request.WLAN.VLAN != 50 {
				t.Fatal("staged security, preview or mode did not preserve the WLAN")
			}
		})
	}
}

func TestWLANEditorRejectsAmbiguousOrUnsafeCredentialChanges(t *testing.T) {
	valid := wireless.WLANState{SSID: "Existing", Security: wireless.WPA2, Bands: []wireless.Band{wireless.Band5GHz}, VLAN: new(50)}
	ap := &editorConsoleAP{caps: wireless.Capabilities{WLANs: true, WLANWrite: true, Bands: []wireless.Band{wireless.Band5GHz}}}
	s, ok, rejected := shellEditor(t, ap)
	ok("configure session")
	ap.wlans = []wireless.WLANState{valid, valid}
	rejected("wlan Existing", "conflict")
	rejected("no wlan Existing", "conflict")
	ap.wlans = []wireless.WLANState{valid}
	ap.wlans[0].Instances = []wireless.Instance{{RadioID: "r1"}, {RadioID: "r2"}}
	rejected("wlan Existing", "conflict")
	ap.wlans[0] = valid
	ap.wlans[0].CredentialCount = new(2)
	rejected("wlan Existing", "unsupported")
	ap.wlans[0] = valid
	s.readKey = func() (string, error) { t.Fatal("unsafe credential command reached the prompt"); return "", nil }
	ok("wlan Existing")
	rejected("security wpa psk set-key", "unsupported")
	rejected("security wpa wpa2 ppsk", "unsupported")
	rejected("key 1 vlan 40 set-key ascii 7 token", "unsupported")
	ok("security wpa wpa3", "security wpa akm sae")
	rejected("commit", "unsupported")
	ok("abort", "configure session", "wlan Existing", "vlan 41")
	ap.wlans[0].CredentialCount = new(2)
	rejected("commit", "conflict")
	if ap.previews+ap.writes != 0 {
		t.Fatal("ambiguous or unsafe draft reached the mutator")
	}
}

func TestRadioEditorRejectsAmbiguityAndResolvesFreshBand(t *testing.T) {
	ap := &editorConsoleAP{
		caps:   wireless.Capabilities{Radios: true, RadioWrite: true},
		radios: []wireless.Radio{{ID: "low", Band: wireless.Band2GHz}, {ID: "high", Band: wireless.Band5GHz}, {ID: "other", Band: wireless.Band5GHz}},
	}
	s, ok, rejected := shellEditor(t, ap)
	ok("configure session")
	if matches, _ := shellio.Complete(s.commands(), []rune("radio 5"), len("radio 5")); len(matches) != 1 || string(matches[0]) != "ghz " {
		t.Fatalf("band completion returned %q instead of 5ghz", matches)
	}
	rejected("radio high", "invalid_request")
	rejected("radio 6ghz", "unsupported")
	rejected("radio 5ghz", "conflict")
	ap.radios = ap.radios[:2]
	ap.caps.RadioCapabilities = map[string]wireless.RadioCapability{"high": {RadioWrite: false}}
	s.caps = ap.caps
	rejected("radio 5ghz", "unsupported")
	ok("radio 24ghz")
	if s.prompt() != "Fixture(config-radio)# " || !slices.Contains(s.commands(), "channel width MHZ") {
		t.Fatalf("radio mode did not expose its prompt and help: %q", s.prompt())
	}
	rejected("channel 0", "invalid_request")
	rejected("channel width 30", "invalid_request")
	rejected("phy-mode he", "unsupported")
	rejected("country US", "unsupported")
	rejected("shutdown", "unsupported")
	ok("channel auto", "channel width 40", "tx-power 10", "end")
	ap.radios[0].ID = "replaced"
	rejected("commit", "conflict")
	if ap.previews+ap.writes != 0 {
		t.Fatal("ambiguous or stale radio reached the mutator")
	}
	ap.radios[0].ID = "low"
	ok("commit --dry-run")
	if r := ap.request.Radio; ap.previews != 1 || ap.writes != 0 || r == nil || r.ID != "low" || *r.Channel != 0 || *r.WidthMHz != 40 || *r.TxPowerDBm != 10 {
		t.Fatal("typed radio preview did not receive the combined settings")
	}
	if !strings.Contains(s.out.(*bytes.Buffer).String(), "channel auto") {
		t.Fatal("preview did not render automatic channel selection")
	}
}

func TestWiFiHistoryOmitsRejectedInlineSecrets(t *testing.T) {
	for _, line := range []string{
		`security wpa psk set-key inline-test-secret`,
		`security wpa psk "set-key" ascii 0 "inline-test-secret"`,
		`security wpa psk "s\x65t-key" "inline-test-secret"`,
		`security wpa psk "s\x65t-key" "unterminated-test-secret`,
		`key 1 vlan 40 set-key ascii 7 test-token`,
	} {
		if rememberWiFiCommand(line) {
			t.Error("a line containing an inline secret was eligible for history")
		}
	}
	if !rememberWiFiCommand(" security wpa psk set-key") || !rememberWiFiCommand("show pending") {
		t.Fatal("safe commands were filtered from history")
	}
}

func TestPipedWiFiShellRejectsAnInlineKeyWithoutWritingOrExposingIt(t *testing.T) {
	const canary = "synthetic-inline-secret"
	for _, tc := range []struct{ key, diagnostic string }{
		{"security wpa psk set-key " + canary, "inline keys are not accepted"},
		{"security wpa psk set-key", "requires an interactive terminal"},
	} {
		ap := &consoleAP{}
		var output bytes.Buffer
		cli := CLI{Connect: func(context.Context, Target) (wireless.Backend, error) { return ap, nil }}
		input := "configure session\nwlan New\nradio policy dot11 5ghz\nno security wpa akm dot1x\nsecurity wpa wpa2\nsecurity wpa akm psk\nvlan 50\n" + tc.key + "\ncommit\n"
		rc := cli.Run(t.Context(), []string{"shell", "connect", "fixture"}, strings.NewReader(input), &output, &output)
		if rc != 1 || ap.previews+ap.writes != 0 || !strings.Contains(output.String(), tc.diagnostic) || strings.Contains(output.String(), canary) {
			t.Fatal("piped shell did not safely reject passphrase input before commit")
		}
	}
}
