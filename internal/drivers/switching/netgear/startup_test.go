package netgear

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

func TestGS308TStartupSave(t *testing.T) {
	for _, tc := range []struct {
		name         string
		exportBefore string
		exportAfter  string
		boot         string
		verifiedOnly bool
		rejectSave   bool
		genericAck   bool
		badPath      bool
		readOnly     bool
		wantSaves    int
		wantExports  int
		wantScope    []string
		wantErr      error
	}{
		{name: "verifies saved VLAN names, membership and PVIDs", wantSaves: 1, wantExports: 2,
			wantScope: []string{"vlan_names", "physical_vlan_membership", "physical_port_pvids"}},
		{name: "stale startup export", exportAfter: "stale", wantSaves: 1, wantExports: 2, wantErr: switches.ErrApplyUncertain},
		{name: "a wrong saved port PVID is uncertain", exportAfter: "pvid", wantSaves: 1, wantExports: 2, wantErr: switches.ErrApplyUncertain},
		{name: "a wrong saved tagged member is uncertain", exportAfter: "tagging", wantSaves: 1, wantExports: 2, wantErr: switches.ErrApplyUncertain},
		{name: "malformed startup config before save", exportBefore: "malformed", wantExports: 1, wantErr: switches.ErrConflict},
		{name: "startup header without a body", exportBefore: "empty-body", wantExports: 1, wantErr: switches.ErrConflict},
		{name: "startup with missing physical interface blocks", exportBefore: "incomplete", wantExports: 1, wantErr: switches.ErrConflict},
		{name: "another switch's startup export", exportBefore: "foreign", wantExports: 1, wantErr: switches.ErrConflict},
		{name: "unsupported scope without DHCP proof", exportBefore: "unsupported", wantExports: 1, wantErr: switches.ErrConflict},
		{name: "unqualified interface command without DHCP proof", exportBefore: "unsupported-port-command",
			wantExports: 1, wantErr: switches.ErrConflict},
		{name: "unsupported VLAN mode with independently verified DHCP", exportBefore: "dhcp", exportAfter: "dhcp",
			wantSaves: 1, wantExports: 2, wantScope: []string{"management_ipv4_mode"}},
		{name: "cannot change verification scope after save", exportAfter: "dhcp", wantSaves: 1, wantExports: 2, wantErr: switches.ErrApplyUncertain},
		{name: "rejected save stays uncertain", rejectSave: true, wantSaves: 1, wantExports: 1, wantErr: switches.ErrApplyUncertain},
		{name: "generic acknowledgment does not confirm save", genericAck: true, wantSaves: 1, wantExports: 1, wantErr: switches.ErrApplyUncertain},
		{name: "foreign download URL is refused before save", badPath: true, wantExports: 1, wantErr: switches.ErrConflict},
		{name: "different bootloader", boot: "1.0.0.2"},
		{name: "verified-only", verifiedOnly: true, wantSaves: 1, wantExports: 2,
			wantScope: []string{"vlan_names", "physical_vlan_membership", "physical_port_pvids"}},
		{name: "verified-only requires physical VLAN scope", verifiedOnly: true,
			exportBefore: "dhcp", wantExports: 1, wantErr: switches.ErrUnsupported},
		{name: "reads saved VLANs without saving", readOnly: true, verifiedOnly: true, wantExports: 1},
		{name: "refuses malformed saved VLANs", readOnly: true,
			exportBefore: "malformed", wantExports: 1, wantErr: errInvalidStartupConfig},
		{name: "refuses unqualified saved VLAN grammar", readOnly: true,
			exportBefore: "dhcp", wantExports: 1, wantErr: switches.ErrUnsupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key, err := rsa.GenerateKey(rand.Reader, 1024)
			if err != nil {
				t.Fatal(err)
			}
			session := base64.StdEncoding.EncodeToString([]byte("0123456789abcdefghijklmnopqrstuv10001" + key.N.Text(16)))
			var mu sync.Mutex
			var saves, exports, downloads int
			boot := tc.boot
			if boot == "" {
				boot = "1.0.0.1"
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				switch r.Method + " " + r.URL.Path + " " + r.URL.Query().Get("cmd") {
				case "GET /cgi/get.cgi home_login":
					fmt.Fprint(w, `{"data":{"model":"GS308T","title":"NETGEAR GS308T"}}`)
				case "POST /cgi/set.cgi home_loginAuth":
					fmt.Fprint(w, `{"authId":42}`)
				case "POST /cgi/set.cgi home_loginStatus":
					fmt.Fprintf(w, `{"data":{"status":"ok","firstLogin":false,"sess":%q}}`, session)
				case "GET /cgi/get.cgi home_home":
					fmt.Fprint(w, `{"data":{"model":"GS308T","sysSN":"FixtureSwitch","xsrf":"fixture-token","ports":[`)
					for _, prefix := range []string{"g", "l"} {
						for i := 1; i <= 8; i++ {
							fmt.Fprintf(w, `{"port":"%s%d"},`, prefix, i)
						}
					}
					fmt.Fprint(w, `{"port":"All"}]}}`)
				case "GET /cgi/get.cgi sys_info":
					fmt.Fprintf(w, `{"data":{"txtVerModelName":"GS308T","txtSwVer":"1.0.5.12","txtBootVer":%q,
						"sysSN":"FixtureSwitch","macAddr":"02:00:00:00:00:08"}}`, boot)
				case "GET /cgi/get.cgi vlan_status":
					fmt.Fprint(w, `{"data":{"vlans":[{"vlan":1,"name":"default","mbrs":"g2-g8,l1-l8"},
						{"vlan":2,"name":"Auto-VoIP","mbrs":""},{"vlan":4089,"name":"Auto-Video","mbrs":""},
						{"vlan":120,"name":"Bench LAN","mbrs":"g1,g2"},{"vlan":121,"name":"Tagged Test","mbrs":"g2"}]}}`)
				case "GET /cgi/get.cgi vlan_intf":
					fmt.Fprint(w, `{"data":{"ports":[`)
					for i := 0; i < 16; i++ {
						pvid, untagged, tagged := 1, "1", ""
						if i > 0 {
							fmt.Fprint(w, ",")
						}
						switch i {
						case 0:
							pvid, untagged = 120, "120"
						case 1:
							tagged = "120-121"
						}
						fmt.Fprintf(w, `{"pvid":%d,"af":0,"tagMbrStr":%q,"untagMbrStr":%q,"dynamicMbrStr":"","forbidMbrStr":""}`, pvid, tagged, untagged)
					}
					fmt.Fprint(w, `]}}`)
				case "GET /cgi/get.cgi sys_ip":
					fmt.Fprint(w, `{"data":{"mode":2,"mgmtVid":1,"ip":"192.0.2.3","subnet":"255.255.255.0","gw":"192.0.2.1"}}`)
				case "GET /cgi/get.cgi sys_dnsConf":
					fmt.Fprint(w, `{"data":{"state":1,"maxLen":3,"dnss":[]}}`)
				case "POST /cgi/set.cgi file_http_export":
					exports++
					checkStartupWireForm(t, r, `{"_ds=1&fileType=1&xsrf=fixture-token&_de=1":{}}`)
					filename := "../tmp/startup-config.cfg"
					if tc.badPath {
						filename = "//192.0.2.2/tmp/startup-config.cfg"
					}
					fmt.Fprintf(w, `{"status":"ok","filename":%q}`, filename)
				case "GET /tmp/startup-config.cfg ":
					downloads++
					version := tc.exportBefore
					if saves > 0 {
						version = tc.exportAfter
					} else if version == "" {
						version = "stale"
					}
					fmt.Fprint(w, startupFixtureText(version))
				case "POST /cgi/set.cgi home_save":
					saves++
					checkStartupWireForm(t, r, `{"_ds=1&empty=1&xsrf=fixture-token&_de=1":{}}`)
					if downloads != 1 {
						t.Error("save ran before validating a startup export")
					}
					switch {
					case tc.rejectSave:
						fmt.Fprint(w, `{"status":"error"}`)
					case tc.genericAck:
						fmt.Fprint(w, `{"status":"ok"}`)
					default:
						fmt.Fprint(w, `{"status":"ok","msgType":"save_success"}`)
					}
				case "POST /cgi/set.cgi home_logout":
					fmt.Fprint(w, `{"status":"ok"}`)
				default:
					t.Errorf("unexpected NETGEAR request: %s %s %s", r.Method, r.URL.Path, r.URL.Query().Get("cmd"))
					http.NotFound(w, r)
				}
			}))
			defer server.Close()

			ctx := t.Context()
			if tc.verifiedOnly {
				ctx = webmgmt.WithVerifiedOnly(ctx)
			}
			conn, err := Connect(ctx, server.URL, true, func(bool) (string, string, error) { return "", "fixture", nil })
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if tc.boot != "" {
				if conn.StartupSave != nil || conn.StartupConfigRead != nil {
					t.Fatal("unqualified device exposes startup configuration operations")
				}
				return
			}
			if conn.StartupSave == nil {
				t.Fatal("missing native startup save")
			}
			if tc.readOnly {
				if conn.StartupConfigRead == nil {
					t.Fatal("missing saved configuration reader")
				}
				result, err := conn.StartupConfigRead.StartupConfig(ctx)
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("startup read returned %v; want %v", err, tc.wantErr)
				}
				if err == nil && !slices.ContainsFunc(result.VLANs, func(vlan switches.VLAN) bool {
					return vlan.ID == 120 && vlan.Name == "Previous name" &&
						slices.Equal(vlan.Tagged, []string{"g2"}) && slices.Equal(vlan.Untagged, []string{"g1"})
				}) {
					t.Errorf("did not return saved VLAN state: %+v", result)
				}
			} else {
				result, err := conn.StartupSave.SaveStartup(ctx)
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("startup save returned %v; want %v", err, tc.wantErr)
				}
				if !slices.Equal(result.VerifiedResources, tc.wantScope) {
					t.Errorf("verified scope = %v, want %v", result.VerifiedResources, tc.wantScope)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if saves != tc.wantSaves || exports != tc.wantExports {
				t.Fatalf("sent %d saves and %d exports; want %d saves and %d exports", saves, exports, tc.wantSaves, tc.wantExports)
			}
		})
	}
}

func checkStartupWireForm(t *testing.T, r *http.Request, want string) {
	t.Helper()
	body, err := io.ReadAll(r.Body)
	if err != nil || string(body) != want || r.Header.Get("X-CSRF-XSID") == "" {
		t.Error("unexpected authenticated startup CGI form")
	}
}

func startupFixtureText(version string) string {
	const header = "SYSTEM CONFIG FILE ::= BEGIN\n! Model: GS308T\n! Firmware Version: 1.0.5.12 [fixture]\n" +
		"! Loader Version: 1.0.0.1 [fixture]\n! MAC Address: 02:00:00:00:00:08\n! Serial Number: FixtureSwitch\n!\n"
	const vlanConfig = "vlan 120\n name \"Bench LAN\"\n!\nvlan 121\n name \"Tagged Test\"\n!\n" +
		"interface g1\n switchport hybrid pvid 120\n switchport hybrid allowed vlan add 120 untagged\n" +
		" switchport hybrid allowed vlan remove 1\n!\ninterface g2\n switchport hybrid allowed vlan add 120-121 tagged\n!\n"
	const defaultPorts = "interface g3\n!\ninterface g4\n!\ninterface g5\n!\ninterface g6\n!\ninterface g7\n!\ninterface g8\n!\n"
	switch version {
	case "stale":
		return header + "ip dhcp\n!\n" + strings.Replace(vlanConfig, `"Bench LAN"`, `"Previous name"`, 1) + defaultPorts + "\n"
	case "pvid":
		return header + "ip dhcp\n!\n" + strings.Replace(vlanConfig, "pvid 120", "pvid 1", 1) + defaultPorts + "\n"
	case "tagging":
		return header + "ip dhcp\n!\n" + strings.Replace(vlanConfig, "120-121 tagged", "120-121 untagged", 1) + defaultPorts + "\n"
	case "malformed":
		return header + "vlan 120\n name \"truncated"
	case "empty-body":
		return header + "\n"
	case "incomplete":
		return header + vlanConfig + "\n"
	case "foreign":
		return strings.Replace(header, "FixtureSwitch", "OtherSwitch", 1) + vlanConfig + "\n"
	case "unsupported":
		return header + "interface g1\n switchport mode trunk\n!\n\n"
	case "unsupported-port-command":
		return header + vlanConfig + "interface g3\n unqualified-port-setting 1\n!\n\n"
	case "dhcp":
		return header + "ip dhcp\n!\ninterface g1\n switchport mode trunk\n!\n\n"
	default:
		return header + "ip dhcp\n!\n" + vlanConfig + defaultPorts + "\n"
	}
}

func TestGS308TNativeBackup(t *testing.T) {
	for _, tc := range []struct {
		name         string
		exportText   string
		verifiedOnly bool
		wantErr      bool
	}{
		{name: "verified-only valid startup export", exportText: startupFixtureText("valid"), verifiedOnly: true},
		{name: "default mode valid startup export", exportText: startupFixtureText("valid"), verifiedOnly: false},
		{name: "rejects foreign chassis header", exportText: startupFixtureText("foreign"), verifiedOnly: true, wantErr: true},
		{name: "rejects malformed file", exportText: startupFixtureText("malformed"), verifiedOnly: true, wantErr: true},
		{name: "rejects empty body", exportText: startupFixtureText("empty-body"), verifiedOnly: true, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key, err := rsa.GenerateKey(rand.Reader, 1024)
			if err != nil {
				t.Fatal(err)
			}
			session := base64.StdEncoding.EncodeToString([]byte("0123456789abcdefghijklmnopqrstuv10001" + key.N.Text(16)))
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path + " " + r.URL.Query().Get("cmd") {
				case "GET /cgi/get.cgi home_login":
					fmt.Fprint(w, `{"data":{"model":"GS308T","title":"NETGEAR GS308T"}}`)
				case "POST /cgi/set.cgi home_loginAuth":
					fmt.Fprint(w, `{"authId":42}`)
				case "POST /cgi/set.cgi home_loginStatus":
					fmt.Fprintf(w, `{"data":{"status":"ok","firstLogin":false,"sess":%q}}`, session)
				case "GET /cgi/get.cgi home_home":
					fmt.Fprint(w, `{"data":{"model":"GS308T","sysSN":"FixtureSwitch","xsrf":"fixture-token","ports":[`)
					for _, prefix := range []string{"g", "l"} {
						for i := 1; i <= 8; i++ {
							fmt.Fprintf(w, `{"port":"%s%d"},`, prefix, i)
						}
					}
					fmt.Fprint(w, `{"port":"All"}]}}`)
				case "GET /cgi/get.cgi sys_info":
					fmt.Fprint(w, `{"data":{"txtVerModelName":"GS308T","txtSwVer":"1.0.5.12","txtBootVer":"1.0.0.1","sysSN":"FixtureSwitch","macAddr":"02:00:00:00:00:08"}}`)
				case "POST /cgi/set.cgi file_http_export":
					checkStartupWireForm(t, r, `{"_ds=1&fileType=1&xsrf=fixture-token&_de=1":{}}`)
					fmt.Fprint(w, `{"status":"ok","filename":"../tmp/startup-config.cfg"}`)
				case "GET /tmp/startup-config.cfg ":
					fmt.Fprint(w, tc.exportText)
				case "GET /cgi/get.cgi home_logout":
					fmt.Fprint(w, `{"status":"ok"}`)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()

			ctx := t.Context()
			if tc.verifiedOnly {
				ctx = webmgmt.WithVerifiedOnly(ctx)
			}
			conn, err := Connect(ctx, server.URL, true, func(bool) (string, string, error) {
				return "", "fixture-password", nil
			})
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if conn.Backup == nil {
				t.Fatal("GS308T Backup service not bound")
			}
			got, err := conn.Backup.NativeBackup(ctx)
			if tc.wantErr {
				if err == nil || len(got) != 0 {
					t.Fatalf("NativeBackup = %d bytes, %v; want error", len(got), err)
				}
				return
			}
			if err != nil {
				t.Fatalf("NativeBackup failed: %v", err)
			}
			if string(got) != tc.exportText {
				t.Fatalf("NativeBackup bytes mismatch: got %d bytes, want %d", len(got), len(tc.exportText))
			}
		})
	}
}
