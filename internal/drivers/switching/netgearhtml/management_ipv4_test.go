package netgearhtml

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestGS324TManagementIPv4ReadsAddressAndDNS(t *testing.T) {
	const ipForm = `<form method="post" action="/ipConfiguration.html/a1">
<input type="hidden" name="err_flag" value="0"><input type="hidden" name="err_msg" value="">
<input type="hidden" name="v_1_4_1" value="None">
<input type="hidden" name="v_1_1_1" value="192.0.2.24">
<input type="hidden" name="v_1_2_1" value="255.255.255.0">
<input type="hidden" name="v_1_3_1" value="192.0.2.1">
<input type="hidden" name="v_2_1_1" value="42">
</form>`
	const dnsForm = `<form method="post" action="/dnsConfiguration.html/a1">
<input type="hidden" name="err_flag" value="0"><input type="hidden" name="err_msg" value="">
<input type="hidden" name="v_1_1_1" value="Enable">
<table><tr><td id="3_3_2">DNS Server</td></tr>
<tr><td id="g_3_3_2"><input type="hidden" name="v_g_3_3_2" value=""></td></tr>
<tr><td id="3_3_2"><input type="hidden" name="1.0.1.v_3_3_2" value="192.0.2.53">192.0.2.53</td></tr>
<tr><td id="3_3_2"><input type="hidden" name="1.0.2.v_3_3_2" value="2001:db8::53">2001:db8::53</td></tr>
</table></form>`
	network := &switches.IPv4Network{Address: "192.0.2.24/24", Gateway: "192.0.2.1"}
	for _, tc := range []struct {
		name, ip, dns, mode string
		configured          *switches.IPv4Network
	}{
		{"static", ipForm, dnsForm, switches.IPv4Static, network},
		{"DHCP", strings.Replace(ipForm, `"None"`, `"DHCP"`, 1), dnsForm, switches.IPv4DHCP, nil},
		{"BOOTP", strings.Replace(ipForm, `"None"`, `"Bootp"`, 1), dnsForm, "bootp", nil},
		{"bad mask", strings.Replace(ipForm, "255.255.255.0", "255.0.255.0", 1), dnsForm, "", nil},
		{"duplicate protocol", strings.Replace(ipForm, "</form>", `<input type="hidden" name="v_1_4_1" value="DHCP"></form>`, 1), dnsForm, "", nil},
		{"missing DNS field", ipForm, strings.Replace(dnsForm, `name="1.0.1.v_3_3_2"`, "", 1), "", nil},
		{"missing DNS cell identity", ipForm, strings.Replace(dnsForm, `id="3_3_2"><input`, `><input`, 1), "", nil},
		{"duplicate DNS row identity", ipForm, strings.Replace(dnsForm, "1.0.2.v_3_3_2", "1.0.1.v_3_3_2", 1), "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && r.URL.Path == "/ipConfiguration.html" {
					io.WriteString(w, tc.ip)
				} else if r.Method == http.MethodGet && r.URL.Path == "/dnsConfiguration.html" {
					io.WriteString(w, tc.dns)
				} else {
					t.Errorf("unexpected management IPv4 request: %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			origin, err := url.Parse(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			reader, ok := any(&device{origin: origin, client: server.Client()}).(switches.ManagementIPv4Reader)
			if !ok {
				t.Fatal("GS324T does not expose management IPv4 reads")
			}
			got, err := reader.ManagementIPv4(t.Context())
			if tc.mode == "" {
				if err == nil {
					t.Errorf("invalid management IPv4 response was accepted: %+v", got)
				}
				return
			}
			want := switches.ManagementIPv4{
				Interface: "Vlan42", Mode: tc.mode, Configured: tc.configured, Effective: network,
				DNSEnabled: true, NameServers: []string{"192.0.2.53"},
			}
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("management IPv4 = %+v, %v; want %+v", got, err, want)
			}
		})
	}
}
