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
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

func TestGS308TIGMPGlobalMutation(t *testing.T) {
	for _, test := range []struct {
		name              string
		apply             bool
		enabled           bool
		stale             bool
		concurrent        bool
		dependency        string
		verifiedOnly      bool
		verifiedSession   bool
		changeOnApply     bool
		changeHeaderCheck bool
		missingVLANTable  bool
		wantErr           error
		wantPosts         int32
	}{
		{name: "plan", enabled: true},
		{name: "no-op", apply: true, dependency: "vlan"},
		{name: "apply", apply: true, enabled: true, changeOnApply: true, wantPosts: 1},
		{name: "stale baseline", apply: true, enabled: true, stale: true, wantErr: switches.ErrConflict},
		{name: "snooping interface", apply: true, enabled: true, dependency: "interface", wantErr: switches.ErrConflict},
		{name: "snooping VLAN", enabled: true, dependency: "vlan", wantErr: switches.ErrConflict},
		{name: "global querier", apply: true, enabled: true, dependency: "querier", wantErr: switches.ErrConflict},
		{name: "router interface", apply: true, enabled: true, dependency: "router interface", wantErr: switches.ErrConflict},
		{name: "router VLAN on last LAG", enabled: true, dependency: "router VLAN", wantErr: switches.ErrConflict},
		{name: "router VLAN invalid selector", apply: true, enabled: true, dependency: "router selector", wantErr: switches.ErrConflict},
		{name: "router VLAN malformed flag", apply: true, enabled: true, dependency: "router malformed", wantErr: switches.ErrConflict},
		{name: "router VLAN appears after change", apply: true, enabled: true, dependency: "router readback",
			changeOnApply: true, wantErr: switches.ErrApplyUncertain, wantPosts: 1},
		{name: "missing VLAN table", apply: true, enabled: true, missingVLANTable: true, wantErr: switches.ErrConflict},
		{name: "concurrent change", apply: true, enabled: true, concurrent: true, wantErr: switches.ErrConflict},
		{name: "verified only", apply: true, enabled: true, verifiedOnly: true, wantErr: switches.ErrUnsupported},
		{name: "verified connection", apply: true, enabled: true, verifiedSession: true, wantErr: switches.ErrUnsupported},
		{name: "acknowledgment without change", apply: true, enabled: true, wantErr: switches.ErrApplyUncertain, wantPosts: 1},
		{name: "unintended header check change", apply: true, enabled: true, changeOnApply: true,
			changeHeaderCheck: true, wantErr: switches.ErrApplyUncertain, wantPosts: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			var posts, configReads atomic.Int32
			var routerVLANReads [16]atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				cmd := r.URL.Query().Get("cmd")
				switch {
				case r.Method == http.MethodPost && r.URL.Path == "/cgi/set.cgi" && cmd == "mcast_igsGlobal":
					posts.Add(1)
					var body map[string]json.RawMessage
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) != 1 {
						t.Errorf("invalid IGMP form: %v", err)
					}
					for encoded := range body {
						form, err := url.ParseQuery(encoded)
						if err != nil || len(form) != 5 || form.Get("igsState") != "1" || form.Get("vlaidIgmpState") != "1" ||
							form.Get("xsrf") != "fixture-token" || form.Get("_ds") != "1" || form.Get("_de") != "1" {
							t.Errorf("unexpected IGMP form: %v, %v", form, err)
						}
					}
					io.WriteString(w, `{"status":"ok"}`)
				case r.Method == http.MethodGet && r.URL.Path == "/cgi/get.cgi":
					switch cmd {
					case "home_home":
						io.WriteString(w, `{"data":{"model":"GS308T","sysSN":"fixture-igmp","xsrf":"fixture-token"}}`)
					case "sys_info":
						io.WriteString(w, `{"data":{"txtVerModelName":"GS308T","txtSwVer":"1.0.5.12","txtBootVer":"1.0.0.1"}}`)
					case "mcast_igsGlobal":
						read := configReads.Add(1)
						state, validate := 0, 1
						if posts.Load() != 0 && test.changeOnApply {
							state = 1
						}
						if posts.Load() != 0 && test.changeHeaderCheck || test.concurrent && read > 1 {
							validate = 0
						}
						fmt.Fprintf(w, `{"data":{"igsState":%d,"vlaidIgmpState":%d}}`, state, validate)
					case "mcast_igsIntf":
						first := 0
						if test.dependency == "interface" {
							first = 1
						}
						io.WriteString(w, `{"data":{"ports":[`)
						for i := range 16 {
							if i != 0 {
								io.WriteString(w, ",")
							}
							fmt.Fprintf(w, `{"admin":%d}`, first)
							first = 0
						}
						io.WriteString(w, `]}}`)
					case "mcast_igsVlan":
						switch {
						case test.missingVLANTable:
							io.WriteString(w, `{"data":{}}`)
						case test.dependency == "vlan":
							io.WriteString(w, `{"data":{"igsVlans":[{"vlanId":1,"state":1,"qryEn":0}]}}`)
						default:
							io.WriteString(w, `{"data":{"igsVlans":null}}`)
						}
					case "mcast_igsQry":
						state := 0
						if test.dependency == "querier" {
							state = 1
						}
						fmt.Fprintf(w, `{"data":{"igsQryState":%d}}`, state)
					case "mcast_igsRtIntf":
						io.WriteString(w, `{"data":{"ports":[`)
						for i := range 16 {
							if i != 0 {
								io.WriteString(w, ",")
							}
							flag := 0
							if i == 15 && test.dependency == "router interface" {
								flag = 1
							}
							fmt.Fprintf(w, `{"rtEn":%d}`, flag)
						}
						io.WriteString(w, `]}}`)
					case "mcast_igsRtVlan":
						port, err := strconv.Atoi(r.URL.Query().Get("selPort"))
						if err != nil || port < 0 || port >= 16 {
							t.Errorf("invalid router VLAN selector: %s", r.URL)
							http.NotFound(w, r)
							return
						}
						routerVLANReads[port].Add(1)
						rows := "null"
						if port == 15 {
							switch {
							case test.dependency == "router VLAN", test.dependency == "router readback" && posts.Load() != 0:
								rows = `[{"vlanId":42,"rtEn":1}]`
							case test.dependency == "router selector":
								port = 14
							case test.dependency == "router malformed":
								rows = `[{"vlanId":42}]`
							default:
								rows = `[{"vlanId":42,"rtEn":0}]`
							}
						}
						fmt.Fprintf(w, `{"data":{"selPort":%d,"igsVlans":%s}}`, port, rows)
					default:
						t.Errorf("unexpected read: %s", cmd)
						http.NotFound(w, r)
					}
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(server.Close)
			origin, err := url.Parse(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			d := &device{origin: origin, client: server.Client(), profile: profiles[0], serial: "fixture-igmp", verifiedOnly: test.verifiedSession}
			before := normalizedIGMP(IGMPGlobalConfig{ValidateIPHeaders: !test.stale})
			ctx := t.Context()
			if test.verifiedOnly {
				ctx = webmgmt.WithVerifiedOnly(ctx)
			}
			conn := switches.Connection{Services: switches.Services{IGMPConfigRead: d, IGMPConfigWrite: d}}
			request := switches.Mutation{Resource: "igmp_config", Action: "update", IGMPConfig: &switches.MulticastSnoopingIntent{
				Global: &switches.MulticastSnoopingGlobalIntent{Enabled: &test.enabled, Expected: &before},
			}}
			result, err := conn.Mutate(ctx, request, test.apply)
			if !errors.Is(err, test.wantErr) {
				t.Fatalf("IGMP update = %+v, %v; want error %v", result, err, test.wantErr)
			}
			if test.wantErr == nil {
				after := normalizedIGMP(IGMPGlobalConfig{Enabled: test.enabled, ValidateIPHeaders: true})
				if result.Changed != test.enabled || !reflect.DeepEqual(result.Before, before) || !reflect.DeepEqual(result.After, after) {
					t.Errorf("IGMP update = %+v; want before %+v and after %+v", result, before, after)
				}
			}
			if got := posts.Load(); got != test.wantPosts {
				t.Errorf("sent %d native writes; want %d", got, test.wantPosts)
			}
			var wantReads int32
			switch test.name {
			case "plan":
				wantReads = 1
			case "apply":
				wantReads = 2
			case "no-op":
				wantReads = 0
			default:
				return
			}
			for i := range routerVLANReads {
				if got := routerVLANReads[i].Load(); got != wantReads {
					t.Errorf("read VLAN router policy %d times for interface %d; want %d", got, i, wantReads)
				}
			}
		})
	}
}
