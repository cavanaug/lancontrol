package switchcli

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func (d *consoleNTPFixture) NTP(context.Context) (switches.NTPConfig, error) {
	return d.state, nil
}

type consoleSyslogRoundTripFixture struct {
	state    switches.SyslogConfig
	defaults switches.SyslogDestination
	writes   int
}

func (d *consoleSyslogRoundTripFixture) Syslog(context.Context) (switches.SyslogConfig, error) {
	return d.state, nil
}

func (d *consoleSyslogRoundTripFixture) Mutate(_ context.Context, request switches.Mutation, apply bool) (switches.Result, error) {
	result, err := request.Syslog.Plan(request.Action, d.state, d.defaults)
	if err == nil && apply && result.Changed {
		d.writes++
		d.state = result.After.(switches.SyslogConfig)
	}
	return result, err
}

func TestRunningConfigTimeAndLoggingRoundTrip(t *testing.T) {
	const ntpLine = "ntp server time.example.test version 3"
	const syslogLine = "logging host collector.example add 5140 protocol udp"

	peer := switches.NTPServer{Host: "time.example.test", Port: 123, Version: 3}
	dest := switches.SyslogDestination{Host: "collector.example", Port: 5140, Transport: "udp"}
	sourceNTP := &consoleNTPFixture{state: switches.NTPConfig{Mode: "unicast", Servers: []switches.NTPServer{peer}}}
	sourceSyslog := &consoleSyslogRoundTripFixture{state: switches.SyslogConfig{
		Enabled: new(true), Destinations: []switches.SyslogDestination{dest},
	}}
	var rendered bytes.Buffer
	source := console{out: &rendered, device: &switches.Connection{Session: testReadOnlySwitch{}, Services: switches.Services{
		NTPRead: sourceNTP, NTPWrite: sourceNTP, SyslogRead: sourceSyslog, SyslogWrite: sourceSyslog,
	}}}
	if err := source.execute(t.Context(), strings.Fields("show running-config")); err != nil {
		t.Fatal(err)
	}

	targetNTP := &consoleNTPFixture{state: switches.NTPConfig{Mode: "unicast"}}
	targetSyslog := &consoleSyslogRoundTripFixture{state: switches.SyslogConfig{Enabled: new(true)}, defaults: dest}
	var diff bytes.Buffer
	target := console{out: &diff, device: &switches.Connection{Session: testReadOnlySwitch{}, Services: switches.Services{
		NTPWrite: targetNTP, SyslogWrite: targetSyslog,
	}}}
	for _, expected := range []string{ntpLine, syslogLine} {
		var line string
		for candidate := range strings.SplitSeq(rendered.String(), "\n") {
			if candidate == expected {
				line = candidate
				break
			}
		}
		if line == "" {
			t.Fatalf("missing %q in:\n%s", expected, &rendered)
		}
		diff.Reset()
		for _, command := range []string{"configure session replay", line, "show session-config diffs", "commit"} {
			if err := target.execute(t.Context(), strings.Fields(command)); err != nil {
				t.Fatalf("%s: %v", command, err)
			}
		}
		if !strings.Contains(diff.String(), "+"+line+"\n") {
			t.Errorf("diff did not preserve EOS syntax %q:\n%s", line, &diff)
		}
	}
	peers := targetNTP.state.Servers
	if targetNTP.writes != 1 || len(peers) != 1 || peers[0].Host != peer.Host || peers[0].Version != peer.Version {
		t.Errorf("replayed time servers = %+v, writes=%d", peers, targetNTP.writes)
	}
	destinations := targetSyslog.state.Destinations
	if targetSyslog.writes != 1 || len(destinations) != 1 || destinations[0] != dest {
		t.Errorf("replayed log destinations = %+v, writes=%d", destinations, targetSyslog.writes)
	}
}

func TestRunningConfigShowsReadOnlyNTPSettings(t *testing.T) {
	ntp := &consoleNTPFixture{state: switches.NTPConfig{
		Mode: "unicast", PollIntervalSeconds: 64,
		Servers: []switches.NTPServer{
			{Host: "time.example", Role: "primary", Port: 123, Priority: 1, Version: 4},
			{Host: "other.example", Port: 1123, Priority: 2, Version: 3},
		},
	}}
	var out bytes.Buffer
	c := console{out: &out, device: &switches.Connection{Session: testReadOnlySwitch{}, Services: switches.Services{NTPRead: ntp}}}
	if err := c.execute(t.Context(), strings.Fields("show running-config")); err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{
		"! NTP client mode: unicast\n", "! NTP configured poll interval: 64 seconds\n",
		"ntp server time.example version 4\n", "! NTP peer time.example primary port 123 priority 1\n",
		"! NTP peer other.example port 1123 priority 2 version 3\n",
	} {
		if !strings.Contains(out.String(), line) {
			t.Errorf("missing %q in:\n%s", line, &out)
		}
	}
	ops, checks, issues := compileConfigCopy(out.String(), configCopyScope{})
	if len(ops) != 0 || len(issues) != 0 || len(checks) != 1 || checks[0].text != "ntp server time.example version 4" {
		t.Fatalf("copy did not retain just the representable peer as a readback check: %v, %v, %v", ops, checks, issues)
	}
}

func TestRunningConfigOmitsUnwritableLoggingDestinations(t *testing.T) {
	udp := switches.SyslogDestination{Host: "collector.example", Port: 514, Transport: "udp"}
	for _, tc := range []struct {
		name string
		dest []switches.SyslogDestination
	}{
		{"tcp", []switches.SyslogDestination{{Host: "tcp.example", Port: 1514, Transport: "tcp"}}},
		{"multiple", []switches.SyslogDestination{udp, {Host: "second.example", Port: 514, Transport: "udp"}}},
		{"unreported", []switches.SyslogDestination{{Host: "unknown.example"}}},
		{"disabled destination", []switches.SyslogDestination{{Host: "disabled.example", Port: 514, Transport: "udp", Enabled: new(false)}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := &consoleSyslogRoundTripFixture{state: switches.SyslogConfig{Enabled: new(true), Destinations: tc.dest}}
			var out bytes.Buffer
			c := console{out: &out, device: &switches.Connection{Session: testReadOnlySwitch{}, Services: switches.Services{
				SyslogRead: d, SyslogWrite: d,
			}}}
			if err := c.execute(t.Context(), strings.Fields("show running-config")); err != nil {
				t.Fatal(err)
			}
			if got := out.String(); strings.Contains(got, "\nlogging host ") || !strings.Contains(got, "see show logging") {
				t.Errorf("omitted destination should be reported without a writable command:\n%s", got)
			}
		})
	}
}
