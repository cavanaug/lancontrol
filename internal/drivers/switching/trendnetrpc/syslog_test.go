package trendnetrpc_test

import (
	"errors"
	"reflect"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestStockRPCSyslogRead(t *testing.T) {
	for _, tc := range []struct {
		name, status, family, address, level string
		want                                 switches.SyslogConfig
		malformed                            bool
	}{
		{
			name: "disabled empty IPv4", status: "2", family: "1", address: "00:00:00:00", level: "2",
			want: switches.SyslogConfig{Enabled: new(false), Destinations: []switches.SyslogDestination{}},
		},
		{
			name: "enabled IPv4", status: "1", family: "1", address: "C0:00:02:0A", level: "3",
			want: switches.SyslogConfig{Enabled: new(true), Destinations: []switches.SyslogDestination{
				{Host: "192.0.2.10", Severity: new(6)},
			}},
		},
		{
			name: "disabled retained IPv6", status: "2", family: "2",
			address: "20:01:0d:b8:00:00:00:00:00:00:00:00:00:00:00:01", level: "2",
			want: switches.SyslogConfig{Enabled: new(false), Destinations: []switches.SyslogDestination{
				{Host: "2001:db8::1", Severity: new(4)},
			}},
		},
		{name: "unknown status", status: "0", family: "1", address: "00:00:00:00", level: "2", malformed: true},
		{name: "unknown family", status: "1", family: "3", address: "C0:00:02:0A", level: "3", malformed: true},
		{name: "bad octet", status: "1", family: "1", address: "C:000:02:0A", level: "3", malformed: true},
		{name: "nonhex address", status: "1", family: "1", address: "CG:00:02:0A", level: "3", malformed: true},
		{name: "wrong address width", status: "1", family: "2", address: "C0:00:02:0A", level: "3", malformed: true},
		{name: "missing address", status: "2", family: "1", level: "2", malformed: true},
		{name: "missing severity", status: "1", family: "1", address: "C0:00:02:0A", malformed: true},
		{name: "unknown severity", status: "1", family: "1", address: "C0:00:02:0A", level: "4", malformed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRSTPFixture(t)
			f.extraManifest = `,"chunk-3ca86e54":"cd264916"`
			remote := map[string]string{
				"syslogLogSrvStatus": tc.status, "syslogLogSrvIpType": tc.family,
				"syslogLogSrvFacility": "128", "syslogLogSrvInterfaceName": "0",
			}
			if tc.address != "" {
				remote["syslogLogSrvIpAddr"] = tc.address
			}
			if tc.level != "" {
				remote["syslogLogSrvLevel"] = tc.level
			}
			f.readOverrides["syslogLogSrv"] = remote
			client := openNarrowReadClient(t, f)
			caps, err := client.Capabilities()
			if err != nil || !caps["syslog"] || caps["syslog_write"] {
				t.Fatalf("syslog capabilities = %v, %v", caps, err)
			}
			got, err := client.Syslog(t.Context())
			if tc.malformed {
				if err == nil || errors.Is(err, switches.ErrUnsupported) || got.Enabled != nil || len(got.Destinations) != 0 {
					t.Fatalf("malformed syslog read = %+v, %v", got, err)
				}
			} else if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("syslog read = %+v, %v; want %+v", got, err, tc.want)
			}
			f.assertWrites(t, 0)
		})
	}
}

func TestRPCSyslogRequiresExactStockReadProfile(t *testing.T) {
	for _, name := range []string{"unqualified bootloader", "unqualified UI", "unqualified sibling"} {
		t.Run(name, func(t *testing.T) {
			f := newRSTPFixture(t)
			f.extraManifest = `,"chunk-3ca86e54":"cd264916"`
			switch name {
			case "unqualified bootloader":
				f.boot = "2.00.000"
			case "unqualified UI":
				f.extraManifest = `,"chunk-3ca86e54":"31d6cfe0"`
			case "unqualified sibling":
				f.model, f.objectID, f.ports, f.copper = "TEG-3182WS", "1.3.6.1.4.1.28866.2.56", 18, 16
				f.vlanBitmap = "ff:ff:c0:00:00:00:00:00"
			}
			client := openRPCFixtureClient(t, f, false)
			caps, err := client.Capabilities()
			if err != nil || caps["syslog"] || caps["syslog_write"] {
				t.Fatalf("unqualified syslog capabilities = %v, %v", caps, err)
			}
			if result, err := client.Syslog(t.Context()); !errors.Is(err, switches.ErrUnsupported) {
				t.Fatalf("unqualified syslog read = %+v, %v", result, err)
			}
		})
	}
}
