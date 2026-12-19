package switchcli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/cavanaug/switchctl/internal/switches"
)

func TestSyslogCommandsAndAPIValidation(t *testing.T) {
	for _, tc := range []struct {
		command, action, method string
	}{
		{"logging host collector.example", "create", "POST"},
		{"no logging host collector.example", "delete", "DELETE"},
	} {
		request, err := parseCommandMutation(strings.Fields(tc.command))
		if err != nil || request.Resource != "syslog" || request.Action != tc.action ||
			!matchesSwitchRoute("syslog", tc.method, request) {
			t.Fatalf("%q: request=%+v, err=%v", tc.command, request, err)
		}
	}
	for _, host := range []string{"-collector", "collector.example:514", "collector.example; reboot", "https://collector.example"} {
		_, _, err := parseSyslogCommand([]string{"logging", "host", host})
		if err == nil {
			t.Fatalf("accepted invalid host %q", host)
		}
	}
}

func TestShowLoggingListsEveryDestination(t *testing.T) {
	var out bytes.Buffer
	config := switches.SyslogConfig{Enabled: new(false), Destinations: []switches.SyslogDestination{
		{Host: "192.0.2.10", Port: 514, Transport: "udp", Severity: new(0)},
		{Host: "collector.example", Port: 1514, Transport: "tcp"},
	}}
	if err := showSyslog(&out, config); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"disabled", "192.0.2.10", "collector.example", "1514", "emergency"} {
		if !strings.Contains(out.String(), text) {
			t.Fatalf("show logging omitted %q: %s", text, &out)
		}
	}
}
