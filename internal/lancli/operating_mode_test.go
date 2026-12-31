package lancli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/shellio"
	"github.com/cavanaug/lancontrol/internal/wificli"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

const modeRestrictionReason = "cluster operations are not qualified"

type lanModeAP struct {
	mode, restriction string
	configProbes      int
}

func (*lanModeAP) Close() {}
func (*lanModeAP) Device(context.Context) (wireless.Device, error) {
	return wireless.Device{Vendor: "Aruba", Model: "515", Firmware: "8.13.2.0 LSR"}, nil
}
func (*lanModeAP) Capabilities(context.Context) (wireless.Capabilities, error) {
	return wireless.Capabilities{Radios: true, WLANs: true, Bands: []wireless.Band{wireless.Band5GHz}}, nil
}
func (ap *lanModeAP) OperatingMode() string            { return ap.mode }
func (ap *lanModeAP) OperatingModeRestriction() string { return ap.restriction }
func (ap *lanModeAP) SupportsRunningConfig() bool {
	ap.configProbes++
	return true
}
func (*lanModeAP) RunningConfig(context.Context) (wireless.RunningConfig, error) {
	return wireless.RunningConfig{}, errors.New("unexpected running-config read")
}

func bindLanModeFixture(t *testing.T, ap *lanModeAP, out io.Writer) commandSession {
	t.Helper()
	wifi, err := wificli.NewLanConsole(t.Context(), ap, wificli.Target{}, nil, out, io.Discard, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := bindSession(&device{Wireless: wifi}, out, io.Discard)
	t.Cleanup(s.close)
	return s
}

func TestLanRestrictedWirelessModeDiagnostics(t *testing.T) {
	var out bytes.Buffer
	ap := &lanModeAP{mode: "Cluster", restriction: modeRestrictionReason}
	s := bindLanModeFixture(t, ap, &out)
	for _, cmd := range []string{"show version", "show device", "show capabilities"} {
		out.Reset()
		if err := s.execute(t.Context(), strings.Fields(cmd)); err != nil {
			t.Fatalf("%s: %v", cmd, err)
		}
		want := "Aruba 515\nFirmware: 8.13.2.0 LSR\nOperating mode: Cluster\n"
		if cmd == "show capabilities" {
			want = "Operating mode: Cluster\nMode restriction: " + modeRestrictionReason + "\nCommands:\n" + strings.Join(s.commands(), "\n") + "\n"
		}
		if out.String() != want {
			t.Errorf("%s = %q, want %q", cmd, &out, want)
		}
	}
	const prefix = "show "
	matches, _ := shellio.Complete(s.commands(), []rune(prefix), len(prefix))
	var completions []string
	for _, match := range matches {
		completions = append(completions, string(match))
	}
	if !slices.Equal(completions, []string{"capabilities", "device", "version"}) {
		t.Errorf("show completions = %q", completions)
	}
	wantCommands := []string{"?", "help", "exit", "quit", "connect HOST [USERNAME]", "connect --replay DIRECTORY", "disconnect", "show version", "show device", "show capabilities"}
	if got := s.commands(); !slices.Equal(got, wantCommands) {
		t.Errorf("connected help = %q, want %q", got, wantCommands)
	}
}

func TestLanRestrictedWirelessModeRejectsExcludedCommands(t *testing.T) {
	var out bytes.Buffer
	ap := &lanModeAP{mode: "Cluster", restriction: modeRestrictionReason}
	s := bindLanModeFixture(t, ap, &out)
	for _, cmd := range []string{"show wlans", "show radios", "show visual wireless", "show running-config sanitized", "show running-config wlan", "copy running-config client:backup", "configure session"} {
		out.Reset()
		var failure *wireless.Failure
		if err := s.execute(t.Context(), strings.Fields(cmd)); !errors.As(err, &failure) || failure.Code != "unsupported" || !strings.Contains(err.Error(), "Cluster") || !strings.Contains(err.Error(), modeRestrictionReason) || out.Len() != 0 {
			t.Errorf("%s: want mode-specific unsupported with no output, got %v, %q", cmd, err, &out)
		}
	}
	wifi := s.wifi.(*wificli.LanConsole)
	if domain := wifi.RunningConfigDomain(""); domain.Show != nil || ap.configProbes != 0 {
		t.Errorf("identity-only connection exposed or probed its composed running-config service")
	}
}

func TestLanQualifiedWirelessModeRetainsCapabilityLabels(t *testing.T) {
	var out bytes.Buffer
	s := bindLanModeFixture(t, &lanModeAP{mode: "Standalone"}, &out)
	if err := s.execute(t.Context(), []string{"show", "capabilities"}); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.Contains(got, "Operating mode: Standalone\nBands: 5ghz\n") || !slices.Contains(strings.Split(got, "\n"), "show visual wireless") || strings.Contains(got, "Mode restriction:") {
		t.Fatalf("unexpected Standalone capabilities: %q", got)
	}
}

func TestLanCommandHelpListsModeDiagnostics(t *testing.T) {
	var out bytes.Buffer
	if exit := Run(t.Context(), []string{"command", "--help"}, nil, &out, io.Discard, "test"); exit != 0 || !strings.Contains(out.String(), "show version | show device") {
		t.Fatalf("exit %d, expected identity diagnostics in help: %q", exit, &out)
	}
}
