package switchcli

import (
	"bytes"
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cavanaug/switchctl/internal/switches"
)

func TestShowSystemFormatsUptime(t *testing.T) {
	for _, tc := range []struct {
		seconds uint64
		want    string
	}{
		{0, "0s"},
		{59, "59s"},
		{3601, "1h 0m 1s"},
		{183845, "2d 3h 4m 5s"},
	} {
		var out bytes.Buffer
		if err := showSystemInfo(&out, switches.Identity{}, switches.SystemInfo{UptimeSeconds: &tc.seconds}, false); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), tc.want) || strings.Contains(out.String(), "Uptime (seconds)") {
			t.Errorf("uptime %d: got %q, want %q", tc.seconds, &out, tc.want)
		}
	}
}

func TestSystemSettingsCommandsMatchAPIIntents(t *testing.T) {
	for _, tc := range []struct{ command, fields string }{
		{"hostname rack-switch", `{"name":"rack-switch"}`},
		{"no hostname", `{"name":""}`},
		{"snmp-server location Rack 12", `{"location":"Rack 12"}`},
		{"snmp-server contact noc@example.test", `{"contact":"noc@example.test"}`},
		{"no snmp-server contact", `{"contact":""}`},
	} {
		t.Run(tc.command, func(t *testing.T) {
			command, err := parseCommandMutation(strings.Fields(tc.command))
			if err != nil {
				t.Fatal(err)
			}
			wire := `{"api_version":1,"resource":"system_settings","action":"update","system_settings":` + tc.fields + `}`
			api, err := readAPIInput(strings.NewReader(wire))
			if err != nil || !reflect.DeepEqual(command, api) {
				t.Fatalf("command=%+v, API=%+v, err=%v", command, api, err)
			}
		})
	}
}

type systemSessionFixture struct {
	testReadOnlySwitch
	baseline switches.SystemSettings
	requests []switches.SystemSettingsIntent
	applies  []bool
}

func (f *systemSessionFixture) SystemInfo(context.Context) (switches.SystemInfo, error) {
	return switches.SystemInfo{Settings: &f.baseline}, nil
}

func (f *systemSessionFixture) WritableSystemSettings() switches.SystemSetting {
	return switches.SystemName | switches.SystemLocation | switches.SystemContact
}

func (f *systemSessionFixture) MutateSystemSettings(_ context.Context, intent switches.SystemSettingsIntent, apply bool) (switches.Result, error) {
	f.requests = append(f.requests, intent)
	f.applies = append(f.applies, apply)
	return switches.Result{Changed: true}, nil
}

func TestConsoleStagesOneSystemSettingsCandidate(t *testing.T) {
	before := switches.SystemSettings{Name: new("old"), Location: new("Rack 1"), Contact: new("NOC")}
	driver := &systemSessionFixture{baseline: before}
	var out bytes.Buffer
	c := console{out: &out, device: &switches.Connection{
		Session: driver, Services: switches.Services{SystemInfoRead: driver, SystemSettingsWrite: driver},
	}}
	for _, command := range []string{
		"configure session", "hostname rack-switch", "snmp-server location Rack 2",
		"no snmp-server contact", "show session-config diffs",
	} {
		if err := c.execute(t.Context(), strings.Fields(command)); err != nil {
			t.Fatalf("%s: %v", command, err)
		}
	}
	if len(driver.requests) != 0 || !strings.Contains(out.String(), "hostname rack-switch") ||
		!strings.Contains(out.String(), "no snmp-server contact") {
		t.Fatalf("unexpected staged output: %s", &out)
	}
	for _, command := range []string{"commit --dry-run", "commit"} {
		if err := c.execute(t.Context(), strings.Fields(command)); err != nil {
			t.Fatalf("%s: %v", command, err)
		}
	}
	want := switches.SystemSettingsIntent{
		SystemSettings: switches.SystemSettings{Name: new("rack-switch"), Location: new("Rack 2"), Contact: new("")},
		Expected:       &before,
	}
	if !slices.Equal(driver.applies, []bool{false, true}) || !reflect.DeepEqual(driver.requests, []switches.SystemSettingsIntent{want, want}) {
		t.Errorf("preview/apply did not keep the same settings and baseline: %+v, %v", driver.requests, driver.applies)
	}
}
