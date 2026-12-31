package trendnetrest

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

func TestStockSystemRead(t *testing.T) {
	conn, _ := newSystemFixture(t)
	if conn.SystemInfoRead == nil || conn.ManagementIPv6Read == nil {
		t.Fatal("exact stock connection did not bind system readers")
	}
	info, err := conn.SystemInfoRead.SystemInfo(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if info.ProductName != "TEG-3102WS" || info.BaseMAC != fixtureDeviceMAC(0x73) ||
		info.SerialNumber != "FIXTURE-SERIAL" || info.ProtocolVersion != "v3.01.347" ||
		info.Description != "Fixture switch" || info.UptimeSeconds == nil || *info.UptimeSeconds != 12345 ||
		info.CPUUtilizationPercent == nil || *info.CPUUtilizationPercent != 6.75 ||
		info.TotalMemoryBytes == nil || *info.TotalMemoryBytes != 536870912 ||
		info.FreeMemoryBytes == nil || *info.FreeMemoryBytes != 0 ||
		info.Settings == nil || !reflect.DeepEqual(*info.Settings, fixtureSystemSettings()) {
		t.Fatalf("unexpected system information: %+v", info)
	}
	ipv6, err := conn.ManagementIPv6Read.ManagementIPv6(t.Context())
	wantIPv6 := switches.ManagementIPv6{
		Addresses: []switches.ManagementIPv6Address{
			{Interface: "Vlan2", Address: "fe80::5/128", Origin: "dynamic"},
			{Interface: "Vlan2", Address: "2001:db8::4/64", Origin: "static"},
		},
		ConfiguredGateway: "2001:db8::1",
	}
	if err != nil || !reflect.DeepEqual(ipv6, wantIPv6) {
		t.Fatalf("IPv6 = %+v, %v; want %+v", ipv6, err, wantIPv6)
	}
}

func TestStockSystemSettingsPatch(t *testing.T) {
	conn, f := newSystemFixture(t)
	if conn.SystemSettingsWrite == nil {
		t.Fatal("exact stock connection did not bind the system writer")
	}
	wantFields := switches.SystemName | switches.SystemContact | switches.SystemLocation
	if got := conn.SystemSettingsWrite.WritableSystemSettings(); got != wantFields {
		t.Fatalf("writable fields = %v, want %v", got, wantFields)
	}
	before := fixtureSystemSettings()
	intent := switches.SystemSettingsIntent{
		SystemSettings: switches.SystemSettings{Name: before.Name, Contact: stringPointer("")},
		Expected:       &before,
	}
	want := before
	want.Contact = stringPointer("")
	mutate := func(apply bool) (switches.Result, error) {
		return conn.Mutate(t.Context(), switches.Mutation{Resource: "system_settings", Action: "update", SystemSettings: &intent}, apply)
	}
	for _, apply := range []bool{false, true} {
		result, err := mutate(apply)
		if err != nil || !result.Changed || !reflect.DeepEqual(result.Before, before) || !reflect.DeepEqual(result.After, want) {
			t.Fatalf("apply=%t: result=%+v, err=%v", apply, result, err)
		}
		if !apply && len(f.patches()) != 0 {
			t.Fatal("preview sent a PATCH")
		}
	}
	if writes := f.patches(); !reflect.DeepEqual(writes, []map[string]string{{"systemContact": ""}}) {
		t.Fatalf("patches = %+v; want contact-only clear", writes)
	}
	if _, err := mutate(true); !errors.Is(err, switches.ErrConflict) || len(f.patches()) != 1 {
		t.Fatalf("stale write: %v; patches=%v", err, f.patches())
	}
	intent.Expected = nil
	if result, err := mutate(true); err != nil || result.Changed || len(f.patches()) != 1 {
		t.Fatalf("no-op write: %+v, %v; patches=%v", result, err, f.patches())
	}
	intent.Contact = before.Contact
	if result, err := mutate(true); err != nil || !result.Changed || !reflect.DeepEqual(result.After, before) {
		t.Fatalf("restore: %+v, %v", result, err)
	}
}

func TestStockSystemSettingsRejectInvalidAndVerifyFullReadback(t *testing.T) {
	conn, f := newSystemFixture(t)
	writer := conn.SystemSettingsWrite
	if writer == nil {
		t.Fatal("system writer is missing")
	}
	for _, settings := range []switches.SystemSettings{
		{},
		{Name: stringPointer("")},
		{Name: stringPointer("invalid name")},
		{Location: stringPointer("invalid.location")},
		{Contact: stringPointer(strings.Repeat("a", 256))},
	} {
		for _, apply := range []bool{false, true} {
			if _, err := writer.MutateSystemSettings(t.Context(), switches.SystemSettingsIntent{SystemSettings: settings}, apply); !errors.Is(err, switches.ErrInvalidRequest) {
				t.Fatalf("apply=%t: invalid intent accepted: %v", apply, err)
			}
		}
	}
	f.mu.Lock()
	f.diverge = true
	f.mu.Unlock()
	intent := switches.SystemSettingsIntent{SystemSettings: switches.SystemSettings{Name: stringPointer("New-Name")}}
	if _, err := writer.MutateSystemSettings(t.Context(), intent, true); !errors.Is(err, switches.ErrApplyUncertain) {
		t.Fatalf("unrelated readback change should be uncertain, got %v", err)
	}
	if writes := f.patches(); !reflect.DeepEqual(writes, []map[string]string{{"deviceName": "New-Name"}}) {
		t.Fatalf("patches = %+v; want a single name write", writes)
	}
}

func TestStockSystemServicesQualification(t *testing.T) {
	conn, f := newSystemFixture(t)
	if conn.SystemSettingsWrite == nil {
		t.Fatal("system writer is missing")
	}
	for _, tc := range []struct {
		name     string
		target   string
		verified bool
		read     bool
	}{
		{"verified-only", f.target, true, true},
		{"unmatched UI bundle", func() string {
			target, _ := newFixture(t, map[string]string{"/": loginPage + `<script src="` + writeBundle + `"></script>`})
			return target
		}(), false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			p := profiles[0]
			if tc.verified {
				ctx = webmgmt.WithVerifiedOnly(ctx)
				p = withFixtureWriteDigest(p)
			}
			other, err := connect(ctx, tc.target, true, credentials(t), []profile{p})
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			if (other.SystemInfoRead != nil) != tc.read || (other.ManagementIPv6Read != nil) != tc.read {
				t.Fatalf("unexpected read services: %+v", other.Services)
			}
			if tc.verified {
				if other.SystemSettingsWrite == nil || other.SystemSettingsWrite.WritableSystemSettings() != switches.SystemContact {
					t.Fatalf("verified-only WritableSystemSettings = %v, want SystemContact only", other.SystemSettingsWrite)
				}
				if _, err := other.SystemSettingsWrite.MutateSystemSettings(ctx, switches.SystemSettingsIntent{
					SystemSettings: switches.SystemSettings{Contact: stringPointer("Ops Team 202-555-0100")},
				}, false); err != nil {
					t.Fatalf("verified-only contact preview failed: %v", err)
				}
				var invalid *switches.InvalidRequestError
				if _, err := other.SystemSettingsWrite.MutateSystemSettings(ctx, switches.SystemSettingsIntent{
					SystemSettings: switches.SystemSettings{Contact: stringPointer("Ops / 202-555-0100")},
				}, false); !errors.As(err, &invalid) || invalid.Reason != switches.InvalidSystemSettings {
					t.Fatalf("invalid contact with slash = %v, want InvalidRequestError(%q)", err, switches.InvalidSystemSettings)
				}
			} else if other.SystemSettingsWrite != nil {
				t.Fatalf("unexpected SystemSettingsWrite on unmatched bundle: %+v", other.Services)
			}
		})
	}
	intent := switches.SystemSettingsIntent{SystemSettings: switches.SystemSettings{Name: stringPointer("New-Name")}}
	if _, err := conn.SystemSettingsWrite.MutateSystemSettings(webmgmt.WithVerifiedOnly(t.Context()), intent, true); !errors.Is(err, switches.ErrUnsupported) || len(f.patches()) != 0 {
		t.Fatalf("verified-only write: %v; patches=%v", err, f.patches())
	}
}

func TestStockSystemSettingsChecksLockedIdentity(t *testing.T) {
	conn, f := newSystemFixture(t)
	writer := conn.SystemSettingsWrite
	if writer == nil {
		t.Fatal("system writer is missing")
	}
	intent := switches.SystemSettingsIntent{SystemSettings: switches.SystemSettings{Name: stringPointer("New-Name")}}
	lock, err := lockApply(fixtureDeviceMAC(0x73))
	if err != nil {
		t.Fatal(err)
	}
	_, err = writer.MutateSystemSettings(t.Context(), intent, true)
	lock.Close()
	if !errors.Is(err, switches.ErrConflict) || len(f.patches()) != 0 {
		t.Fatalf("contended system apply: %v; patches=%v", err, f.patches())
	}
	f.mu.Lock()
	f.status = strings.Replace(f.status, fixtureDeviceMAC(0x73), fixtureDeviceMAC(0x74), 1)
	f.mu.Unlock()
	if _, err := writer.MutateSystemSettings(t.Context(), intent, true); !errors.Is(err, switches.ErrConflict) || len(f.patches()) != 0 {
		t.Fatalf("changed identity: %v; patches=%v", err, f.patches())
	}
}

type systemFixture struct {
	target  string
	mu      sync.Mutex
	status  string
	values  map[string]string
	writes  []map[string]string
	diverge bool
}

func newSystemFixture(t *testing.T) (*switches.Connection, *systemFixture) {
	t.Helper()
	p := withFixtureWriteDigest(profiles[0])
	f := &systemFixture{
		status: strings.Replace(deviceInfo, `"modelName":`, fmt.Sprintf(`"macAddr":%q,"deviceName":"Old-Name","serialNo":"FIXTURE-SERIAL","upTime":12345,"modelName":`, fixtureDeviceMAC(0x73)), 1),
		values: map[string]string{
			"deviceName": "Old-Name", "systemContact": "Fixture contact", "systemLocation": "",
			"systemDescription": "Fixture switch",
		},
	}
	target, _ := newFixture(t, map[string]string{"/": loginPage + `<script src="` + writeBundle + `"></script>`}, func(w http.ResponseWriter, r *http.Request) bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		if !strings.HasPrefix(r.URL.Path, "/api/system/") || strings.HasSuffix(r.URL.Path, "/login") || strings.HasSuffix(r.URL.Path, "/logout") {
			return false
		}
		if r.Header.Get("Authorization") != "Bearer fixture-token" {
			t.Error("unauthenticated system request")
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/system/status":
			fmt.Fprint(w, f.status)
		case r.Method == http.MethodGet && r.URL.Path == "/api/system/settings":
			if err := json.NewEncoder(w).Encode(map[string]any{"restful_res": map[string]any{"errCode": 0, "systemConfs": f.values}}); err != nil {
				t.Errorf("could not encode settings: %v", err)
			}
		case r.Method == http.MethodGet && r.URL.Path == "/api/system/utilization":
			fmt.Fprint(w, `{"restful_res":{"errCode":0,"systemUtilization":{"cpuUtil":{"idle":"93.25"},"memUtil":{"total":512,"free":0}}}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/system/settings/mgmtinterface/ipv6/advanced":
			fmt.Fprint(w, `{"restful_res":{"errCode":0,"mgmtIntfIPv6":{"ipv6Gateway":"2001:db8:0:0::1","mgmtIPv6Addr":[{"vlanID":2,"ipv6":"FE80::5","prefixLen":128,"type":"LinkLocal","method":"Dynamic"},{"vlanID":2,"ipv6":"2001:db8::4","prefixLen":64,"type":"Global","method":"Static"}]}}}`)
		case r.Method == http.MethodPatch && r.URL.Path == "/api/system/settings":
			var patch map[string]string
			if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
				t.Errorf("invalid settings PATCH: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return true
			}
			f.writes = append(f.writes, patch)
			for key, value := range patch {
				f.values[key] = value
			}
			if f.diverge {
				f.values["systemLocation"] = "Unintended location"
			}
			fmt.Fprint(w, `{"restful_res":{"errCode":0}}`)
		default:
			t.Errorf("unexpected system request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
		return true
	})
	f.target = target
	conn, err := connect(t.Context(), target, true, credentials(t), []profile{p})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	return conn, f
}

func (f *systemFixture) patches() []map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]string(nil), f.writes...)
}

func fixtureSystemSettings() switches.SystemSettings {
	return switches.SystemSettings{Name: stringPointer("Old-Name"), Location: stringPointer(""), Contact: stringPointer("Fixture contact")}
}

func stringPointer(value string) *string { return &value }
