package switchcli

import (
	"bytes"
	"encoding/json"
	"errors"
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
		{"logging host collector.example port 5140", "POST", "/syslog", `{"host":"collector.example","port":5140}`},
		{"logging host collector.example add 5140 protocol udp", "POST", "/syslog", `{"host":"collector.example","port":5140}`},
		{"LOGGING HOST collector.example ADD 514 PROTOCOL UDP", "POST", "/syslog", `{"host":"collector.example","port":514}`},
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

func TestSyslogRejectsInvalidExplicitPort(t *testing.T) {
	for _, command := range []string{
		"logging host collector.example port 0",
		"logging host collector.example port 65536",
		"logging host collector.example port unknown",
		"no logging host collector.example port 5140",
		"logging host collector.example add 0 protocol udp",
		"logging host collector.example add 65536 protocol udp",
		"logging host collector.example add 5140",
		"logging host collector.example add 5140 protocol sctp",
		"no logging host collector.example add 5140 protocol udp",
	} {
		if _, err := parseCommandMutation(strings.Fields(command)); err == nil {
			t.Errorf("accepted %q", command)
		}
	}
	for _, port := range []string{"0", "65536", "null", `"5140"`} {
		if _, err := decodeTestIntent("POST", "/syslog", `{"host":"collector.example","port":`+port+`}`); err == nil {
			t.Errorf("accepted JSON port %s", port)
		}
	}
}

func TestSyslogRejectsTCPAsUnsupported(t *testing.T) {
	request, err := parseCommandMutation(strings.Fields("logging host collector.example add 5140 protocol tcp"))
	if !errors.Is(err, switches.ErrUnsupported) || request.Syslog != nil {
		t.Fatalf("request=%+v, error=%v", request, err)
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

func TestSyslogDoesNotInventUnreportedPortOrTransport(t *testing.T) {
	dest := switches.SyslogDestination{Host: "collector.example", Severity: new(4)}
	var out bytes.Buffer
	if err := showSyslog(&out, switches.SyslogConfig{Destinations: []switches.SyslogDestination{dest}}); err != nil {
		t.Fatal(err)
	}
	if strings.Count(out.String(), "not reported") != 2 {
		t.Fatalf("unreported fields shown as known: %s", &out)
	}
	body, err := json.Marshal(dest)
	if err != nil || string(body) != `{"host":"collector.example","severity":4}` {
		t.Fatalf("unexpected API destination: %s (%v)", body, err)
	}
}
