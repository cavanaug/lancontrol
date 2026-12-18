package switchcli

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

func TestAPITPLinkEasySmart(t *testing.T) {
	t.Setenv("SWITCHCTL_PASSWORD", "fixture-password")
	for _, tc := range []struct {
		name, firmware, loginCode, apiError string
		recognized                          bool
		hasMAC                              bool
		wantLogins, wantLogouts             int32
	}{
		{"qualified", "1.0.0 Build 20211021 Rel.58928", "0", "", true, true, 1, 1},
		{"missing device MAC", "1.0.0 Build 20211021 Rel.58928", "0", "", true, false, 1, 1},
		{"unrecognized page", "", "", "unavailable", false, false, 0, 0},
		{"rejected login", "", "1", "unavailable", true, false, 1, 0},
		{"unqualified firmware", "1.0.0 Build 20210101 Rel.12345", "0", "unsupported", true, true, 1, 1},
		{"invalid VLAN membership", "1.0.0 Build 20211021 Rel.58928", "0", "unavailable", true, true, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logins, logouts atomic.Int32
			var authenticated atomic.Bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/login.cgi" {
					conn, _, err := w.(http.Hijacker).Hijack()
					if err != nil {
						t.Error(err)
						return
					}
					conn.Close()
					return
				}
				if r.URL.Path == "/" {
					if tc.recognized {
						fmt.Fprint(w, `<script>
var logonInfo = new Array(0, 0);
var banner = "https://www.tp-link.com";
document.write('<FORM id="form0" method="POST" name="submitForm" action="/logon.cgi">');
document.write('<INPUT type="text" name="username"><INPUT type="password" name="password">');
</script>`)
					}
					return
				}
				if r.URL.Path == "/logon.cgi" {
					logins.Add(1)
					if err := r.ParseForm(); err != nil || r.Method != http.MethodPost ||
						r.PostForm.Get("username") != "admin" || r.PostForm.Get("password") != "fixture-password" ||
						r.PostForm.Get("logon") != "Login" {
						t.Error("invalid native login")
					}
					authenticated.Store(tc.loginCode == "0")
					fmt.Fprintf(w, `<script>var logonInfo = new Array(%s, 0);</script>`, tc.loginCode)
					return
				}
				switch r.URL.Path {
				case "/SystemInfoRpm.htm", "/PortSettingRpm.htm", "/Vlan8021QRpm.htm", "/Vlan8021QPvidRpm.htm", "/Logout.htm":
				default:
					http.NotFound(w, r)
					return
				}
				if r.Method != http.MethodGet || !authenticated.Load() {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
					return
				}
				switch r.URL.Path {
				case "/SystemInfoRpm.htm":
					mac := `[]`
					if tc.hasMAC {
						mac = `["02:00:00:00:00:03"]`
					}
					fmt.Fprintf(w, `<script>var info_ds = {
descriStr:["Editable label"], hardwareStr:["TL-SG108E 4.0"], firmwareStr:[%q], macStr:%s
};</script>`, tc.firmware, mac)
				case "/PortSettingRpm.htm":
					fmt.Fprint(w, `<script>var max_port_num = 8;
var all_info = {
state:[1,1,1,1,1,1,1,0,0,0], spd_cfg:[1,1,1,1,1,1,1,1,0,0],
spd_act:[6,0,7,0,0,0,0,0,0,0], fc_cfg:[0,0,0,0,0,0,0,0,0,0], fc_act:[0,0,0,0,0,0,0,0,0,0],
 trunk_info:[0,0,0,0,0,2,2,0,0,0]
};</script>`)
				case "/Vlan8021QRpm.htm":
					tagged := "0x01"
					if tc.name == "invalid VLAN membership" {
						tagged = "0x100"
					}
					fmt.Fprintf(w, `<script>var qvlan_ds = {
state:1, portNum:8, count:1, vids:[42], names:["Lab, west"], tagMbrs:[%s], untagMbrs:[0x82]
};</script>`, tagged)
				case "/Vlan8021QPvidRpm.htm":
					fmt.Fprint(w, `<script>var pvid_ds = {state:1, portNum:8, pvids:[1,42,1,1,1,1,1,42]};</script>`)
				case "/Logout.htm":
					logouts.Add(1)
					authenticated.Store(false)
				}
			}))
			defer server.Close()

			envelope, _, err := callAPI(t, "snapshot", "", "--host", strings.TrimPrefix(server.URL, "http://"), "--username", "admin")
			if tc.apiError != "" {
				expectAPIError(t, tc.apiError, envelope, err)
			} else {
				if err != nil {
					t.Fatalf("snapshot failed: %v / %v", envelope, err)
				}
				data := envelope["data"].(map[string]any)
				device := map[string]any{"brand": "TP-Link", "model": "TL-SG108E", "hardware": "4.0", "firmware": tc.firmware}
				vlans := []any{map[string]any{"vlan_id": float64(42), "name": "Lab, west", "tagged_ports": []any{"1"}, "untagged_ports": []any{"2", "8"}}}
				lags := []any{map[string]any{"lag_id": "2", "members": []any{"6", "7"}, "mode": "static"}}
				if !reflect.DeepEqual(data["device"], device) || !reflect.DeepEqual(data["vlans"], vlans) || !reflect.DeepEqual(data["lags"], lags) {
					t.Fatalf("unexpected device, VLAN or LAG inventory: %v", data)
				}
				ports := data["interfaces"].([]any)
				want := map[string]any{"port": "8", "pvid": float64(42), "enabled": false, "link_up": false}
				if len(ports) != 8 || !reflect.DeepEqual(ports[7], want) ||
					ports[0].(map[string]any)["link_up"] != true || ports[2].(map[string]any)["link_up"] != nil {
					t.Fatalf("unexpected interface inventory: %v", ports)
				}
				capabilities := data["capabilities"].(map[string]any)
				if capabilities["vlan_write"] != tc.hasMAC || capabilities["interface_write"] != tc.hasMAC {
					t.Fatalf("unexpected write capabilities: %v", capabilities)
				}
			}
			if logins.Load() != tc.wantLogins || logouts.Load() != tc.wantLogouts {
				t.Fatalf("logins %d, logouts %d; want %d, %d", logins.Load(), logouts.Load(), tc.wantLogins, tc.wantLogouts)
			}
		})
	}
}

func TestCommandCreateVLANWithMembers(t *testing.T) {
	request, err := parseCommandMutation(strings.Fields("vlan create 42 Lab with untagged ports 2,4-5"))
	if err != nil || request.Action != "create" || request.VLAN == nil || request.VLAN.ID != 42 ||
		request.VLAN.Name == nil || *request.VLAN.Name != "Lab" ||
		request.VLAN.Untagged == nil || !reflect.DeepEqual(*request.VLAN.Untagged, []string{"2", "4", "5"}) {
		t.Fatalf("unexpected create intent: %+v, %v", request.VLAN, err)
	}
	for _, command := range []string{"vlan create 42 Lab with", "vlan create 42 Lab with tagged"} {
		if _, err := parseCommandMutation(strings.Fields(command)); err == nil {
			t.Fatalf("incomplete membership clause parsed as a name: %q", command)
		}
	}
}

func TestEnableDot1QIntent(t *testing.T) {
	const input = `{"api_version":1,"resource":"vlan_mode","action":"enable","vlan_mode":{"mode":"802.1q"}}`
	request, err := readAPIInput(strings.NewReader(input))
	if err != nil {
		t.Fatal(err)
	}
	command, err := parseCommandMutation(strings.Fields("vlan dot1q enable"))
	if err != nil || !reflect.DeepEqual(command, request) {
		t.Fatalf("command intent was %+v, want %+v; error %v", command, request, err)
	}
	for _, invalid := range []string{
		strings.Replace(input, `"enable"`, `"disable"`, 1),
		strings.Replace(input, `"802.1q"`, `"port-based"`, 1),
		strings.Replace(input, `,"vlan_mode":`, `,"vlan":{"vlan_id":42},"vlan_mode":`, 1),
	} {
		if _, err := readAPIInput(strings.NewReader(invalid)); err == nil {
			t.Fatalf("accepted invalid mode intent: %s", invalid)
		}
	}
}

func TestDisableDot1QIntent(t *testing.T) {
	const input = `{"api_version":1,"resource":"vlan_mode","action":"update","vlan_mode":{"mode":"none"}}`
	request, err := readAPIInput(strings.NewReader(input))
	if err != nil {
		t.Fatal(err)
	}
	command, err := parseCommandMutation(strings.Fields("vlan dot1q disable"))
	if err != nil || !reflect.DeepEqual(command, request) {
		t.Fatalf("command intent was %+v, want %+v; error %v", command, request, err)
	}
}
