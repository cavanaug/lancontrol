package wificli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/wireless"
)

func TestOperatingModeInWirelessIdentity(t *testing.T) {
	for _, mode := range []string{"Standalone", "Single AP", "Cluster"} {
		t.Run(mode, func(t *testing.T) {
			ap := &modeAP{mode: mode}
			cli := CLI{Connect: func(context.Context, Target) (wireless.Backend, error) { return ap, nil }}
			for _, tc := range []struct {
				args  []string
				input string
				want  string
			}{
				{[]string{"command", "--host", "ap", "show", "version"}, "", "Aruba 515\nFirmware: 8.13.2.0 LSR\nOperating mode: " + mode + "\n"},
				{[]string{"connect", "ap"}, "show device\nexit\n", "Connected to 515. Enter ? for commands.\nAruba 515\nFirmware: 8.13.2.0 LSR\nOperating mode: " + mode + "\n"},
			} {
				var out, stderr bytes.Buffer
				if exit := cli.Run(t.Context(), tc.args, strings.NewReader(tc.input), &out, &stderr); exit != 0 || out.String() != tc.want {
					t.Errorf("%v: exit %d, stdout %q, stderr %q; want %q", tc.args, exit, &out, &stderr, tc.want)
				}
			}
		})
	}
}

func TestOperatingModeIsOptionalInWirelessIdentity(t *testing.T) {
	cli := CLI{Connect: func(context.Context, Target) (wireless.Backend, error) { return &fakeAP{}, nil }}
	var out bytes.Buffer
	exit := cli.Run(t.Context(), []string{"command", "--host", "ap", "show", "device"}, strings.NewReader(""), &out, io.Discard)
	if exit != 0 || strings.Contains(out.String(), "Operating mode:") || !slices.Contains(strings.Split(out.String(), "\n"), "Firmware: ") {
		t.Fatalf("exit %d, unexpected identity without mode: %q", exit, &out)
	}
}

type modeAP struct {
	mode string
}

func (*modeAP) Close() {}
func (*modeAP) Device(context.Context) (wireless.Device, error) {
	return wireless.Device{Vendor: "Aruba", Model: "515", Firmware: "8.13.2.0 LSR"}, nil
}
func (*modeAP) Capabilities(context.Context) (wireless.Capabilities, error) {
	return wireless.Capabilities{}, nil
}
func (d *modeAP) OperatingMode() string { return d.mode }

const unqualifiedModeReason = "AP-local operations are not qualified"

type restrictedModeAP struct {
	modeAP
	capabilityReads, inventoryReads int
}

func (*restrictedModeAP) OperatingModeRestriction() string { return unqualifiedModeReason }
func (d *restrictedModeAP) Capabilities(context.Context) (wireless.Capabilities, error) {
	d.capabilityReads++
	return wireless.Capabilities{WLANs: true, Radios: true, WLANWrite: true, Scan: true, Bands: []wireless.Band{wireless.Band5GHz}}, nil
}
func (d *restrictedModeAP) WLANs(context.Context) ([]wireless.WLANState, error) {
	d.inventoryReads++
	return nil, nil
}
func (d *restrictedModeAP) Radios(context.Context) ([]wireless.Radio, error) {
	d.inventoryReads++
	return nil, nil
}

func TestRestrictedModeWirelessHelpAndCapabilities(t *testing.T) {
	for _, mode := range []string{"Cluster", "Single AP"} {
		t.Run(mode, func(t *testing.T) {
			ap := &restrictedModeAP{modeAP: modeAP{mode: mode}}
			cli := CLI{Connect: func(context.Context, Target) (wireless.Backend, error) { return ap, nil }}
			var out, stderr bytes.Buffer
			exit := cli.Run(t.Context(), []string{"connect", "ap"}, strings.NewReader("?\nshow capabilities\nexit\n"), &out, &stderr)
			want := "Connected to 515. Enter ? for commands.\n"
			commands := "?\nhelp\nexit\nquit\nconnect HOST [USERNAME]\nconnect --replay DIRECTORY\ndisconnect\nshow version\nshow device\nshow capabilities\n"
			want += commands + "Operating mode: " + mode + "\nMode restriction: " + unqualifiedModeReason + "\nCommands:\n" + commands
			if exit != 0 || out.String() != want || stderr.Len() != 0 {
				t.Fatalf("exit %d, stdout %q, stderr %q; want %q", exit, &out, &stderr, want)
			}
			if ap.capabilityReads != 0 || ap.inventoryReads != 0 {
				t.Fatal("identity-only diagnostics probed capabilities or inventory")
			}
		})
	}
}

func TestRestrictedModeWirelessRejectsNonIdentityCommands(t *testing.T) {
	ap := &restrictedModeAP{modeAP: modeAP{mode: "Cluster"}}
	var out bytes.Buffer
	s := console{out: &out}
	if err := s.bindBackend(t.Context(), ap, Target{}); err != nil {
		t.Fatal(err)
	}
	defer s.disconnect()
	for _, cmd := range []string{"show wlans", "show radios", "show running-config sanitized", "show visual", "scan radio0", "copy running-config client:backup", "configure session"} {
		out.Reset()
		err := s.execute(t.Context(), strings.Fields(cmd))
		var failure *wireless.Failure
		if !errors.As(err, &failure) || failure.Code != "unsupported" || !strings.Contains(failure.Message, "Cluster") || !strings.Contains(failure.Message, unqualifiedModeReason) {
			t.Errorf("%s: want mode-specific unsupported, got %v", cmd, err)
		}
		if out.Len() > 0 {
			t.Errorf("%s produced output: %q", cmd, &out)
		}
	}
	cli := CLI{Connect: func(context.Context, Target) (wireless.Backend, error) { return ap, nil }}
	for _, cmd := range []string{"show wlans", "copy running-config client:backup"} {
		var out, stderr bytes.Buffer
		args := append([]string{"command", "--host", "ap"}, strings.Fields(cmd)...)
		exit := cli.Run(t.Context(), args, strings.NewReader(""), &out, &stderr)
		if exit != 1 || out.Len() != 0 || !strings.Contains(stderr.String(), "Cluster") || !strings.Contains(stderr.String(), unqualifiedModeReason) {
			t.Errorf("%s: exit %d, stdout %q, stderr %q", cmd, exit, &out, &stderr)
		}
	}
	if ap.capabilityReads != 0 || ap.inventoryReads != 0 {
		t.Fatal("identity-only commands probed capabilities or inventory")
	}
}

func TestWirelessV1DoesNotExposeConsoleModeMetadata(t *testing.T) {
	ap := &restrictedModeAP{modeAP: modeAP{mode: "Cluster"}}
	for _, resource := range []string{"device", "capabilities"} {
		t.Run(resource, func(t *testing.T) {
			var replies []string
			// The wrapper keeps the same typed resources and hides the optional
			// console methods. The same v1 request must give identical replies.
			for _, backend := range []wireless.Backend{ap, struct{ wireless.Backend }{ap}} {
				cli := CLI{Connect: func(context.Context, Target) (wireless.Backend, error) { return backend, nil }}
				var out bytes.Buffer
				if exit := cli.Run(t.Context(), []string{"api", resource, "--host", "ap"}, strings.NewReader(""), &out, io.Discard); exit != 0 {
					t.Fatalf("exit %d: %s", exit, &out)
				}
				replies = append(replies, out.String())
			}
			if replies[0] != replies[1] || strings.Contains(replies[0], "Cluster") || strings.Contains(replies[0], unqualifiedModeReason) {
				t.Fatalf("optional console methods changed v1 replies: %q", replies)
			}
		})
	}
}
