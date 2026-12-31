package switchcli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switchclient"
	"github.com/cavanaug/lancontrol/internal/switches"
)

type consoleNTPFixture struct {
	state  switches.NTPConfig
	writes int
}

func (d *consoleNTPFixture) MutateNTP(_ context.Context, intent switches.NTPIntent, apply bool) (switches.Result, error) {
	result, err := intent.Plan(d.state, switches.NTPServer{}, 0)
	if err == nil && apply && result.Changed {
		d.writes++
		d.state = result.After.(switches.NTPConfig)
	}
	return result, err
}

func TestCapabilityFailuresDistinguishFirmwareDriverAndProbe(t *testing.T) {
	for _, tc := range []struct {
		name, readCode, writeCode, label string
		limitation                       switches.FirmwareFeature
		probe                            error
	}{
		{"firmware", "fw_unsupported", "fw_unsupported", "FW_Unsupported", switches.FirmwareNTP, nil},
		{"driver", "unavailable", "unavailable", "Unavailable", 0, nil},
		{"probe", "unavailable", "operation_failed", "Unavailable", 0, io.ErrUnexpectedEOF},
	} {
		t.Run(tc.name, func(t *testing.T) {
			device := &switches.Connection{Session: testReadOnlySwitch{}, FirmwareLimitations: tc.limitation,
				NTPWriteProbeError: tc.probe}
			resolve := func(context.Context, switchclient.Config) (*switches.Connection, func(), error) {
				return device, func() {}, nil
			}
			for _, method := range []string{"get", "patch"} {
				want := tc.readCode
				args := []string{method, "/ntp", "--host", "fixture"}
				if method == "patch" {
					want = tc.writeCode
					args = append(args, "--dry-run", "-d", `{"remove":"time.example"}`)
				}
				var out bytes.Buffer
				status := LANAPIWithConnectionResolver(t.Context(), args, nil, &out, io.Discard, resolve)
				var reply struct{ Error *apiFailure }
				if err := json.Unmarshal(out.Bytes(), &reply); err != nil || status != 1 || reply.Error == nil || reply.Error.Code != want {
					t.Fatalf("%s: exit %d, reply %s; want %s", method, status, &out, want)
				}
			}
			c := console{device: device}
			if err := c.execute(t.Context(), []string{"show", "ntp"}); err == nil || !strings.Contains(err.Error(), tc.label) {
				t.Fatalf("show ntp: %v; want %s", err, tc.label)
			}
		})
	}
}

func TestNTPConsoleRequiresStagedCommit(t *testing.T) {
	var out bytes.Buffer
	d := &consoleNTPFixture{state: switches.NTPConfig{Mode: "local", Servers: []switches.NTPServer{}}}
	c := &console{device: &switches.Connection{Services: switches.Services{NTPWrite: d}}, out: &out}
	for _, text := range []string{"configure terminal", "ntp server time.example.test", "end",
		"configure session ntp", "ntp server time.example.test", "show session-config diffs", "commit --dry-run", "commit"} {
		handled, err := c.configure(t.Context(), text, strings.Fields(text))
		if text == "ntp server time.example.test" && c.liveConfig {
			if !handled || err == nil || d.writes != 0 {
				t.Fatalf("configure terminal did not reject NTP: handled=%t, writes=%d, err=%v", handled, d.writes, err)
			}
			continue
		}
		if !handled || err != nil {
			t.Fatalf("%q: handled=%t, err=%v", text, handled, err)
		}
		if text != "commit" && d.writes != 0 {
			t.Fatalf("%q performed a write", text)
		}
	}
	if d.writes != 1 || len(d.state.Servers) != 1 || d.state.Servers[0].Host != "time.example.test" {
		t.Fatalf("committed state = %+v; writes=%d", d.state, d.writes)
	}
}

func TestComposedNTPAPIUsesBoundWriterAndClosesOwner(t *testing.T) {
	d := &consoleNTPFixture{state: switches.NTPConfig{Mode: "unicast", Servers: []switches.NTPServer{}}}
	closed := 0
	resolver := func(context.Context, switchclient.Config) (*switches.Connection, func(), error) {
		return &switches.Connection{Services: switches.Services{NTPWrite: d}}, func() { closed++ }, nil
	}
	for i, mode := range []string{"--dry-run", "--apply"} {
		var out bytes.Buffer
		args := []string{"patch", "/ntp", "--host", "fixture", "--verified-only", mode, "--data", `{"add":{"host":"time.example.test"}}`}
		status := LANAPIWithConnectionResolver(t.Context(), args, strings.NewReader(""), &out, io.Discard, resolver)
		var reply struct {
			Data  apiChange
			Error *apiFailure
		}
		if err := json.Unmarshal(out.Bytes(), &reply); err != nil || status != 0 || reply.Error != nil || d.writes != i || closed != i+1 {
			t.Fatalf("%s: status=%d writes=%d closes=%d reply=%s", mode, status, d.writes, closed, out.String())
		}
		if i == 0 && (!reply.Data.DryRun || reply.Data.Changed || reply.Data.WouldChange == nil || !*reply.Data.WouldChange) || i == 1 && (reply.Data.DryRun || !reply.Data.Changed) {
			t.Fatalf("%s returned incorrect change framing: %s", mode, out.String())
		}
	}
}

func TestNTPServerRejectsUnsupportedOrMalformedOptions(t *testing.T) {
	for _, command := range []string{
		"ntp server time.example.test version 0",
		"ntp server time.example.test version 5",
		"ntp server time.example.test version unknown",
		"ntp server time.example.test port 123",
		"ntp server time.example.test prefer",
		"no ntp server time.example.test version 4",
	} {
		t.Run(command, func(t *testing.T) {
			d := &consoleNTPFixture{state: switches.NTPConfig{Mode: "local"}}
			c := &console{device: &switches.Connection{Services: switches.Services{NTPWrite: d}}, configSession: "ntp"}
			handled, err := c.configureNTP(t.Context(), strings.Fields(command))
			if !handled || err == nil || c.pending() {
				t.Fatalf("handled=%t, pending=%t, error=%v", handled, c.pending(), err)
			}
		})
	}
}
