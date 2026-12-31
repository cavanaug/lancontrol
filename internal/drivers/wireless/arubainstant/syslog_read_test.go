package arubainstant

import (
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

const (
	stockSyslogQuery  = `show running-config | include ^(version|syslog-server)([[:space:]]|$)`
	stockSyslogHeader = "version 8.13.2.0-8.13.2"
)

func TestStandaloneSyslogReadsConfiguredCollector(t *testing.T) {
	f := stock("Standalone")
	f.extra = map[string]string{stockSyslogQuery: stockSyslogHeader + "\nsyslog-server 192.0.2.9"}
	ap, err := qualify(t.Context(), f, true)
	if err != nil {
		t.Fatal(err)
	}
	defer ap.Close()
	f.commands = nil
	got, err := ap.Syslog(t.Context())
	want := switches.SyslogConfig{Destinations: []switches.SyslogDestination{{Host: "192.0.2.9"}}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("Syslog() = %+v, %v; want %+v", got, err, want)
	}
	if want := []string{showMode, showAPs, stockSyslogQuery}; !slices.Equal(f.commands, want) {
		t.Fatalf("native commands = %v; want %v", f.commands, want)
	}
}

func TestStandaloneSyslogPreservesOrderAndObservedEmpty(t *testing.T) {
	f := stock("Standalone")
	f.extra = map[string]string{
		stockSyslogQuery: stockSyslogHeader + "\r\n\r\nsyslog-server	192.0.2.12 192.0.2.9  192.0.2.10 \r\n",
	}
	ap, err := qualify(t.Context(), f, true)
	if err != nil {
		t.Fatal(err)
	}
	defer ap.Close()
	got, err := ap.Syslog(t.Context())
	want := switches.SyslogConfig{Destinations: []switches.SyslogDestination{{Host: "192.0.2.12"}, {Host: "192.0.2.9"}, {Host: "192.0.2.10"}}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("Syslog() = %+v, %v; want %+v", got, err, want)
	}
	f.extra[stockSyslogQuery] = stockSyslogHeader
	got, err = ap.Syslog(t.Context())
	want.Destinations = []switches.SyslogDestination{}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("empty Syslog() = %+v, %v; want %+v", got, err, want)
	}
}

func TestStandaloneSyslogRejectsNativeCommandError(t *testing.T) {
	ap, err := qualify(t.Context(), stock("Standalone"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer ap.Close()
	got, err := ap.Syslog(t.Context())
	var failure *wireless.Failure
	if !errors.As(err, &failure) || failure.Code != "operation_failed" || got.Destinations != nil {
		t.Fatalf("failed Syslog() = %+v, %v; want a failed read, not an empty config", got, err)
	}
}

func TestStandaloneSyslogStopsOnModeDrift(t *testing.T) {
	f := stock("Standalone")
	ap, err := qualify(t.Context(), f, true)
	if err != nil {
		t.Fatal(err)
	}
	defer ap.Close()
	f.mode = "Cluster"
	f.commands = nil
	_, err = ap.Syslog(t.Context())
	var failure *wireless.Failure
	if !errors.As(err, &failure) || failure.Code != "unsupported" || !slices.Equal(f.commands, []string{showMode}) {
		t.Fatalf("mode drift: %v, commands %v; want refusal before native config read", err, f.commands)
	}
}

func TestStandaloneSyslogRejectsIncompleteOrAmbiguousReads(t *testing.T) {
	for _, tc := range []struct {
		name   string
		output string
	}{
		{name: "filter returned nothing"},
		{name: "missing version witness", output: "syslog-server 192.0.2.9"},
		{name: "wrong version witness", output: "version 8.12.0.0-8.12.0"},
		{name: "duplicate header", output: stockSyslogHeader + "\n" + stockSyslogHeader},
		{name: "truncated directive", output: stockSyslogHeader + "\nsyslog-server"},
		{name: "truncated host", output: stockSyslogHeader + "\nsyslog-server 192.0.2.9 192.0.2."},
		{name: "trailing pager or warning", output: stockSyslogHeader + "\nsyslog-server 192.0.2.9\n--More--"},
		{name: "unexpected facility row", output: stockSyslogHeader + "\nlogging level warn system"},
		{name: "indented directive", output: stockSyslogHeader + "\n syslog-server 192.0.2.9"},
		{name: "duplicate directive", output: stockSyslogHeader + "\nsyslog-server 192.0.2.9\nsyslog-server 192.0.2.10"},
		{name: "duplicate collector", output: stockSyslogHeader + "\nsyslog-server 192.0.2.9 192.0.2.9"},
		{name: "too many collectors", output: stockSyslogHeader + "\nsyslog-server 192.0.2.9 192.0.2.10 192.0.2.11 192.0.2.12"},
		{name: "port and protocol not qualified", output: stockSyslogHeader + "\nsyslog-server 192.0.2.9:514 udp"},
		{name: "DNS name not qualified", output: stockSyslogHeader + "\nsyslog-server collector.example"},
		{name: "IPv6 address not qualified", output: stockSyslogHeader + "\nsyslog-server 2001:db8::9"},
		{name: "comma separation not qualified", output: stockSyslogHeader + "\nsyslog-server 192.0.2.9,192.0.2.10"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := stock("Standalone")
			f.extra = map[string]string{stockSyslogQuery: tc.output}
			ap, err := qualify(t.Context(), f, true)
			if err != nil {
				t.Fatal(err)
			}
			defer ap.Close()
			got, err := ap.Syslog(t.Context())
			var failure *wireless.Failure
			if !errors.As(err, &failure) || failure.Code != "operation_failed" || got.Destinations != nil {
				t.Fatalf("Syslog() = %+v, %v; want no partial result and a failed read", got, err)
			}
		})
	}
}
