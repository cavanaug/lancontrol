package netgear

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestGS308TSyslog(t *testing.T) {
	const (
		host = "collector.example"
		row  = `{"type":2,"host":"collector.example","port":514,"sev":2,"status":"lang('log','txtActive')"}`
	)
	for _, tc := range []struct {
		name, hosts, action, target, wire string
		enabled                           bool
		ignore                            string
		want                              error
		port                              int
	}{
		{"forwarding disabled", `[]`, "create", host, "", false, "", switches.ErrConflict, 0},
		{"default severity", `[]`, "create", host, "log_remoteAdd", true, "", nil, 0},
		{"explicit port", `[]`, "create", host, "log_remoteAdd", true, "", nil, 5140},
		{"explicit port mismatch", "[" + row + "]", "create", host, "", true, "", switches.ErrConflict, 5140},
		{"existing host with forwarding disabled", "[" + row + "]", "create", host, "", false, "", switches.ErrConflict, 0},
		{"create no-op", "[" + row + "]", "create", "COLLECTOR.example", "", true, "", nil, 0},
		{"delete matching", "[" + row + "]", "delete", host, "log_remoteDel", true, "", nil, 0},
		{"delete other host", "[" + row + "]", "delete", "other.example", "", true, "", nil, 0},
		{"different destination", "[" + row + "]", "create", "other.example", "", true, "", switches.ErrConflict, 0},
		{"multiple destinations", "[" + row + "," + strings.Replace(row, host, "other.example", 1) + "]", "delete", host, "", true, "", switches.ErrConflict, 0},
		{"missing host table", `null`, "create", host, "", true, "", errBadJSON, 0},
		{"unchanged add readback", `[]`, "create", host, "log_remoteAdd", true, "log_remoteAdd", switches.ErrApplyUncertain, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			hosts, enabled := tc.hosts, tc.enabled
			var writes []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				cmd := r.URL.Query().Get("cmd")
				if r.Method == http.MethodGet {
					switch cmd {
					case "log_remote":
						state := 0
						if enabled {
							state = 1
						}
						fmt.Fprintf(w, `{"data":{"state":%d,"udp_min":1,"udp_max":65535,"hosts":%s}}`, state, hosts)
					case "sys_info":
						fmt.Fprint(w, `{"data":{"txtVerModelName":"GS308T","txtSwVer":"1.0.5.12"}}`)
					case "home_home":
						fmt.Fprint(w, `{"data":{"model":"GS308T","sysSN":"fixture-syslog","xsrf":"fixture-token"}}`)
					default:
						t.Errorf("unexpected GET %s", cmd)
						http.NotFound(w, r)
					}
					return
				}
				writes = append(writes, cmd)
				var body map[string]json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) != 1 {
					t.Errorf("invalid request form: %v", err)
				}
				want := url.Values{"_ds": {"1"}, "_de": {"1"}, "xsrf": {"fixture-token"}}
				switch cmd {
				case "log_remoteAdd":
					want.Set("type", "2")
					want.Set("host", host)
					if tc.ignore != cmd {
						hosts = "[" + row + "]"
					}
					if tc.port != 0 {
						want.Set("port", "5140")
						hosts = strings.Replace(hosts, `"port":514,`, `"port":5140,`, 1)
					}
				case "log_remoteDel":
					want.Set("selEntry", host)
					hosts = `[]`
				default:
					t.Errorf("unexpected POST %s", cmd)
				}
				for encoded := range body {
					form, err := url.ParseQuery(encoded)
					if err != nil || !reflect.DeepEqual(form, want) {
						t.Errorf("%s form = %v, %v; want %v", cmd, form, err, want)
					}
				}
				fmt.Fprint(w, `{"status":"ok"}`)
			}))
			t.Cleanup(server.Close)
			origin, err := url.Parse(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			d := &device{origin: origin, client: server.Client(), profile: profiles[0], serial: "fixture-syslog"}
			conn := switches.Connection{Services: switches.Services{SyslogRead: d, SyslogWrite: d}}
			request := switches.Mutation{Resource: "syslog", Action: tc.action, Syslog: &switches.SyslogIntent{Host: tc.target}}
			if tc.port != 0 {
				body := fmt.Sprintf(`{"host":%q,"port":%d}`, tc.target, tc.port)
				if err := json.Unmarshal([]byte(body), request.Syslog); err != nil {
					t.Fatal(err)
				}
			}
			for _, apply := range []bool{false, true} {
				result, err := conn.Mutate(t.Context(), request, apply)
				want := tc.want
				if !apply && errors.Is(want, switches.ErrApplyUncertain) {
					want = nil
				}
				if !errors.Is(err, want) || err == nil && result.Changed != (tc.wire != "") {
					t.Fatalf("apply=%v: result=%+v, err=%v; want %v", apply, result, err, want)
				}
				wire := ""
				if apply {
					wire = tc.wire
				}
				mu.Lock()
				got := strings.Join(writes, " ")
				mu.Unlock()
				if got != wire {
					t.Fatalf("apply=%v: writes=%q, want %q", apply, got, wire)
				}
				if err == nil && result.Changed && apply {
					actual, err := conn.SyslogRead.Syslog(t.Context())
					if err != nil || !reflect.DeepEqual(result.After, actual) {
						t.Fatalf("apply returned %+v; live read = %+v, %v", result.After, actual, err)
					}
				}
			}
		})
	}
}
