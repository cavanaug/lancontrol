package switchcli

import (
	"bytes"
	"reflect"
	"strings"
	"testing"

	"github.com/cavanaug/switchctl/internal/switches"
)

func TestSyslogCommandsAndAPIValidation(t *testing.T) {
	for _, tc := range []struct {
		command, method, path, body string
	}{
		{"logging host collector.example", "POST", "/syslog", `{"host":"collector.example"}`},
		{"no logging host collector.example", "DELETE", "/syslog/collector.example", ""},
	} {
		request, err := parseCommandMutation(strings.Fields(tc.command))
		if err != nil {
			t.Fatal(err)
		}
		api, err := decodeTestIntent(tc.method, tc.path, tc.body)
		if err != nil || !reflect.DeepEqual(api, request) {
			t.Fatalf("%q: API intent=%+v, command intent=%+v, error=%v", tc.command, api, request, err)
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
