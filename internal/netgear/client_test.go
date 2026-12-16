package netgear

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cavanaug/switchctl/internal/switches"
)

func TestLoginRequiresExplicitFirstLoginStatus(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	session := base64.StdEncoding.EncodeToString(append(bytes.Repeat([]byte("a"), 32), []byte("10001"+key.N.Text(16))...))
	for _, fragment := range []string{"", `,"firstLogin":null`} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Query().Get("cmd") {
			case "home_login":
				io.WriteString(w, `{"data":{"model":"GS308T","title":"NETGEAR GS308T"}}`)
			case "home_loginAuth":
				io.WriteString(w, `{"authId":42}`)
			case "home_loginStatus":
				fmt.Fprintf(w, `{"data":{"status":"ok","sess":%q%s}}`, session, fragment)
			default:
				t.Error("started authenticated reads without an explicit first-login status")
				http.NotFound(w, r)
			}
		}))
		_, err := Connect(context.Background(), server.URL, true, func(bool) (string, string, error) {
			return "", "fixture", nil
		})
		server.Close()
		if err == nil || !strings.Contains(err.Error(), "first-login status") {
			t.Errorf("expected an incomplete login error, got %v", err)
		}
	}
}

func TestUnrecognizedLoginMetadataDoesNotRequestCredentials(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Query().Get("cmd") != "home_login" {
			t.Error("unsupported device was sent a login")
		}
		io.WriteString(w, `{"data":{"model":"Unqualified","title":"NETGEAR Unqualified"}}`)
	}))
	defer server.Close()
	_, err := Connect(context.Background(), server.URL, true, func(bool) (string, string, error) {
		t.Error("unsupported device requested credentials")
		return "", "", nil
	})
	if !errors.Is(err, switches.ErrNoMatch) {
		t.Fatalf("unexpected result for unqualified device: %v", err)
	}
}

func TestGS308TPasswordOnlyAndAuthenticatedReads(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	const password = "demo&+#"
	var reorderPorts, expired atomic.Bool
	var logins atomic.Int32
	sessionID := func() string { return fmt.Sprintf("%032d", logins.Load()) }
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query, digest, present := strings.Cut(r.URL.RawQuery, "&bj4=")
		hash := md5.Sum([]byte(query))
		if !present || digest != hex.EncodeToString(hash[:]) {
			t.Error("request did not use the stock web query")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch cmd := r.URL.Query().Get("cmd"); cmd {
		case "home_login":
			io.WriteString(w, `{"data":{"model":"GS308T","title":"NETGEAR GS308T"}}`)
		case "home_loginAuth", "home_loginStatus":
			raw, readErr := io.ReadAll(r.Body)
			var payload map[string]map[string]string
			if readErr != nil || !strings.HasPrefix(string(raw), `{"_ds=1&`) ||
				json.Unmarshal(raw, &payload) != nil || len(payload) != 1 {
				t.Error("invalid login JSON shape")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			for form := range payload {
				fields, err := url.ParseQuery(form)
				if err != nil || fields.Get("xsrf") != "undefined" {
					t.Error("invalid stock login fields")
				}
				if cmd == "home_loginAuth" {
					logins.Add(1)
					encoded := fields.Get("pwd")
					if len(encoded) != 320 || encoded[6] != '#' || encoded[13] != '+' ||
						encoded[122] != '0' || encoded[288] != '7' || fields.Get("password") != password {
						t.Error("login did not submit the native password representation")
					}
					io.WriteString(w, `{"authId":42,"status":"ok"}`)
				} else {
					if fields.Get("authId") != "42" {
						t.Error("login status did not use the issued ID")
					}
					session := base64.StdEncoding.EncodeToString([]byte(sessionID() + "10001" + key.N.Text(16) + "\x00"))
					fmt.Fprintf(w, `{"data":{"status":"ok","firstLogin":false,"sess":%q}}`, session)
				}
			}
		default:
			token, err := base64.StdEncoding.DecodeString(r.Header.Get("X-CSRF-XSID"))
			if err != nil {
				t.Error("invalid native session envelope")
			}
			decoded, err := rsa.DecryptPKCS1v15(nil, key, token)
			if err != nil || string(decoded) != sessionID() || r.Method != http.MethodGet {
				t.Error("missing authenticated read")
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			switch cmd {
			case "sys_info":
				io.WriteString(w, `{"data":{"txtVerModelName":"GS308T","txtSwVer":"1.0.5.12","txtBootVer":"1.0.0.1"}}`)
			case "home_home":
				io.WriteString(w, `{"data":{"model":"GS308T","sysSN":"fixture-switch","ports":[`)
				for i := 0; i < 16; i++ {
					if i != 0 {
						io.WriteString(w, ",")
					}
					label := fmt.Sprintf("g%d", i+1)
					if i >= 8 {
						label = fmt.Sprintf("l%d", i-7)
					}
					fmt.Fprintf(w, `{"port":%q}`, label)
				}
				io.WriteString(w, `,{"port":"All"}]}}`)
			case "port_port":
				if expired.Load() && logins.Load() == 1 {
					io.WriteString(w, `{"logout":true}`)
					return
				}
				io.WriteString(w, `{"data":{"ports":[`)
				for i := 1; i <= 8; i++ {
					if i != 1 {
						io.WriteString(w, ",")
					}
					link := 1
					if i == 1 {
						link = 0
					}
					fmt.Fprintf(w, `{"ifindex":%d,"admin":1,"link":%d,"speed":"Auto","flowCtrl":0,"duplex":2`, i, link)
					switch i {
					case 3:
						io.WriteString(w, `,"phyStats":"1000 Mbps Full Duplex"`)
					case 4:
						io.WriteString(w, `,"phyStats":"100 Mbps Full Duplex","descp":"Lab Downlink"`)
					case 8:
						io.WriteString(w, `,"phyStats":"1000 Mbps Full Duplex","descp":"Management UPLINK"`)
					}
					io.WriteString(w, "}")
				}
				io.WriteString(w, `]}}`)
			case "lldp_neighbor":
				io.WriteString(w, `{"data":{"neighbors":[{"chassisId":"02:11:22:33:44:55","localPort":7,"sysName":"lab-peer","portID":"g7"}]}}`)
			case "mac_tbl":
				io.WriteString(w, `{"data":{"totalNum":2,"macs":[{"mac":"02:00:00:00:00:02","port":0,"status":0,"vid":42},{"mac":"02:00:00:00:00:01","port":-1,"status":2,"vid":1}]}}`)
			case "vlan_conf", "vlan_status":
				io.WriteString(w, `{"data":{"vlans":[{"vlan":1,"name":"Default","mbrs":"g1 - g8, l1 - l8"},{"vlan":42,"name":"Lab","mbrs":"g1"}]}}`)
			case "vlan_intf":
				io.WriteString(w, `{"data":{"ports":[`)
				taggedIndex := 0
				if reorderPorts.Load() {
					taggedIndex = 1
				}
				for i := range 16 {
					if i != 0 {
						io.WriteString(w, ",")
					}
					tagged := ""
					if i == taggedIndex {
						tagged = "42"
					}
					fmt.Fprintf(w, `{"pvid":1,"af":0,"tagMbrStr":%q,"untagMbrStr":"1"}`, tagged)
				}
				io.WriteString(w, `]}}`)
			default:
				t.Errorf("unexpected command %s", cmd)
				http.NotFound(w, r)
			}
		}
	}))
	defer server.Close()
	ctx := context.Background()
	prompts := 0
	connection, err := Connect(ctx, server.URL, true, func(usernameRequired bool) (string, string, error) {
		prompts++
		if usernameRequired {
			t.Fatal("password-only profile requested a username")
		}
		return "", password, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	if prompts != 1 || connection.Identity().Model != "GS308T" || connection.Identity().Firmware != "1.0.5.12" ||
		connection.VLANEdit == nil || connection.PortEdit == nil {
		t.Fatal("unexpected GS308T profile")
	}
	ports, err := connection.Status.PortStatus(ctx)
	if err != nil || len(ports) != 8 || ports[7].Port != "g8" {
		t.Fatalf("unexpected interface status: %+v, %v", ports, err)
	}
	for i, want := range []string{"Link Down", "Link Up (speed not reported)", "1000 Mbps Full Duplex", "100 Mbps Full Duplex"} {
		if port := ports[i]; port.Speed != "Auto" || port.Negotiated != want {
			t.Errorf("%s: configured speed %q, negotiated %q; want Auto and %q", port.Port, port.Speed, port.Negotiated, want)
		}
	}
	for i, want := range map[int]string{3: "Lab Downlink", 7: "Management UPLINK"} {
		if port := ports[i]; port.Description == nil || *port.Description != want {
			t.Errorf("%s: missing port description %q", port.Port, want)
		}
	}
	neighbors, err := connection.LLDP.LLDPNeighbors(ctx)
	if err != nil || len(neighbors) != 1 || neighbors[0].LocalPort != "g8" || neighbors[0].RemotePort != "g7" {
		t.Fatalf("unexpected LLDP neighbors: %+v, %v", neighbors, err)
	}
	if connection.MAC == nil {
		t.Fatal("qualified GS308T web profile has no MAC table")
	}
	macs, err := connection.MAC.MACTable(ctx)
	if err != nil || len(macs) != 2 || macs[0].Port != "g1" || macs[0].Type != "Learned" ||
		macs[1].Port != "CPU" || macs[1].Type != "Management" {
		t.Fatalf("unexpected MAC table: %+v, %v", macs, err)
	}
	if connection.VLAN == nil || connection.PortVLAN == nil {
		t.Fatal("VLAN read services missing")
	}
	vlans, err := connection.VLAN.VLANs(ctx)
	if err != nil || len(vlans) != 2 || vlans[1].ID != 42 ||
		strings.Join(vlans[1].Tagged, ",") != "g1" || len(vlans[0].Untagged) != 16 {
		t.Fatalf("unexpected VLAN membership: %+v, %v", vlans, err)
	}
	pvids, err := connection.PortVLAN.PortVLANs(ctx)
	if err != nil || len(pvids) != 16 || pvids[0].Admission != "All" || pvids[15].Port != "l8" {
		t.Fatalf("unexpected port VLANs: %+v, %v", pvids, err)
	}
	// The hook must update the transport used by the readers that were
	// already bound to this connection.
	expired.Store(true)
	if _, err := connection.Status.PortStatus(ctx); !errors.Is(err, switches.ErrSessionExpired) {
		t.Fatalf("expired session was not identified: %v", err)
	}
	renewal, ok := connection.Session.(switches.SessionRenewal)
	if !ok {
		t.Fatal("GS308T cannot renew its session")
	}
	if err := renewal.RenewSession(ctx, func(bool) (string, string, error) {
		return "", password, nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := connection.Status.PortStatus(ctx); err != nil || logins.Load() != 2 {
		t.Fatalf("read through renewed session: %v, logins=%d", err, logins.Load())
	}
	reorderPorts.Store(true)
	if vlans, err := connection.VLAN.VLANs(ctx); err == nil || vlans != nil {
		t.Fatalf("accepted positional VLAN rows that disagree with named membership: %v", err)
	}
	if pvids, err := connection.PortVLAN.PortVLANs(ctx); err == nil || pvids != nil {
		t.Fatalf("accepted positional PVID rows that disagree with named membership: %v", err)
	}
}
