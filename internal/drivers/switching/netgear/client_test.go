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

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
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
	var reorderPorts, expired, mstp, failHome atomic.Bool
	var logins, logouts atomic.Int32
	var vlanStatusReads, vlanInterfaceReads, protectedReads atomic.Int32
	var portStatusReads atomic.Int32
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
			if err != nil || string(decoded) != sessionID() {
				t.Error("missing authenticated session")
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if cmd == "home_logout" {
				body, _ := io.ReadAll(r.Body)
				const want = `{"_ds=1&empty=1&xsrf=fixture-logout-token&_de=1":{}}`
				if r.Method != http.MethodPost || string(body) != want {
					t.Error("logout did not submit the stock form")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				logouts.Add(1)
				io.WriteString(w, `{"status":"ok"}`)
				return
			}
			if r.Method != http.MethodGet {
				t.Error("unexpected authenticated write")
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			switch cmd {
			case "sys_info":
				fmt.Fprintf(w, `{"data":{"txtVerModelName":"GS308T","txtSwVer":"1.0.5.12","txtBootVer":"1.0.0.%d"}}`, logins.Load()+1)
			case "home_home":
				if failHome.Swap(false) {
					http.Error(w, "temporary read failure", http.StatusServiceUnavailable)
					return
				}
				io.WriteString(w, `{"data":{"model":"GS308T","sysSN":"fixture-switch","xsrf":"fixture-logout-token","ports":[`)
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
				portStatusReads.Add(1)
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
			case "port_protect":
				protectedReads.Add(1)
				io.WriteString(w, `{"data":{"ports":[{"state":0},{"state":1},{"state":0},{"state":0},{"state":0},{"state":0},{"state":0},{"state":0}]}}`)
			case "lldp_neighbor":
				io.WriteString(w, `{"data":{"neighbors":[{"chassisId":"02:11:22:33:44:55","localPort":7,"sysName":"lab-peer","portID":"g7"}]}}`)
			case "lldp_local":
				io.WriteString(w, `{"data":{"chassisType":"MAC Address","chassisId":"02:00:00:00:00:01","sysName":"fixture-switch","sysDescp":"NETGEAR GS308T","supportCap":[{"cap":"Bridge"}],"ports":[]}}`)
			case "stp_conf":
				if mstp.Load() {
					io.WriteString(w, `{"data":{"state":true,"operMode":"mstp","name":"lab","revision":0}}`)
				} else {
					io.WriteString(w, `{"data":{"state":true,"operMode":"rstp","maxAge":12,"fwdDelay":11,"holdTime":6}}`)
				}
			case "stp_cst":
				io.WriteString(w, `{"data":{"pri":32768,"helloTime":2,"maxAge":20,"fwdDelay":15}}`)
			case "stp_mst":
				io.WriteString(w, `{"data":{"mstis":[{"msti":0,"pri":32768,"vlans":"1, 20"},{"msti":4,"pri":4096,"vlans":"41-42"}]}}`)
			case "mcast_igsGlobal":
				io.WriteString(w, `{"data":{"igsState":1,"vlaidIgmpState":0}}`)
			case "mcast_igsTb":
				io.WriteString(w, `{"data":{"status":[{"addr":"01:00:5e:00:00:42","vlanId":42,"type":"Dynamic","desc":"IGMP Snooping","intf":"g1 - g2, l2"}]}}`)
			case "mcast_igsIntf":
				io.WriteString(w, `{"data":{"ports":[`)
				for i := range 16 {
					if i != 0 {
						io.WriteString(w, ",")
					}
					fastLeave := 0
					if i == 2 || i == 8 {
						fastLeave = 1
					}
					fmt.Fprintf(w, `{"admin":1,"hostTime":260,"maxResp":10,"mrtTime":0,"fastLv":%d}`, fastLeave)
				}
				io.WriteString(w, `]}}`)
			case "loop_protect":
				io.WriteString(w, `{"data":{"admin":1,"txInterval":2,"rxPdu":3,"disableTimer":600,"ports":[`)
				for i := range 16 {
					if i != 0 {
						io.WriteString(w, ",")
					}
					status, count := 1, 0
					if i == 2 {
						status, count = 2, 1
					}
					fmt.Fprintf(w, `{"state":1,"loop":%d,"loopCnt":%d,"lastTime":0,"act":2,"status":%d}`, count, count, status)
				}
				io.WriteString(w, `]}}`)
			case "lag_cfg":
				io.WriteString(w, `{"data":{"algos":[0,1,2,3],"ports":[`)
				for i := 8; i >= 1; i-- {
					if i != 8 {
						io.WriteString(w, ",")
					}
					admin, mode, up, active := 0, 0, 0, ""
					name, description := "", ""
					if i == 2 {
						admin, mode, up, active = 1, 1, 1, "g2"
						name, description = "labtrunk", "Lab backup"
					}
					fmt.Fprintf(w, `{"id":"l%d","name":%q,"descp":%q,"admin":%d,"lagType":%d,"lagState":%d,"actPort":%q}`, i, name, description, admin, mode, up, active)
				}
				io.WriteString(w, `]}}`)
			case "lag_mbr":
				index := r.URL.Query().Get("lagId")
				fmt.Fprintf(w, `{"data":{"selLag":%s,"ports":[`, index)
				for i := range 8 {
					if i != 0 {
						io.WriteString(w, ",")
					}
					state := 0
					if index == "1" && (i == 1 || i == 2) {
						state = 1
					}
					fmt.Fprintf(w, `{"state":%d}`, state)
				}
				io.WriteString(w, `]}}`)
			case "mac_tbl":
				io.WriteString(w, `{"data":{"totalNum":2,"macs":[{"mac":"02:00:00:00:00:02","port":0,"status":0,"vid":42},{"mac":"02:00:00:00:00:01","port":-1,"status":2,"vid":1}]}}`)
			case "vlan_conf", "vlan_status":
				if cmd == "vlan_status" {
					vlanStatusReads.Add(1)
				}
				io.WriteString(w, `{"data":{"vlans":[{"vlan":1,"name":"Default","mbrs":"g1 - g8, l1 - l8"},{"vlan":42,"name":"Lab","mbrs":"g1"}]}}`)
			case "vlan_intf":
				vlanInterfaceReads.Add(1)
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
		connection.Identity().Boot != "1.0.0.2" || connection.VLANEdit == nil || connection.PortEdit == nil {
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
	t.Run("native logical descriptions", func(t *testing.T) {
		if connection.InterfaceDescRead == nil {
			t.Fatal("native logical descriptions unavailable")
		}
		rows, err := connection.InterfaceDescRead.InterfaceDescriptions(ctx)
		if err != nil || len(rows) != 16 {
			t.Fatalf("description inventory: %+v, %v", rows, err)
		}
		if row := rows[9]; row.Port != "l2" || row.Description == nil || *row.Description != "Lab backup" ||
			row.LinkUp == nil || !*row.LinkUp {
			t.Fatalf("native LAG description row: %+v", row)
		}
	})
	t.Run("operation shares physical status and descriptions", func(t *testing.T) {
		before := portStatusReads.Load()
		op := readsnapshot.Scope(ctx)
		status, err := connection.Status.PortStatus(op)
		if err != nil || len(status) != 8 || status[3].Description == nil {
			t.Fatalf("physical status: %+v, %v", status, err)
		}
		*status[3].Description = "caller-owned"
		rows, err := connection.InterfaceDescRead.InterfaceDescriptions(op)
		if err != nil || len(rows) != 16 || rows[3].Description == nil || *rows[3].Description != "Lab Downlink" {
			t.Fatalf("description inventory: %+v, %v", rows, err)
		}
		if got := portStatusReads.Load() - before; got != 1 {
			t.Fatalf("port_port requests = %d, want 1", got)
		}
	})
	neighbors, err := connection.LLDP.LLDPNeighbors(ctx)
	if err != nil || len(neighbors) != 1 || neighbors[0].LocalPort != "g8" || neighbors[0].RemotePort != "g7" {
		t.Fatalf("unexpected LLDP neighbors: %+v, %v", neighbors, err)
	}
	t.Run("local LLDP identity", func(t *testing.T) {
		if connection.LLDPLocal == nil {
			t.Fatal("local LLDP identity unavailable")
		}
		local, err := connection.LLDPLocal.LLDPLocal(ctx)
		if err != nil || local.ChassisID != "02:00:00:00:00:01" || local.SystemName != "fixture-switch" ||
			strings.Join(local.SupportedCapabilities, ",") != "Bridge" || len(local.EnabledCapabilities) != 0 {
			t.Fatalf("unexpected local LLDP identity: %+v, %v", local, err)
		}
	})
	t.Run("configured spanning tree", func(t *testing.T) {
		if connection.RSTPConfigRead == nil {
			t.Fatal("configured spanning tree unavailable")
		}
		cfg, err := connection.RSTPConfigRead.RSTPConfig(ctx)
		if err != nil || !cfg.Enabled || cfg.Protocol != "rstp" || cfg.Priority != 32768 || cfg.MaxAgeSeconds != 20 ||
			cfg.ForwardDelaySeconds != 15 || cfg.HelloTimeSeconds != 2 || cfg.TransmitHoldCount != 6 {
			t.Fatalf("unexpected configured spanning tree: %+v, %v", cfg, err)
		}
	})
	t.Run("MST region and configured instances", func(t *testing.T) {
		if connection.MSTPRead == nil {
			t.Fatal("MST region and instance configuration unavailable")
		}
		cfg, err := connection.MSTPRead.MSTP(ctx)
		if err != nil || cfg.Protocol != "rstp" || cfg.Region != nil || cfg.Instances == nil || len(cfg.Instances) != 0 {
			t.Fatalf("unexpected MST data in RSTP mode: %+v, %v", cfg, err)
		}
		mstp.Store(true)
		defer mstp.Store(false)
		cfg, err = connection.MSTPRead.MSTP(ctx)
		if err != nil || !cfg.Enabled || cfg.Protocol != "mstp" || cfg.Region == nil || cfg.Region.Name != "lab" ||
			cfg.Region.Revision != 0 || len(cfg.Instances) != 1 || cfg.Instances[0].ID != 4 ||
			cfg.Instances[0].Priority != 4096 || fmt.Sprint(cfg.Instances[0].VLANs) != "[41 42]" {
			t.Fatalf("unexpected MST data: %+v, %v", cfg, err)
		}
	})
	t.Run("configured and active link aggregation membership", func(t *testing.T) {
		if connection.LAG == nil {
			t.Fatal("live LAG membership unavailable")
		}
		groups, err := connection.LAG.LinkAggregation(ctx)
		if err != nil || len(groups) != 1 || groups[0].ID != "l2" || groups[0].Name != "labtrunk" || groups[0].Mode != "lacp" ||
			strings.Join(groups[0].Members, ",") != "g2,g3" || strings.Join(groups[0].ActiveMembers, ",") != "g2" {
			t.Fatalf("unexpected LAG membership: %+v, %v", groups, err)
		}
	})
	t.Run("multicast group membership", func(t *testing.T) {
		if connection.IGMPGroupsRead == nil {
			t.Fatal("IGMP group membership unavailable")
		}
		groups, err := connection.IGMPGroupsRead.IGMPGroups(ctx)
		if err != nil || len(groups) != 3 || groups[0] != (switches.MulticastGroup{
			Address: "01:00:5e:00:00:42", VLAN: 42, Port: "g1",
		}) || groups[1].Port != "g2" || groups[2].Port != "l2" {
			t.Fatalf("unexpected IGMP groups: %+v, %v", groups, err)
		}
		status, err := connection.IGMP.IGMPSnooping(ctx)
		if err != nil || !status.Enabled || status.GroupsUnavailable || len(status.Groups) != 3 {
			t.Fatalf("unexpected IGMP diagnostic: %+v, %v", status, err)
		}
	})
	t.Run("physical IGMP fast leave", func(t *testing.T) {
		if connection.IGMPFastLeaveRead == nil {
			t.Fatal("IGMP fast leave unavailable")
		}
		ports, err := connection.IGMPFastLeaveRead.IGMPFastLeave(ctx)
		if err != nil || len(ports) != 8 || ports[0].Enabled ||
			ports[2] != (switches.MulticastFastLeave{Port: "g3", Enabled: true}) {
			t.Fatalf("unexpected IGMP fast leave: %+v, %v", ports, err)
		}
	})
	t.Run("loop detection configuration and port status", func(t *testing.T) {
		if connection.LoopConfigRead == nil || connection.LoopPortsRead == nil {
			t.Fatal("typed loop detection unavailable")
		}
		cfg, err := connection.LoopConfigRead.LoopDetectionConfig(ctx)
		if err != nil || !cfg.Enabled {
			t.Fatalf("unexpected loop detection: %+v, %v", cfg, err)
		}
		ports, err := connection.LoopPortsRead.LoopDetectionPorts(ctx)
		if err != nil || len(ports) != 8 || ports[0].Status != "Enabled" ||
			ports[2] != (switches.LoopDetectionPortStatus{Port: "g3", Status: "D-disabled"}) {
			t.Fatalf("unexpected loop detection ports: %+v, %v", ports, err)
		}
	})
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
	t.Run("operation shares validated VLAN and PVID views", func(t *testing.T) {
		before := [3]int32{vlanStatusReads.Load(), vlanInterfaceReads.Load(), protectedReads.Load()}
		op := readsnapshot.Scope(ctx)
		vlans, err := connection.VLAN.VLANs(op)
		if err != nil || len(vlans) != 2 || len(vlans[1].Tagged) != 1 {
			t.Fatalf("VLANs: %+v, %v", vlans, err)
		}
		vlans[1].Tagged[0] = "caller-owned"
		if got := protectedReads.Load() - before[2]; got != 0 {
			t.Fatalf("VLAN-only view fetched protected ports %d times", got)
		}
		ports, err := connection.PortVLAN.PortVLANs(op)
		if err != nil || len(ports) != 16 || ports[0].PVID != 1 || ports[1].Isolated == nil || !*ports[1].Isolated {
			t.Fatalf("port VLANs: %+v, %v", ports, err)
		}
		if got := [3]int32{vlanStatusReads.Load() - before[0], vlanInterfaceReads.Load() - before[1], protectedReads.Load() - before[2]}; got != [3]int32{1, 1, 1} {
			t.Fatalf("vlan_status, vlan_intf, port_protect requests = %v, want [1 1 1]", got)
		}
		reorderPorts.Store(true)
		defer reorderPorts.Store(false)
		vlans, err = connection.VLAN.VLANs(op)
		if err != nil || len(vlans) != 2 || strings.Join(vlans[1].Tagged, ",") != "g1" {
			t.Fatalf("caller modified the shared VLAN view: %+v, %v", vlans, err)
		}
		for name, fresh := range map[string]context.Context{"new operation": readsnapshot.Scope(ctx), "bypass": readsnapshot.Bypass(op)} {
			if vlans, err := connection.VLAN.VLANs(fresh); err == nil || vlans != nil {
				t.Errorf("%s accepted inconsistent native membership: %+v, %v", name, vlans, err)
			}
		}
	})
	vlans, err := connection.VLAN.VLANs(ctx)
	if err != nil || len(vlans) != 2 || vlans[1].ID != 42 ||
		strings.Join(vlans[1].Tagged, ",") != "g1" || len(vlans[0].Untagged) != 16 {
		t.Fatalf("unexpected VLAN membership: %+v, %v", vlans, err)
	}
	pvids, err := connection.PortVLAN.PortVLANs(ctx)
	if err != nil || len(pvids) != 16 || pvids[0].Admission != "All" || pvids[15].Port != "l8" {
		t.Fatalf("unexpected port VLANs: %+v, %v", pvids, err)
	}
	if pvids[0].Isolated == nil || *pvids[0].Isolated || pvids[1].Isolated == nil || !*pvids[1].Isolated ||
		pvids[8].Isolated != nil || connection.PortIsolationWrite {
		t.Fatalf("unexpected protected port read: %+v", pvids)
	}
	_, err = connection.InterfaceWrite.Mutate(ctx, switches.Mutation{
		Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "g2", Isolated: new(false)},
	}, true)
	if !errors.Is(err, switches.ErrUnsupported) {
		t.Fatalf("isolation write = %v, want unsupported", err)
	}
	// The hook must update the transport used by the readers that were
	// already bound to this connection.
	oldSession := readsnapshot.Scope(ctx)
	if _, err := connection.VLAN.VLANs(oldSession); err != nil {
		t.Fatal(err)
	}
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
	if _, err := connection.Status.PortStatus(ctx); err != nil || logins.Load() != 2 || connection.Identity().Boot != "1.0.0.3" {
		t.Fatalf("read through renewed session: %v, logins=%d, boot=%q", err, logins.Load(), connection.Identity().Boot)
	}
	reorderPorts.Store(true)
	if vlans, err := connection.VLAN.VLANs(oldSession); err == nil || vlans != nil {
		t.Fatalf("renewal retained VLANs from the prior session: %+v, %v", vlans, err)
	}
	if vlans, err := connection.VLAN.VLANs(ctx); err == nil || vlans != nil {
		t.Fatalf("accepted positional VLAN rows that disagree with named membership: %v", err)
	}
	if pvids, err := connection.PortVLAN.PortVLANs(ctx); err == nil || pvids != nil {
		t.Fatalf("accepted positional PVID rows that disagree with named membership: %v", err)
	}
	connection.Close()
	connection.Close()
	if logouts.Load() != 1 {
		t.Fatalf("native logout count = %d, want one for the current session", logouts.Load())
	}
	failHome.Store(true)
	if _, err := Connect(ctx, server.URL, true, func(bool) (string, string, error) {
		return "", password, nil
	}); err == nil {
		t.Fatal("connection succeeded after port inventory read failed")
	}
	if logouts.Load() != 2 {
		t.Fatalf("native logout count = %d, want cleanup for the partially opened session", logouts.Load())
	}
}
