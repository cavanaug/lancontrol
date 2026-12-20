package netgear

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"sync"
	"testing"

	"github.com/cavanaug/switchctl/internal/switches"
)

func TestGS308TManagementIPv4PreservesManagementVLAN(t *testing.T) {
	var mu sync.Mutex
	mode, subnet, gateway, writes := 0, "255.255.255.0", "192.0.2.1", 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method + " " + r.URL.Query().Get("cmd") {
		case "GET sys_info":
			fmt.Fprint(w, `{"data":{"txtVerModelName":"GS308T","txtSwVer":"1.0.5.12"}}`)
		case "GET home_home":
			fmt.Fprint(w, `{"data":{"model":"GS308T","sysSN":"fixture-ipv4","xsrf":"fixture-token"}}`)
		case "GET sys_ip":
			fmt.Fprintf(w, `{"data":{"mode":%d,"ip":"192.0.2.10","subnet":%q,"gw":%q,"mgmtVid":42}}`, mode, subnet, gateway)
		case "GET sys_dnsConf":
			fmt.Fprint(w, `{"data":{"state":1,"maxLen":3,"dnss":[{"ip":"192.0.2.53"},{"ip":"2001:db8::53"}]}}`)
		case "POST sys_ip":
			writes++
			var body map[string]json.RawMessage
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) != 1 {
				t.Errorf("invalid NETGEAR JSON form: %v", err)
			}
			want := url.Values{"_ds": {"1"}, "_de": {"1"}, "xsrf": {"fixture-token"}, "mode": {"2"}, "mgmtVid": {"42"}}
			mode = 2
			if writes == 1 {
				mode, subnet, gateway = 0, "255.255.255.128", "192.0.2.2"
				want.Set("mode", "0")
				want.Set("ip", "192.0.2.10")
				want.Set("subnet", subnet)
				want.Set("gw", gateway)
			}
			for data := range body {
				form, err := url.ParseQuery(data)
				if err != nil || !reflect.DeepEqual(form, want) {
					t.Errorf("IPv4 form = %v, %v; want %v", form, err, want)
				}
			}
			fmt.Fprint(w, `{"status":"ok"}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	origin, _ := url.Parse(server.URL)
	d := &device{origin: origin, client: server.Client(), profile: profiles[0], serial: "fixture-ipv4"}
	connection := switches.Connection{Services: switches.Services{ManagementIPv4Plan: d, ManagementIPv4Write: d}}
	for _, intent := range []*switches.ManagementIPv4Intent{
		{Mode: new(switches.IPv4Static), Address: new("192.0.2.10/25"), Gateway: new("192.0.2.2")},
		{Mode: new(switches.IPv4DHCP)},
	} {
		result, err := connection.Mutate(t.Context(), switches.Mutation{
			Resource: "management_ipv4", Action: "update", ManagementIPv4: intent,
		}, true)
		if err != nil || result.Verification != "verified" || !result.Changed {
			t.Fatalf("apply %v: %+v, %v", *intent.Mode, result, err)
		}
		actual := result.After.(switches.ManagementIPv4)
		if actual.Interface != "Vlan42" || !reflect.DeepEqual(actual.NameServers, []string{"192.0.2.53"}) {
			t.Fatalf("management VLAN or DNS changed: %+v", actual)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if writes != 2 {
		t.Fatalf("writes = %d, want 2", writes)
	}
}
