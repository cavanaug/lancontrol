package hrui

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"sync"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestSODOLAManagementAddressWritesUseStockForm(t *testing.T) {
	var mu sync.Mutex
	mode, mask, gateway, writes := "0", "255.255.255.0", "192.0.2.1", 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/login.cgi":
			if r.Method == http.MethodPost {
				fmt.Fprint(w, "<html>Signed in</html>")
			} else {
				fmt.Fprint(w, loginForm)
			}
		case "/info.cgi":
			fmt.Fprint(w, systemPage)
		case "/ip.cgi":
			if r.Method == http.MethodPost {
				writes++
				if err := r.ParseForm(); err != nil {
					t.Error(err)
					return
				}
				want := url.Values{"cmd": {"ip"}, "dhcp_state": {"1"}}
				if writes == 1 {
					want = url.Values{"cmd": {"ip"}, "dhcp_state": {"0"}, "ip": {"192.0.2.6"},
						"netmask": {"255.255.255.128"}, "gateway": {"192.0.2.2"}}
				}
				if !reflect.DeepEqual(r.PostForm, want) {
					t.Errorf("native post = %v, want %v", r.PostForm, want)
				}
				if writes <= 2 {
					mode = want.Get("dhcp_state")
					if mode == "0" {
						mask, gateway = want.Get("netmask"), want.Get("gateway")
					}
				}
			}
			fmt.Fprintf(w, `<form method="post" action="ip.cgi" onsubmit="return ConfirmBox(this.form)">
<select name="dhcp_state"><option value="%s" selected></option></select>
<input type="text" name="ip" value="192.0.2.6"><input type="text" name="netmask" value="%s">
<input type="text" name="gateway" value="%s"><input type="hidden" name="cmd" value="ip"></form>`, mode, mask, gateway)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	connection, err := Connect(t.Context(), server.URL, true, func(bool) (string, string, error) { return "lab", "fixture", nil })
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	static := switches.Mutation{Resource: "management_ipv4", Action: "update",
		ManagementIPv4: &switches.ManagementIPv4Intent{Mode: new(switches.IPv4Static), Address: new("192.0.2.6/25"), Gateway: new("192.0.2.2")}}
	result, err := connection.Mutate(t.Context(), static, false)
	if err != nil || !result.Changed {
		t.Fatalf("static preview = %+v, %v", result, err)
	}
	result, err = connection.Mutate(t.Context(), static, true)
	if err != nil || result.Verification != "verified" {
		t.Fatalf("static apply = %+v, %v", result, err)
	}
	dhcp := switches.Mutation{Resource: "management_ipv4", Action: "update",
		ManagementIPv4: &switches.ManagementIPv4Intent{Mode: new(switches.IPv4DHCP)}}
	result, err = connection.Mutate(t.Context(), dhcp, true)
	if err != nil || result.Verification != "verified" || result.After.(switches.ManagementIPv4).Mode != switches.IPv4DHCP {
		t.Fatalf("DHCP apply = %+v, %v", result, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if writes != 2 {
		t.Fatalf("writes = %d, want 2", writes)
	}
}
