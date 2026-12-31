package netgear

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync"
	"testing"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestGS308TVLANCreateWithMembershipAndDelete(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	key, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	session := base64.StdEncoding.EncodeToString([]byte("0123456789abcdefghijklmnopqrstuv10001" + key.N.Text(16)))
	var mu sync.Mutex
	var name string
	var tagged, failMembership bool
	var raiseCarrier, carrierRead, carrierUp bool
	var posts []string
	var g7Description string
	g7Admin, g7Admission := 1, 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		command := r.URL.Query().Get("cmd")
		if r.Method == http.MethodPost && command != "home_loginAuth" && command != "home_loginStatus" {
			if command != "home_logout" {
				posts = append(posts, command)
			}
			var payload map[string]json.RawMessage
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || len(payload) != 1 {
				t.Error("invalid write form")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			for encoded := range payload {
				form, _ := url.ParseQuery(encoded)
				wantToken := "fixture-token"
				if command == "vlan_membership" || command == "port_port" {
					wantToken = "fixture-rotated"
				}
				if form.Get("xsrf") != wantToken {
					t.Errorf("%s did not use the current form token", command)
				}
				switch command {
				case "home_logout":
					if form.Get("empty") != "1" {
						t.Error("logout did not use the stock empty form")
					}
				case "vlan_confAdd":
					if form.Get("vlan") != "120" {
						t.Error("unexpected VLAN ID")
					}
					name = form.Get("name")
				case "vlan_membership":
					if form.Get("vlan") != "120" || form.Get("vlan_6") != "2" || form.Get("vlanLag_15") != "0" {
						t.Error("unexpected membership configuration")
					}
					tagged = true
				case "vlan_confDel":
					if form.Get("selEntry") != "120" || form.Get("name") != name {
						t.Error("wrong VLAN selected for deletion")
					}
					name, tagged = "", false
				case "vlan_intf":
					if form.Get("selEntry") != "6" || form.Get("pvid") != "1" || form.Get("af") != "1" ||
						form.Get("if") != "1" || form.Get("ppri") != "3" || form.Get("mbrStr") != "1" ||
						form.Get("tagMbrNone") != "1" {
						t.Error("unexpected VLAN interface form")
					}
					g7Admission = 1
				case "port_port":
					if form.Get("selEntry") != "6" || form.Get("admin") != "0" || form.Get("descp") != "Bench" ||
						form.Get("autoNego") != "1" || form.Get("speed") != "Auto" || form.Get("duplex") != "2" ||
						form.Get("trap") != "1" || form.Get("flowCtrl") != "0" || form.Get("maxFrm") != "" {
						t.Error("unexpected physical interface form")
					}
					g7Admin, g7Description = 0, form.Get("descp")
				default:
					t.Errorf("unexpected write command %q", command)
				}
			}
			io.WriteString(w, `{"status":"ok","xsrf":"fixture-rotated"}`)
			return
		}
		switch command {
		case "home_login":
			io.WriteString(w, `{"data":{"model":"GS308T","title":"NETGEAR GS308T"}}`)
		case "home_loginAuth":
			io.WriteString(w, `{"authId":42}`)
		case "home_loginStatus":
			fmt.Fprintf(w, `{"data":{"status":"ok","firstLogin":false,"sess":%q}}`, session)
		case "sys_info":
			io.WriteString(w, `{"data":{"txtVerModelName":"GS308T","txtSwVer":"1.0.5.12","txtBootVer":"1.0.0.1"}}`)
		case "home_home":
			io.WriteString(w, `{"data":{"model":"GS308T","sysSN":"vlan-fixture","xsrf":"fixture-token","ports":[
				{"port":"g1"},{"port":"g2"},{"port":"g3"},{"port":"g4"},{"port":"g5"},{"port":"g6"},{"port":"g7"},{"port":"g8"},
				{"port":"l1"},{"port":"l2"},{"port":"l3"},{"port":"l4"},{"port":"l5"},{"port":"l6"},{"port":"l7"},{"port":"l8"},{"port":"All"}]}}`)
		case "vlan_conf":
			io.WriteString(w, `{"data":{"mgmtVid":1,"videoVid":0,"voiceVid":0,"maxlen":32,"maxvlans":64,"vlans":[{"vlan":1,"name":"Default","type":1}`)
			if name != "" {
				fmt.Fprintf(w, `,{"vlan":120,"name":%q,"type":2}`, name)
			}
			io.WriteString(w, `]}}`)
		case "vlan_status":
			if raiseCarrier && carrierRead {
				carrierUp = true
			}
			io.WriteString(w, `{"data":{"vlans":[{"vlan":1,"name":"Default","mbrs":"g1 - g8, l1 - l8"}`)
			if name != "" {
				members := ""
				if tagged {
					members = "g7"
				}
				fmt.Fprintf(w, `,{"vlan":120,"name":%q,"mbrs":%q}`, name, members)
			}
			io.WriteString(w, `]}}`)
		case "vlan_intf":
			io.WriteString(w, `{"data":{"ports":[`)
			for i := range 16 {
				if i > 0 {
					io.WriteString(w, ",")
				}
				membership := ""
				all := "1"
				if i == 6 && tagged {
					membership = "120"
					if !failMembership {
						all = "1,120"
					}
				}
				admission := 0
				if i == 6 {
					admission = g7Admission
				}
				fmt.Fprintf(w, `{"pvid":1,"af":%d,"mbrStr":%q,"tagMbrStr":%q,"untagMbrStr":"1","if":1,"ppri":3,"dynamicMbrStr":"","forbidMbrStr":""}`, admission, all, membership)
			}
			io.WriteString(w, `]}}`)
		case "port_port":
			io.WriteString(w, `{"data":{"ports":[`)
			for i := 1; i <= 8; i++ {
				if i > 1 {
					io.WriteString(w, ",")
				}
				admin, description, link := 1, "", 0
				if i == 7 {
					admin, description = g7Admin, g7Description
					if carrierUp {
						link = 1
					}
				}
				physicalStatus := ""
				if i == 8 {
					link, physicalStatus = 1, "1000 Mbps Full Duplex"
					if g7Admission == 1 {
						// Another port renegotiates during the interface update.
						physicalStatus = "100 Mbps Full Duplex"
					}
				}
				fmt.Fprintf(w, `{"ifindex":%d,"admin":%d,"descp":%q,"link":%d,"autoNego":1,"speed":"Auto","phyStats":%q,"flowCtrl":0,"duplex":2,"trap":1,"maxFrm":1522}`, i, admin, description, link, physicalStatus)
			}
			io.WriteString(w, `]}}`)
			carrierRead = true
		case "lag_mbr":
			index, err := strconv.Atoi(r.URL.Query().Get("lagId"))
			if err != nil || index < 0 || index >= 8 {
				t.Error("invalid LAG membership query")
			}
			fmt.Fprintf(w, `{"data":{"selLag":%d,"ports":[{"state":0},{"state":0},{"state":0},{"state":0},{"state":0},{"state":0},{"state":0},{"state":0}]}}`, index)
		default:
			t.Errorf("unexpected request %q", command)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	ctx := context.Background()
	conn, err := Connect(ctx, server.URL, true, func(bool) (string, string, error) { return "", "fixture", nil })
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if conn.VLANWrite == nil {
		t.Fatal("qualified profile did not bind the VLAN writer")
	}
	deleteManagement := switches.Mutation{Resource: "vlan", Action: "delete", VLAN: &switches.VLANIntent{ID: 1}}
	if _, err := conn.VLANWrite.Mutate(ctx, deleteManagement, true); !errors.Is(err, switches.ErrConflict) || len(posts) != 0 {
		t.Fatalf("management VLAN deletion: error %v, posts %v", err, posts)
	}
	vlanName, members := "Lab", []string{"g7"}
	request := switches.Mutation{Resource: "vlan", Action: "create",
		VLAN: &switches.VLANIntent{ID: 120, Name: &vlanName, Tagged: &members}}
	if result, err := conn.VLANWrite.Mutate(ctx, request, false); err != nil || !result.Changed || len(posts) != 0 {
		t.Fatalf("preview: result %+v, error %v, posts %v", result, err, posts)
	}
	if result, err := conn.VLANWrite.Mutate(ctx, request, true); err != nil || !result.Changed ||
		!tagged || len(posts) != 2 || posts[0] != "vlan_confAdd" || posts[1] != "vlan_membership" {
		t.Fatalf("create and tag: result %+v, error %v, posts %v", result, err, posts)
	}
	request.Action = "delete"
	if result, err := conn.VLANWrite.Mutate(ctx, request, true); err != nil || !result.Changed || result.After != nil || name != "" {
		t.Fatalf("delete: result %+v, error %v, native VLAN %q", result, err, name)
	}
	if conn.InterfaceWrite == nil {
		t.Fatal("qualified profile did not bind the interface writer")
	}
	enabled, description, admission := false, "Bench", "tagged-only"
	portChange := switches.Mutation{Resource: "interface", Action: "update",
		Interface: &switches.InterfaceIntent{Port: "g7", Enabled: &enabled, Description: &description, Admission: &admission}}
	if result, err := conn.InterfaceWrite.Mutate(ctx, portChange, false); err != nil || !result.Changed || len(posts) != 3 {
		t.Fatalf("preview interface: result %+v, error %v, posts %v", result, err, posts)
	}
	result, err := conn.InterfaceWrite.Mutate(ctx, portChange, true)
	after, ok := result.After.(switches.Interface)
	if err != nil || !result.Changed || !ok || after.Enabled == nil || *after.Enabled ||
		after.Description == nil || *after.Description != "Bench" || after.Admission != "tagged-only" ||
		len(posts) != 5 || posts[3] != "vlan_intf" || posts[4] != "port_port" {
		t.Fatalf("apply interface: result %+v, error %v, posts %v", result, err, posts)
	}
	request.Action = "create"
	mu.Lock()
	raiseCarrier, carrierRead = true, false
	mu.Unlock()
	if result, err := conn.VLANWrite.Mutate(ctx, request, true); err != nil || !result.Changed || !tagged || len(posts) != 7 {
		t.Fatalf("VLAN create after carrier change: error %v, posts %v", err, posts)
	}
	request.Action = "delete"
	if _, err := conn.VLANWrite.Mutate(ctx, request, true); err != nil || name != "" || len(posts) != 8 {
		t.Fatalf("delete VLAN with live tagged port: error %v, posts %v", err, posts)
	}
	request.Action = "create"
	mu.Lock()
	failMembership, raiseCarrier, carrierUp = true, false, false
	mu.Unlock()
	op := readsnapshot.Scope(ctx)
	if vlans, err := conn.VLAN.VLANs(op); err != nil || len(vlans) != 1 {
		t.Fatalf("VLANs before ambiguous create: %+v, %v", vlans, err)
	}
	if _, err := conn.VLANWrite.Mutate(op, request, true); !errors.Is(err, switches.ErrApplyUncertain) {
		t.Fatalf("partially applied create: got %v, want uncertain", err)
	}
	if name != "Lab" || !tagged || len(posts) != 10 {
		t.Fatalf("partial create was retried or rolled back: VLAN=%q tagged=%t posts=%v", name, tagged, posts)
	}
	if vlans, err := conn.VLAN.VLANs(op); err != nil || len(vlans) != 2 || vlans[1].ID != 120 || len(vlans[1].Tagged) != 1 {
		t.Fatalf("ambiguous create did not evict the VLAN snapshot: %+v, %v", vlans, err)
	}
}

func TestDeviceWriteLockDoesNotDependOnHOME(t *testing.T) {
	serial := "test-" + t.TempDir()
	t.Setenv("HOME", t.TempDir())
	lock, err := lockDeviceWrite(serial)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Unlock()
	t.Setenv("HOME", t.TempDir())
	other, err := lockDeviceWrite(serial)
	if other != nil {
		other.Unlock()
	}
	if !errors.Is(err, switches.ErrConflict) {
		t.Fatalf("second lock with a different HOME: got %v, want a conflict", err)
	}
}
