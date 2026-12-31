package wificli

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/drivers/wireless/omada"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

func TestRunningConfigRejectsOmadaStatusReplay(t *testing.T) {
	const fixture = "../drivers/wireless/omada/testdata/eap773-v2"
	cli := CLI{Connect: func(_ context.Context, target Target) (wireless.Backend, error) {
		if target != (Target{Replay: fixture}) {
			t.Fatalf("unexpected target: %+v", target)
		}
		return omada.OpenReplay(target.Replay)
	}}
	var out, stderr bytes.Buffer
	status := cli.Run(t.Context(), []string{"command", "--replay", fixture, "show", "running-config"}, strings.NewReader(""), &out, &stderr)
	if status != 1 || out.Len() != 0 || !strings.Contains(stderr.String(), "running configuration is not available") {
		t.Fatalf("exit=%d stdout=%q stderr=%q", status, &out, &stderr)
	}
}

type runningConfigAP struct {
	*consoleAP
	config wireless.RunningConfig
	err    error
}

func (*runningConfigAP) Capabilities(context.Context) (wireless.Capabilities, error) {
	return wireless.Capabilities{}, nil
}

func (*runningConfigAP) SupportsRunningConfig() bool { return true }

func (ap *runningConfigAP) RunningConfig(context.Context) (wireless.RunningConfig, error) {
	return ap.config, ap.err
}

func TestRunningConfigRendersStanzasInBothHumanSurfaces(t *testing.T) {
	ap := &runningConfigAP{consoleAP: &consoleAP{}, config: wireless.RunningConfig{
		Radios: []wireless.RunningRadioConfig{
			{ID: "radio1", Band: wireless.Band5GHz, Channel: "auto", ChannelMode: "HE80", TxPowerDBm: new(0), Country: "US"},
			{ID: "radio0", Band: wireless.Band2GHz},
		},
		WLANs: []wireless.RunningWLANConfig{
			{ID: "wifinet1", SSID: "Guest \"East\"\n!", RadioID: "radio1", Security: wireless.WPA2, Networks: []string{"guest"}, VLAN: new(50)},
		},
	}}
	const want = `! Partial wireless running configuration; credentials and unmapped settings are omitted.
! Display only; not a backup or an import file.
!
radio 24ghz
!
radio 5ghz
   channel auto
   phy-mode he
   channel width 80
   tx-power 0
   country US
!
wlan "Guest \"East\"\n!"
   radio policy dot11 5ghz
   no security wpa akm dot1x
   security wpa wpa2
   security wpa akm psk
   network "guest"
   vlan 50
!
`
	cli := CLI{Connect: func(context.Context, Target) (wireless.Backend, error) { return ap, nil }}
	for _, tc := range []struct {
		name string
		args []string
		in   string
	}{
		{"one-shot", []string{"command", "--host", "ap", "show", "running-config", "sanitized"}, ""},
		{"shell", []string{"shell"}, "connect ap\n?\nshow running-config sanitized\nexit\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, stderr bytes.Buffer
			status := cli.Run(t.Context(), tc.args, strings.NewReader(tc.in), &out, &stderr)
			got := out.String()
			if tc.name == "shell" {
				if !strings.Contains(got, "\nshow running-config\n") {
					t.Fatalf("running-config missing from connected help: %q", got)
				}
				if start := strings.Index(got, "! Partial"); start >= 0 {
					got = got[start:]
				}
			}
			if status != 0 || stderr.Len() != 0 || got != want {
				t.Fatalf("exit=%d stdout=%q stderr=%q, want config %q", status, got, &stderr, want)
			}
		})
	}
}

func TestRunningConfigReadFailureDoesNotPrintAConfig(t *testing.T) {
	ap := &runningConfigAP{consoleAP: &consoleAP{}, err: wireless.OperationFailed("fixture read failed")}
	cli := CLI{Connect: func(context.Context, Target) (wireless.Backend, error) { return ap, nil }}
	var out, stderr bytes.Buffer
	status := cli.Run(t.Context(), []string{"command", "--host", "ap", "show", "running-config", "sanitized"}, strings.NewReader(""), &out, &stderr)
	if status != 1 || out.Len() != 0 || !strings.Contains(stderr.String(), "fixture read failed") {
		t.Fatalf("exit=%d stdout=%q stderr=%q", status, &out, &stderr)
	}
}
