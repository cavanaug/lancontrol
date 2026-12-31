package netgear

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"sync"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

func TestGS308TSystemInfo(t *testing.T) {
	d, _ := systemFixture(t, false, false)
	reader := profiles[0].services(d).SystemInfoRead
	if reader == nil {
		t.Fatal("system information not bound for GS308T")
	}
	got, err := reader.SystemInfo(t.Context())
	if err != nil || got.BaseMAC != "02:00:00:00:00:08" || got.SerialNumber != "fixture-system" ||
		got.ObjectID != "1.3.6.1.4.1.4526.100" || got.UptimeSeconds == nil || *got.UptimeSeconds != 93784 ||
		got.TotalMemoryBytes == nil || *got.TotalMemoryBytes != 4096*1024 ||
		got.AvailableMemoryBytes == nil || *got.AvailableMemoryBytes != 1024*1024 ||
		got.CPUUtilizationPercent != nil || got.Settings == nil || *got.Settings.Contact != "NOC" {
		t.Fatalf("system information = %+v, %v", got, err)
	}
}

func TestGS308TSystemSettingsPreviewApplyAndRestore(t *testing.T) {
	d, posts := systemFixture(t, false, false)
	writer, ok := any(d).(switches.SystemSettingsWriter)
	if !ok {
		t.Fatal("system settings writer missing")
	}
	before := switches.SystemSettings{Name: new("switch"), Location: new("Rack 1"), Contact: new("NOC")}
	patch := switches.SystemSettingsIntent{SystemSettings: switches.SystemSettings{Contact: new("")}, Expected: &before}
	for _, apply := range []bool{false, true} {
		result, err := writer.MutateSystemSettings(t.Context(), patch, apply)
		want := switches.Result{Changed: true, Before: before,
			After: switches.SystemSettings{Name: new("switch"), Location: new("Rack 1"), Contact: new("")}}
		if err != nil || !reflect.DeepEqual(result, want) {
			t.Fatalf("apply=%t: result=%+v, err=%v", apply, result, err)
		}
	}
	if got := posts(); got != 1 {
		t.Fatalf("native writes = %d; want 1", got)
	}
	if _, err := writer.MutateSystemSettings(t.Context(), patch, true); !errors.Is(err, switches.ErrConflict) {
		t.Fatalf("stale staged settings: %v", err)
	}
	restore := switches.SystemSettingsIntent{SystemSettings: before}
	if _, err := writer.MutateSystemSettings(t.Context(), restore, true); err != nil || posts() != 2 {
		t.Fatalf("restore: %v; native writes = %d", err, posts())
	}
	if result, err := writer.MutateSystemSettings(t.Context(), restore, true); err != nil || result.Changed || posts() != 2 {
		t.Fatalf("no-op: %+v, %v; native writes = %d", result, err, posts())
	}
}

func TestGS308TSystemSettingsWriteGuards(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		cloud, ignore, exclude bool
		want                   error
		posts                  int
	}{
		{name: "managed by cloud", cloud: true, want: switches.ErrUnsupported},
		{name: "verified only", exclude: true, want: switches.ErrUnsupported},
		{name: "acknowledgment without readback", ignore: true, want: switches.ErrApplyUncertain, posts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, posts := systemFixture(t, tc.cloud, tc.ignore)
			writer, ok := any(d).(switches.SystemSettingsWriter)
			if !ok {
				t.Fatal("system settings writer missing")
			}
			ctx := t.Context()
			if tc.exclude {
				ctx = webmgmt.WithVerifiedOnly(ctx)
			}
			patch := switches.SystemSettingsIntent{SystemSettings: switches.SystemSettings{Contact: new("")}}
			if _, err := writer.MutateSystemSettings(ctx, patch, true); !errors.Is(err, tc.want) || posts() != tc.posts {
				t.Fatalf("apply: %v; native writes = %d; want %v and %d", err, posts(), tc.want, tc.posts)
			}
		})
	}
}

func systemFixture(t *testing.T, cloud, ignore bool) (*device, func() int) {
	t.Helper()
	var mu sync.Mutex
	writes, contact := 0, "NOC"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method + " " + r.URL.Path + " " + r.URL.Query().Get("cmd") {
		case "GET /cgi/get.cgi home_home":
			io.WriteString(w, `{"data":{"model":"GS308T","sysSN":"fixture-system","xsrf":"fixture-token"}}`)
		case "GET /cgi/get.cgi sys_info":
			fmt.Fprintf(w, `{"data":{"txtVerModelName":"GS308T","txtSwVer":"1.0.5.12","txtBootVer":"1.0.0.1",
				"sysSN":"fixture-system","sysObjectOid":"1.3.6.1.4.1.4526.100","macAddr":"02:00:00:00:00:08","cloudApp":%t,
				"sysName":"switch","sysLocation":"Rack 1","sysContact":%q,"sysUpTimeDays":1,"sysUpTimeHours":2,
				"sysUpTimeMins":3,"sysUpTimeSecs":4}}`, cloud, contact)
		case "GET /cgi/get.cgi sys_cpu_status":
			io.WriteString(w, `{"data":{"totalSysMem":4096,"availMem":1024,"status":[{"data":"unstructured CPU table"}]}}`)
		case "POST /cgi/set.cgi sys_info":
			writes++
			var body map[string]json.RawMessage
			err := json.NewDecoder(r.Body).Decode(&body)
			if err != nil || len(body) != 1 {
				t.Errorf("invalid system form: %v", err)
			}
			for encoded := range body {
				form, err := url.ParseQuery(encoded)
				if err != nil || len(form) != 6 || form.Get("sysName") != "switch" || form.Get("sysLocation") != "Rack 1" ||
					!form.Has("sysContact") || form.Get("xsrf") != "fixture-token" || form.Get("_ds") != "1" || form.Get("_de") != "1" {
					t.Errorf("unexpected system form: %v, %v", form, err)
				}
				if !ignore {
					contact = form.Get("sysContact")
				}
			}
			io.WriteString(w, `{"status":"ok"}`)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	origin, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	return &device{origin: origin, client: server.Client(), profile: profiles[0], serial: "fixture-system"}, func() int {
		mu.Lock()
		defer mu.Unlock()
		return writes
	}
}
