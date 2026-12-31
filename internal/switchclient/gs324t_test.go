package switchclient_test

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/drivers/switching/netgearhtml"
	"github.com/cavanaug/lancontrol/internal/switchclient"
)

const gs324tLogin = `<title>NETGEAR GS324T</title>
<form id="login-form" method="POST" action="/base/cheetah_login.html">
<input type="hidden" name="CSRFToken" value="fixture-token">
<input type="PASSWORD" name="pwd">
<input type="hidden" name="err_flag" value="0"><input type="hidden" name="err_msg" value="">
<input type="hidden" name="submt" value=""></form>`

var gs324tFixtureSerial = fmt.Sprintf("FixtureSerial%d", os.Getpid())

func gs324tFixture(t *testing.T, login, firmware, defaultMembers string, extraVLANRows ...string) (switchclient.Config, *atomic.Int32, *atomic.Int32) {
	t.Helper()
	return gs324tFixtureWithWrite(t, login, firmware, defaultMembers, nil, extraVLANRows...)
}

type gs324tWriteFixture struct {
	withMember          atomic.Bool
	writes              atomic.Int32
	management          int
	linkUp              bool
	lateLink            bool
	pvidTarget          bool
	selected            atomic.Bool
	forbidden           bool
	ignore              bool
	failWrite           bool
	native              string
	nativeDone          atomic.Bool
	portDone            atomic.Bool
	lagTarget           bool
	lagUp               bool
	lagDrift            bool
	lagDriftAfterCreate bool
	memberDisabled      atomic.Bool
	memberTagged        bool
}

func gs324tFixtureWithWrite(t *testing.T, login, firmware, defaultMembers string, state *gs324tWriteFixture, extraVLANRows ...string) (switchclient.Config, *atomic.Int32, *atomic.Int32) {
	t.Helper()
	var logins, logouts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" && r.Method == http.MethodGet {
			io.WriteString(w, login)
			return
		}
		if r.URL.Path == "/iss/specific/web_pub_key_data.js" && login == gs324tLogin {
			http.Error(w, "unrelated login route", http.StatusForbidden)
			return
		}
		if r.URL.Path == "/base/cheetah_login.html" && r.Method == http.MethodPost {
			logins.Add(1)
			if r.FormValue("pwd") != "fixture-password" || r.FormValue("CSRFToken") != "fixture-token" {
				io.WriteString(w, gs324tLogin)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "fixture-session", Path: "/"})
			io.WriteString(w, `<title>NETGEAR GS324T</title><iframe name="maincontent"></iframe>`)
			return
		}
		cookie, _ := r.Cookie("SID")
		if cookie == nil || cookie.Value != "fixture-session" {
			http.NotFound(w, r)
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /base/system/management/sysInfo.html":
			boot := "B1.0.0.6"
			if state != nil && state.native == "member-admin" {
				boot = "B1.0.0.5"
			}
			fmt.Fprintf(w, `<table><tr><td aid="1_10_1_left">Serial Number</td><td aid="1_10_1_right">%s</td></tr>
<tr><td>Model Name</td><td>Boot Version</td><td>Software Version</td></tr>
<tr><td>GS324T</td><td>%s</td><td>%s</td></tr></table>`, gs324tFixtureSerial, boot, firmware)
		case "GET /vlanStatus.html":
			members := "g1, lag 1"
			defaultPorts := defaultMembers
			vlanName := "Lab &amp; Test"
			var extra string
			if state != nil && state.native != "create" && state.withMember.Load() {
				members = "g1, g6, lag 1"
				if state.lagTarget {
					members = "g1, lag 1, lag 2"
				}
			}
			if state != nil {
				switch state.native {
				case "member-admin":
					if !state.memberDisabled.Load() {
						defaultPorts += ",l2"
						if state.memberTagged {
							members += ",l2"
						}
					}
				case "create", "delete":
					if (state.native == "create") == state.nativeDone.Load() {
						newMembers := "None"
						if state.native == "create" && state.withMember.Load() {
							newMembers = "g5, lag 2"
						}
						extra = gs324tRow("1", "99", "2", "Fixture", "3", "Static", "4", newMembers)
					}
				case "rename":
					if state.nativeDone.Load() {
						vlanName = "Fixture"
					}
				case "port-vlan", "both":
					members = "g1, g6, lag 1"
				}
			}
			fmt.Fprintf(w, `<table id="tbl1"><tr><th id="1_2_1">VLAN ID</th><th id="1_2_2">VLAN Name</th>
<th id="1_2_3">VLAN Type</th><th id="1_2_4">Member Ports</th></tr>
%s%s%s%s</table>`, gs324tRow("10", "1", "1", "1", "2", "Default", "3", "Default", "4", defaultPorts),
				gs324tRow("1", "42", "2", vlanName, "3", "Static", "4", members), extra, strings.Join(extraVLANRows, ""))
		case "GET /vlanConfiguration.html":
			state.vlanConfiguration(w)
		case "POST /vlanConfiguration.html/a1", "POST /portsConfiguration.html/a1":
			state.xui(t, w, r)
		case "GET /portPvidConfiguration.html":
			if state != nil && (state.native == "port-vlan" || state.native == "both") {
				state.physicalPVID(w)
			} else {
				io.WriteString(w, `<form method="post" action="/portPvidConfiguration.html/a1">
<input type="hidden" name="CSRFToken" value="view-token"></form>`)
			}
		case "POST /portPvidConfiguration.html/a1":
			if r.FormValue("submit_flag") == "8" {
				state.xui(t, w, r)
				return
			}
			want := url.Values{
				"CSRFToken": {"view-token"}, "v_1_1_1_extn": {"All"}, "v_1_1_2": {"^Physical$|^Channel$"},
				"inputBox_interface_1_1_2": {""}, "v_g_1_2_40": {"0"}, "v_1_3_1_extn": {"All"},
				"inputBox_interface_1_3_2": {""}, "submit_flag": {"1"}, "submit_target": {"portPvidConfiguration.html"},
				"err_flag": {"0"}, "err_msg": {""}, "clazz_information": {"portPvidConfiguration.html"},
			}
			if r.ParseForm() != nil || !reflect.DeepEqual(r.PostForm, want) {
				http.Error(w, "expected all-interfaces view", http.StatusBadRequest)
				return
			}
			io.WriteString(w, `<table id="tbl1"><tr><th id="1_2_1">Interface</th><th id="1_2_4">PVID</th>
<th id="1_2_5">Acceptable Frame</th><th id="1_2_11">Untagged VLANs</th><th id="1_2_12">Tagged VLANs</th></tr><tr id="g_1_2"></tr>`)
			for i := 26; i >= 1; i-- {
				pvid := "1"
				if i == 1 && state != nil && state.pvidTarget {
					pvid = "42"
				}
				tagged, admission, untagged := "None", "Admit All", "1"
				if i == 6 && state != nil && (state.native == "port-vlan" || state.native == "both") {
					untagged = "1,42"
					if state.nativeDone.Load() {
						pvid, admission = "42", "AdmitTaggedOnly"
					}
				}
				if i == 1 || (i == 6 && state != nil && !state.lagTarget && state.withMember.Load()) {
					tagged = "42"
				}
				if i == 5 && state != nil && state.native == "create" && state.withMember.Load() {
					tagged = "99"
				}
				if i == 24 && state != nil && state.lagDrift && state.withMember.Load() {
					untagged = "None"
				}
				if i == 2 {
					admission = "AdmitTaggedOnly"
				}
				forbidden := "None"
				if i == 6 && state != nil && state.forbidden {
					forbidden = "42"
				}
				io.WriteString(w, gs324tRow("1", fmt.Sprint("g", i), "4", pvid, "5", admission, "6", "Disable", "8", "0",
					"10", "Disable", "11", untagged, "12", tagged, "13", forbidden, "14", "None"))
			}
			for i := 1; i <= 8; i++ {
				tagged, untagged := "None", "1"
				if i == 1 {
					untagged = "42"
				}
				if i == 2 && state != nil && state.lagTarget && state.withMember.Load() {
					tagged = "42"
					if state.native == "create" {
						tagged = "99"
					}
				}
				if i == 2 && state != nil && state.native == "member-admin" && state.memberTagged {
					tagged = "42"
				}
				io.WriteString(w, gs324tRow("1", fmt.Sprint("l", i), "4", "1", "5", "AdmitUntaggedOnly", "6", "Disable", "8", "0",
					"10", "Disable", "11", untagged, "12", tagged, "13", "None", "14", "None"))
			}
			io.WriteString(w, "</table>")
		case "GET /portsConfiguration.html":
			gs324tXUIStart(w, "/portsConfiguration.html")
			io.WriteString(w, `<input type="hidden" name="v_1_4_1" value="g1"><input type="hidden" name="v_1_5_1" value="">`)
			io.WriteString(w, `<table id="tbl1"><tr><th id="1_2_1">Port</th><th id="1_2_2">Description</th>
<th id="1_2_4">Port Type</th><th id="1_2_6">Admin Mode</th><th id="1_2_17">Speed</th><th id="1_2_18">Duplex Mode</th>
<th id="1_2_9">Physical Status</th><th id="1_2_10">Link Status</th><th id="1_2_20">Flow Control</th></tr><tr id="g_1_2"></tr>`)
			for i := 1; i <= 26; i++ {
				kind := "Normal"
				if i == 25 || i == 24 && state != nil && state.lagTarget {
					kind = "Trunk Member"
				}
				link := "Link Down"
				if i == 6 && state != nil && (state.linkUp || state.lateLink && (state.selected.Load() || state.nativeDone.Load())) {
					link = "Link Up"
				}
				if i == 24 && state != nil && state.lagUp {
					link = "Link Up"
				}
				description, admin := "Test port", "Enable"
				if i == 24 && state != nil && state.native == "member-admin" && state.memberDisabled.Load() {
					admin, link = "Disable", "Link Down"
				}
				if i == 6 && state != nil && state.portDone.Load() {
					description, admin = "Fixture", "Disable"
				}
				io.WriteString(w, gs324tNativeRow("1_2", i-1, 26, "1", fmt.Sprint("g", i), "2", description, "4", kind, "6", admin, "7", "Enable", "17", "Auto",
					"18", "Auto", "9", "Unknown", "10", link, "11", "Enable", "12", "1500", "15", "02:00:00:00:00:01", "16", fmt.Sprint(i), "13", fmt.Sprint(i), "20", "Disable"))
			}
			io.WriteString(w, "</table></form>")
		case "GET /lagConfiguration.html":
			io.WriteString(w, `<table id="tbl1" aid="1_1"><tbody><tr><td id="1_1_1">LAG Name</td><td id="1_1_2">Description</td><td id="1_1_3">LAG<br>ID</td><td id="1_1_4">Admin Mode</td><td id="1_1_9">LAG Type</td><td id="1_1_10">Active<br>Ports</td><td id="1_1_11">LAG State</td></tr><tr id="g_1_1"></tr>`)
			for i := 1; i <= 8; i++ {
				mode, active := "Static", ""
				name, description, admin, link := fmt.Sprint("ch", i), "", "Disabled", "Detach"
				if i == 1 {
					name, description, admin, link = "labgroup", "Lab &amp; Backup", "Enabled", "Link Down"
				}
				if i == 2 && state != nil && state.lagTarget {
					mode = "LACP"
					if state.lagUp && !(state.native == "member-admin" && state.memberDisabled.Load()) {
						active = "g24"
					}
				}
				io.WriteString(w, gs324tNativeRow("1_1", i-1, 8, "1", name, "2", description, "3", fmt.Sprint("l", i), "4", admin, "9", mode, "10", active, "11", link))
			}
			io.WriteString(w, "</tbody></table>")
		case "GET /switching/lag/trunk_cfg.html":
			i, err := strconv.Atoi(r.URL.Query().Get("p"))
			if err != nil || i < 1 || i > 8 {
				http.Error(w, "expected a LAG number", http.StatusBadRequest)
				return
			}
			members := ""
			if state != nil && state.lagTarget {
				if i == 2 {
					members = "g24 g25"
					if state.lagDriftAfterCreate && state.nativeDone.Load() {
						members = "g24"
					}
				}
			} else if i == 1 {
				members = "g25"
			}
			fmt.Fprintf(w, `<form method="post"><select aid="lag" name="lag"><option selected value="%d">LAG %d</option></select>
<input type="hidden" id="hiddenPortMem" name="hiddenPortMem" value="%s"></form>`, i, i, members)
		case "GET /ipConfiguration.html":
			if state == nil {
				http.NotFound(w, r)
				return
			}
			fmt.Fprintf(w, `<form method="post" action="/ipConfiguration.html/a1">
<input type="hidden" name="v_2_1_1" value="%d"><input type="hidden" name="v_2_1_2" value="%d"></form>`, state.management, state.management)
		case "GET /switching/dot1q/vlan_port_cfg.html", "POST /switching/dot1q/vlan_port_cfg_rw.html":
			if state == nil {
				http.NotFound(w, r)
				return
			}
			state.membership(t, w, r)
		case "GET /base/status.html":
			io.WriteString(w, `<form method="post" action="/base/status.html"><input type="hidden" name="CSRFToken" value="logout-token"></form>`)
		case "POST /base/status.html":
			if r.FormValue("CSRFToken") != "logout-token" {
				http.Error(w, "expected logout token", http.StatusBadRequest)
				return
			}
			logouts.Add(1)
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return switchclient.Config{Host: server.URL, AllowHTTP: true, Password: "fixture-password"}, &logins, &logouts
}

func gs324tRow(fields ...string) string {
	var row strings.Builder
	row.WriteString("<tr>")
	for i := 0; i < len(fields); i += 2 {
		fmt.Fprintf(&row, `<td id="1_2_%s"><input type="hidden" value="%s"></td>`, fields[i], fields[i+1])
	}
	row.WriteString("</tr>")
	return row.String()
}

func TestGS324TSystemInventory(t *testing.T) {
	config, _, _ := gs324tFixture(t, gs324tLogin, "1.0.0.43", "g1")
	client, err := switchclient.Connect(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	info, err := client.SystemInfo(t.Context())
	if err != nil || info.Device.Model != "GS324T" || info.SerialNumber != gs324tFixtureSerial {
		t.Fatalf("system information = %+v, %v", info, err)
	}
}

func TestGS324TLAGNameAndInterfaceDescription(t *testing.T) {
	config, _, _ := gs324tFixture(t, gs324tLogin, "1.0.0.43", "g1")
	conn, err := netgearhtml.Connect(t.Context(), config.Host, true, func(bool) (string, string, error) {
		return "", config.Password, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	groups, err := conn.LAG.LinkAggregation(t.Context())
	if err != nil || len(groups) != 1 || groups[0].ID != "l1" || groups[0].Name != "labgroup" {
		t.Fatalf("expected LAG l1 with its native name: %+v, %v", groups, err)
	}
	if conn.InterfaceDescRead == nil {
		t.Fatal("missing interface description reader")
	}
	ports, err := conn.InterfaceDescRead.InterfaceDescriptions(t.Context())
	if err != nil || len(ports) != 34 {
		t.Fatalf("expected physical ports and logical slots: %d ports, %v", len(ports), err)
	}
	port := ports[26]
	if port.Port != "l1" || port.Description == nil || *port.Description != "Lab & Backup" ||
		port.Admin != "Enabled" || port.LinkUp == nil || *port.LinkUp {
		t.Fatalf("expected the description and status of l1: %+v", port)
	}
}

func TestGS324TSnapshot(t *testing.T) {
	config, _, logouts := gs324tFixture(t, gs324tLogin, "1.0.0.43", "g1 - g24, g26")
	client, err := switchclient.Connect(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	snapshot, err := client.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Device != (switchclient.Device{Brand: "NETGEAR", Model: "GS324T", Firmware: "1.0.0.43", Boot: "B1.0.0.6"}) {
		t.Fatalf("device = %+v", snapshot.Device)
	}
	if !snapshot.Capabilities["vlans"] || !snapshot.Capabilities["interfaces"] || !snapshot.Capabilities["vlan_write"] ||
		!snapshot.Capabilities["interface_write"] || !snapshot.Capabilities["lags"] {
		t.Fatalf("capabilities = %v", snapshot.Capabilities)
	}
	active := []string{}
	wantLAGs := []switchclient.LAG{{ID: "l1", Mode: "static", Members: []string{"g25"}, ActiveMembers: &active}}
	lags, err := client.LAGs(t.Context())
	if err != nil || !reflect.DeepEqual(lags, wantLAGs) || !reflect.DeepEqual(snapshot.LAGs, wantLAGs) {
		t.Fatalf("LAGs = %+v, snapshot LAGs = %+v, error = %v", lags, snapshot.LAGs, err)
	}
	wantVLAN := switchclient.VLAN{ID: 42, Name: "Lab & Test", Tagged: []string{"g1"}, Untagged: []string{"l1"}}
	if len(snapshot.VLANs) != 2 || !reflect.DeepEqual(snapshot.VLANs[1], wantVLAN) {
		t.Fatalf("VLANs = %+v", snapshot.VLANs)
	}
	if len(snapshot.VLANs[0].Untagged) != 25 || snapshot.VLANs[0].Untagged[24] != "g26" {
		t.Fatalf("default VLAN = %+v", snapshot.VLANs[0])
	}
	if len(snapshot.Interfaces) != 34 {
		t.Fatalf("interface count = %d", len(snapshot.Interfaces))
	}
	first, logical := snapshot.Interfaces[0], snapshot.Interfaces[26]
	if first.Port != "g1" || first.PVID == nil || *first.PVID != 1 || first.Description == nil ||
		*first.Description != "Test port" || first.Admission != "all" || first.Enabled == nil ||
		!*first.Enabled || first.LinkUp == nil || *first.LinkUp {
		t.Fatalf("physical interface = %+v", first)
	}
	if logical.Port != "l1" || logical.Admission != "untagged-only" || logical.LinkUp != nil || logical.Enabled != nil {
		t.Fatalf("logical interface = %+v", logical)
	}
	if snapshot.Interfaces[1].Admission != "tagged-only" {
		t.Fatalf("tagged-only interface = %+v", snapshot.Interfaces[1])
	}
	client.Close()
	if logouts.Load() != 1 {
		t.Fatalf("logout count = %d", logouts.Load())
	}
}

func (s *gs324tWriteFixture) membership(t *testing.T, w http.ResponseWriter, r *http.Request) {
	const action = "/switching/dot1q/vlan_port_cfg_rw.html"
	if s.native == "member-admin" {
		vid, name, kind := "1", "Default", "Default"
		slots := strings.Repeat("3,", 34)
		if r.Method == http.MethodPost && r.FormValue("vlanId") == "42" && r.FormValue("submt") == "0" {
			vid, name, kind = "42", "Lab &amp; Test", "Static"
			slots = strings.Repeat("3,", 27) + "1," + strings.Repeat("3,", 6)
		}
		fmt.Fprintf(w, `<form method=post action=%q>
<select name=vlanId><option value=%q selected>%s</option></select>
<select name=select><option value=UntagAll selected>UntagAll</option></select>`, action, vid, vid)
		for name, value := range map[string]string{
			"CSRFToken": "member-token", "err_flag": "0", "err_msg": "", "vlan_name": name, "vlan_type": kind,
			"hiddenTagged": "", "hiddenUnTagged": "", "hiddenMem": slots, "submt": "0",
			"cncel": "", "port_id": "0", "selectedPorts": "", "ignoreMouseUp": "", "mouseX": "", "mouseY": "",
			"processedClick": "", "unitRowState": "1",
		} {
			fmt.Fprintf(w, `<input type=hidden name=%q value=%q>`, name, value)
		}
		io.WriteString(w, "</form>")
		return
	}
	text := "Default"
	vid := "1"
	mask := "1,3,3,3,3,3,3,3,3,3,3,3,3,3,3,3,3,3,3,3,3,3,3,3,3,3,2,3,3,3,3,3,3,3,"
	changedMask := "1,3,3,3,3,1,3,3,3,3,3,3,3,3,3,3,3,3,3,3,3,3,3,3,3,3,2,3,3,3,3,3,3,3,"
	if s.lagTarget {
		changedMask = "1,3,3,3,3,3,3,3,3,3,3,3,3,3,3,3,3,3,3,3,3,3,3,3,3,3,2,1,3,3,3,3,3,3,"
	}
	want := url.Values{
		"CSRFToken": {"member-token"}, "vlanId": {"42"}, "select": {"UntagAll"},
		"vlan_name": {"Lab & Test"}, "vlan_type": {"Static"}, "err_msg": {""},
		"hiddenTagged": {""}, "hiddenUnTagged": {""}, "hiddenMem": {mask},
		"submt": {"0"}, "cncel": {""}, "port_id": {"0"}, "selectedPorts": {""},
		"ignoreMouseUp": {""}, "mouseX": {""}, "mouseY": {""}, "processedClick": {""}, "unitRowState": {"1"},
	}
	tagged, untagged := "0/1,", "3/1,"
	if s.native == "create" && s.lagTarget {
		s.createdVLANMembership(t, w, r)
		return
	}
	if r.Method == http.MethodPost {
		vid, text = "42", "Lab &amp; Test"
		if r.FormValue("submt") == "16" {
			s.writes.Add(1)
			want.Set("submt", "16")
			want.Set("hiddenMem", changedMask)
			if s.lagTarget && s.withMember.Load() {
				want.Set("hiddenMem", strings.Replace(mask, ",2,3,", ",2,0,", 1))
			}
		} else {
			want.Set("vlan_name", "Default")
			want.Set("vlan_type", "Default")
			s.selected.Store(true)
		}
		if !reflect.DeepEqual(r.PostForm, want) {
			t.Errorf("unexpected VLAN membership form: %v", r.PostForm)
			http.Error(w, "unexpected membership form", http.StatusBadRequest)
			return
		}
		if r.FormValue("submt") == "16" && !s.ignore {
			if s.failWrite {
				http.Error(w, "fixture failure", http.StatusInternalServerError)
				return
			}
			s.withMember.Store(!s.withMember.Load())
		}
	}
	if vid == "42" && s.withMember.Load() {
		mask = changedMask
		tagged = "0/1,0/6,"
		if s.lagTarget {
			tagged = "0/1,3/2,"
		}
	}
	kind := "Static"
	if vid == "1" {
		kind = "Default"
	}
	gs324tMembershipForm(w, action, vid, text, kind, tagged, untagged, mask)
}

func (s *gs324tWriteFixture) createdVLANMembership(t *testing.T, w http.ResponseWriter, r *http.Request) {
	const action = "/switching/dot1q/vlan_port_cfg_rw.html"
	const emptyMask = "0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,"
	const taggedMask = "0,0,0,0,1,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,1,0,0,0,0,0,0,"
	switch r.FormValue("vlanId") {
	case "", "1":
		gs324tMembershipForm(w, action, "1", "Default", "Default", "", "", emptyMask)
	case "99":
		if !s.nativeDone.Load() {
			http.NotFound(w, r)
			return
		}
		if r.FormValue("submt") == "16" {
			s.writes.Add(1)
			if r.FormValue("hiddenMem") != taggedMask || r.FormValue("vlan_name") != "Fixture" {
				t.Errorf("incorrect membership write: %v", r.PostForm)
				http.Error(w, "wrong bitmap or VLAN", http.StatusBadRequest)
				return
			}
			if !s.ignore {
				s.withMember.Store(true)
			}
		}
		mask, tagged := emptyMask, ""
		if s.withMember.Load() {
			mask, tagged = taggedMask, "0/5,3/2,"
		}
		gs324tMembershipForm(w, action, "99", "Fixture", "Static", tagged, "", mask)
	default:
		http.NotFound(w, r)
	}
}

func gs324tMembershipForm(w io.Writer, action, vid, text, kind, tagged, untagged, mask string) {
	fmt.Fprintf(w, `<form method="post" action="%s">
<select name="vlanId"><option selected value="%s"></option></select>
<select id="groupOpera" name="select"><option selected value="UntagAll"></option></select>
<input type="text" readonly name="vlan_name" value="%s"><input type="text" readonly name="vlan_type" value="%s">
<input type="hidden" disabled name="err_flag" value="0"><input type="hidden" name="err_msg" value="">
<input type="hidden" name="hiddenTagged" value="%s"><input type="hidden" name="hiddenUnTagged" value="%s">
<input type="hidden" name="hiddenMem" value="%s"><input type="hidden" name="submt" value="0">
<input type="hidden" name="cncel" value=""><input type="hidden" name="port_id" value="0">
<input type="hidden" disabled name="click_id" value="0"><input type="hidden" name="selectedPorts" value="">
<input type="hidden" name="ignoreMouseUp" value=""><input type="hidden" name="mouseX" value="">
<input type="hidden" name="mouseY" value=""><input type="hidden" name="processedClick" value="">
<input type="hidden" name="unitRowState" value="1"><input type="hidden" name="CSRFToken" value="member-token"></form>`,
		action, vid, text, kind, tagged, untagged, mask)
}

func TestGS324TMembershipWrite(t *testing.T) {
	for _, tc := range []struct {
		name       string
		management int
		vlanID     int
		linkUp     bool
		lateLink   bool
		pvidTarget bool
		forbidden  bool
		ignore     bool
		failWrite  bool
		port       string
		wantErr    error
		wantWrites int32
	}{
		{name: "verified", management: 1, wantWrites: 1},
		{name: "active port", management: 1, linkUp: true, wantWrites: 1},
		{name: "link up after selector read", management: 1, lateLink: true, wantWrites: 1},
		{name: "remove tagged PVID membership", management: 1, pvidTarget: true, wantErr: switchclient.ErrConflict},
		{name: "LAG member", management: 1, port: "g25", wantErr: switchclient.ErrConflict},
		{name: "logical port", management: 1, port: "l2", wantErr: switchclient.ErrConflict},
		{name: "management VLAN", management: 42, wantErr: switchclient.ErrConflict},
		{name: "predefined Auto-Video VLAN", management: 1, vlanID: 4089, wantErr: switchclient.ErrConflict},
		{name: "forbidden VLAN", management: 1, forbidden: true, wantErr: switchclient.ErrConflict},
		{name: "acknowledged without change", management: 1, ignore: true, wantErr: switchclient.ErrApplyUncertain, wantWrites: 1},
		{name: "native error after attempt", management: 1, failWrite: true, wantErr: switchclient.ErrApplyUncertain, wantWrites: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := &gs324tWriteFixture{management: tc.management, linkUp: tc.linkUp, forbidden: tc.forbidden,
				lateLink: tc.lateLink, pvidTarget: tc.pvidTarget, ignore: tc.ignore, failWrite: tc.failWrite}
			predefined := gs324tRow("1", "4089", "2", "Auto-Video", "3", "Auto-Video", "4", "None")
			config, _, _ := gs324tFixtureWithWrite(t, gs324tLogin, "1.0.0.43", "g1 - g24, g26", state, predefined)
			client, err := switchclient.Connect(t.Context(), config)
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			port := tc.port
			if port == "" {
				port = "g6"
			}
			tagged := []string{port, "g1"}
			if tc.pvidTarget {
				tagged = []string{port}
			}
			id := tc.vlanID
			if id == 0 {
				id = 42
			}
			request := switchclient.Mutation{Resource: "vlan", Action: "update", VLAN: &switchclient.VLANIntent{ID: id, Tagged: &tagged}}
			_, planErr := client.Plan(t.Context(), request)
			wantPlanErr := tc.wantErr
			if wantPlanErr == switchclient.ErrApplyUncertain {
				wantPlanErr = nil
			}
			if !errors.Is(planErr, wantPlanErr) || state.writes.Load() != 0 {
				t.Fatalf("plan: error = %v, writes = %d", planErr, state.writes.Load())
			}
			state.selected.Store(false)
			result, err := client.Apply(t.Context(), request)
			if !errors.Is(err, tc.wantErr) || state.writes.Load() != tc.wantWrites {
				t.Fatalf("apply: result = %+v, error = %v, writes = %d", result, err, state.writes.Load())
			}
			if err != nil {
				return
			}
			want := switchclient.VLAN{ID: 42, Name: "Lab & Test", Tagged: []string{"g1", "g6"}, Untagged: []string{"l1"}}
			if !result.Changed || !reflect.DeepEqual(result.After, want) {
				t.Fatalf("after = %+v, want %+v", result, want)
			}
			result, err = client.Apply(t.Context(), request)
			if err != nil || result.Changed || state.writes.Load() != 1 {
				t.Fatalf("no-op apply: result = %+v, error = %v, writes = %d", result, err, state.writes.Load())
			}
		})
	}
}

func TestGS324TTaggedLAGMembership(t *testing.T) {
	for _, tc := range []struct {
		name         string
		active       bool
		drift        bool
		verifiedOnly bool
		wantPlan     error
		wantApply    error
		wantWrites   int32
	}{
		{name: "tag and untag a down LAG", wantWrites: 1},
		{name: "active LAG", active: true, wantWrites: 1},
		{name: "member VLAN state changed", drift: true, wantApply: switchclient.ErrApplyUncertain, wantWrites: 1},
		{name: "verified only", verifiedOnly: true, wantPlan: switchclient.ErrConflict, wantApply: switchclient.ErrConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := &gs324tWriteFixture{management: 1, lagTarget: true, lagUp: tc.active, lagDrift: tc.drift}
			config, _, _ := gs324tFixtureWithWrite(t, gs324tLogin, "1.0.0.43", "g1 - g23, g26", state)
			config.VerifiedOnly = tc.verifiedOnly
			client, err := switchclient.Connect(t.Context(), config)
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			if tc.active {
				active := []string{"g24"}
				want := []switchclient.LAG{{ID: "l2", Mode: "lacp", Members: []string{"g24", "g25"}, ActiveMembers: &active}}
				got, err := client.LAGs(t.Context())
				if err != nil || !reflect.DeepEqual(got, want) {
					t.Fatalf("configured and active LAG members = %+v, %v", got, err)
				}
			}
			tagged := []string{"g1", "l2"}
			intent := switchclient.VLANIntent{ID: 42, Tagged: &tagged}
			request := switchclient.Mutation{Resource: "vlan", Action: "update", VLAN: &intent}
			_, err = client.Plan(t.Context(), request)
			if !errors.Is(err, tc.wantPlan) || state.writes.Load() != 0 {
				t.Fatalf("plan = %v, writes = %d", err, state.writes.Load())
			}
			_, err = client.Apply(t.Context(), request)
			if !errors.Is(err, tc.wantApply) || state.writes.Load() != tc.wantWrites {
				t.Fatalf("apply = %v, writes = %d", err, state.writes.Load())
			}
			if tc.wantApply != nil {
				return
			}
			vlans, err := client.VLANs(t.Context())
			if err != nil || len(vlans) != 2 || !reflect.DeepEqual(vlans[1].Tagged, tagged) {
				t.Fatalf("tagged VLANs = %+v, %v", vlans, err)
			}
			tagged = []string{"g1"}
			if _, err := client.Apply(t.Context(), request); err != nil || state.writes.Load() != 2 {
				t.Fatalf("remove tag = %v, writes = %d", err, state.writes.Load())
			}
			vlans, err = client.VLANs(t.Context())
			if err != nil || len(vlans) != 2 || !reflect.DeepEqual(vlans[1].Tagged, tagged) {
				t.Fatalf("remaining VLANs = %+v, %v", vlans, err)
			}
		})
	}
}

func TestGS324TCreateVLANWithTaggedLAG(t *testing.T) {
	for _, tc := range []struct {
		name          string
		verifiedOnly  bool
		missingLAG    bool
		topologyDrift bool
		ignore        bool
	}{
		{name: "verified readback"},
		{name: "verified-only excludes draft LAG writes", verifiedOnly: true},
		{name: "LAG must exist before creation", missingLAG: true},
		{name: "LAG changes after Add", topologyDrift: true},
		{name: "membership not applied", ignore: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := &gs324tWriteFixture{management: 1, native: "create", lagTarget: !tc.missingLAG,
				lagDriftAfterCreate: tc.topologyDrift, ignore: tc.ignore}
			defaultMembers := "g1 - g23, g26"
			if tc.missingLAG {
				defaultMembers = "g1 - g24, g26"
			}
			config, _, _ := gs324tFixtureWithWrite(t, gs324tLogin, "1.0.0.43", defaultMembers, state)
			config.VerifiedOnly = tc.verifiedOnly
			client, err := switchclient.Connect(t.Context(), config)
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			want := switchclient.VLAN{ID: 99, Name: "Fixture", Tagged: []string{"g5", "l2"}, Untagged: []string{}}
			intent := switchclient.VLANIntent{ID: want.ID, Name: &want.Name, Tagged: &want.Tagged}
			request := switchclient.Mutation{Resource: "vlan", Action: "create", VLAN: &intent}

			plan, err := client.Plan(t.Context(), request)
			if tc.verifiedOnly || tc.missingLAG {
				if !errors.Is(err, switchclient.ErrConflict) || state.writes.Load() != 0 {
					t.Fatalf("rejected plan = %v, writes = %d", err, state.writes.Load())
				}
				if _, err := client.Apply(t.Context(), request); !errors.Is(err, switchclient.ErrConflict) || state.writes.Load() != 0 {
					t.Fatalf("rejected apply = %v, writes = %d", err, state.writes.Load())
				}
				return
			}
			if err != nil || !plan.Changed || plan.Before != nil || !reflect.DeepEqual(plan.After, want) || state.writes.Load() != 0 {
				t.Fatalf("plan = %+v, %v, writes = %d", plan, err, state.writes.Load())
			}

			result, err := client.Apply(t.Context(), request)
			if tc.topologyDrift || tc.ignore {
				writes := int32(2)
				if tc.topologyDrift {
					writes = 1
				}
				if !errors.Is(err, switchclient.ErrApplyUncertain) || state.writes.Load() != writes {
					t.Fatalf("expected incomplete apply: %+v, %v, writes = %d", result, err, state.writes.Load())
				}
				return
			}
			if err != nil || !result.Changed || result.Before != nil || !reflect.DeepEqual(result.After, want) || state.writes.Load() != 2 {
				t.Fatalf("apply = %+v, %v, writes = %d", result, err, state.writes.Load())
			}
			vlans, err := client.VLANs(t.Context())
			if err != nil || len(vlans) != 3 || !reflect.DeepEqual(vlans[2], want) {
				t.Fatalf("VLAN readback = %+v, %v", vlans, err)
			}
			if _, err := client.Apply(t.Context(), request); !errors.Is(err, switchclient.ErrConflict) || state.writes.Load() != 2 {
				t.Fatalf("repeated create = %v, writes = %d", err, state.writes.Load())
			}
		})
	}
}

func gs324tNativeRow(group string, index, total int, fields ...string) string {
	prefix := fmt.Sprintf("1.%d.%d.", index, total)
	var row strings.Builder
	fmt.Fprintf(&row, `<tr><td><input type="checkbox" name="%sgecb_%s"></td>`, prefix, group)
	for i := 0; i < len(fields); i += 2 {
		fmt.Fprintf(&row, `<td id="%s_%s"><input type="hidden" name="%sv_%s_%s" value="%s"></td>`,
			group, fields[i], prefix, group, fields[i], fields[i+1])
	}
	row.WriteString("</tr>")
	return row.String()
}

func gs324tXUIStart(w io.Writer, path string) {
	fmt.Fprintf(w, `<form method="post" action="%s/a1">
<input type="hidden" name="CSRFToken" value="view-token">
<input type="hidden" name="submit_flag" value="0"><input type="hidden" name="err_flag" value="0">
<input type="hidden" name="err_msg" value=""><input type="hidden" name="submit_target" value="%s">
<input type="hidden" name="clazz_information" value="%s">`, path, path[1:], path[1:])
}

func (s *gs324tWriteFixture) vlanConfiguration(w http.ResponseWriter) {
	if s == nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	gs324tXUIStart(w, "/vlanConfiguration.html")
	io.WriteString(w, `<table id="tbl1"><tr><th id="2_1_1">VLAN ID</th></tr><tr id="g_2_1"></tr>`)
	io.WriteString(w, gs324tNativeRow("2_1", 0, 3, "1", "1", "2", "Default", "3", "Default"))
	name := "Lab &amp; Test"
	if s.native == "rename" && s.nativeDone.Load() {
		name = "Fixture"
	}
	io.WriteString(w, gs324tNativeRow("2_1", 1, 3, "1", "42", "2", name, "3", "Static"))
	if s.native == "delete" && !s.nativeDone.Load() || s.native == "create" && s.nativeDone.Load() {
		io.WriteString(w, gs324tNativeRow("2_1", 2, 3, "1", "99", "2", "Fixture", "3", "Static"))
	}
	io.WriteString(w, "</table></form>")
}

func (s *gs324tWriteFixture) physicalPVID(w http.ResponseWriter) {
	gs324tXUIStart(w, "/portPvidConfiguration.html")
	pvid, admission := "1", "Admit All"
	if s.nativeDone.Load() {
		pvid, admission = "42", "AdmitTaggedOnly"
	}
	io.WriteString(w, `<table id="tbl1"><tr><th id="1_2_1">Interface</th></tr><tr id="g_1_2"></tr>`)
	io.WriteString(w, gs324tNativeRow("1_2", 5, 26, "1", "g6", "4", pvid, "41", "1,42", "42", "None",
		"40", "", "5", admission, "6", "Disable", "10", "Disable", "11", "1,42", "12", "None", "13", "None", "14", "None", "8", "0"))
	io.WriteString(w, "</table></form>")
}

func (s *gs324tWriteFixture) xui(t *testing.T, w http.ResponseWriter, r *http.Request) {
	if s == nil {
		http.NotFound(w, r)
		return
	}
	s.writes.Add(1)
	path := strings.TrimSuffix(r.URL.Path, "/a1")
	want := url.Values{
		"CSRFToken": {"view-token"}, "submit_flag": {"8"}, "submit_target": {path[1:]},
		"err_flag": {"0"}, "err_msg": {""}, "clazz_information": {path[1:]},
	}
	add := func(fields ...string) {
		for i := 0; i < len(fields); i += 2 {
			want.Add(fields[i], fields[i+1])
		}
	}
	native := s.native
	if native == "both" {
		if path == "/portPvidConfiguration.html" {
			native = "port-vlan"
		} else {
			native = "port"
		}
	}
	switch native {
	case "member-admin":
		admin, link := "Disable", "Link Up"
		if s.memberDisabled.Load() {
			admin, link = "Enable", "Link Down"
		}
		add("v_1_1_1_extn", "1", "v_1_1_1", "1", "v_1_1_2", "^Physical$", "1.23.26.gecb_1_2", "on",
			"v_1_3_1_extn", "1", "v_1_3_1", "1", "inputBox_interface_1_1_null", "", "inputBox_interface_1_3_null", "",
			"1.23.26.v_1_2_1", "g24", "1.23.26.v_1_2_2", "Test port", "1.23.26.v_1_2_6", admin, "1.23.26.v_1_2_7", "Enable",
			"1.23.26.v_1_2_17", "Auto", "1.23.26.v_1_2_18", "Auto", "1.23.26.v_1_2_10", link, "1.23.26.v_1_2_11", "Enable",
			"1.23.26.v_1_2_12", "1500", "1.23.26.v_1_2_20", "Disable", "1.23.26.v_1_2_15", "02:00:00:00:00:01",
			"1.23.26.v_1_2_16", "24", "1.23.26.v_1_2_13", "24", "v_1_4_1", "g1", "v_1_5_1", "", "v_2_1_2", "Apply")
	case "create":
		add("v_g_2_1_1", "99", "v_g_2_1_1", "99", "v_g_2_1_2", "Fixture", "v_g_2_1_2", "Fixture",
			"v_g_2_1_6", "Disable", "v_g_2_1_4", "Add", "v_1_1_1", "Disable", "v_6_1_1", "Add", "v_6_1_4", "Apply")
	case "rename":
		add("1.1.3.gecb_2_1", "on", "1.1.3.v_2_1_1", "42", "1.1.3.v_2_1_2", "Fixture", "1.1.3.v_2_1_3", "Static",
			"1.1.3.v_2_1_6", "Disable", "1.1.3.v_2_1_4", "Active", "v_6_1_4", "Apply")
	case "delete":
		add("1.2.3.gecb_2_1", "on", "1.2.3.v_2_1_1", "99", "1.2.3.v_2_1_2", "Fixture", "1.2.3.v_2_1_3", "Static",
			"1.2.3.v_2_1_4", "Delete", "v_2_2_1", "99", "v_6_1_2", "Delete", "v_6_1_4", "Apply")
	case "port-vlan", "port":
		add("v_1_1_1_extn", "1", "v_1_1_1", "1", "v_1_1_2", "^Physical$", "1.5.26.gecb_1_2", "on",
			"1.5.26.v_1_2_1", "g6", "v_1_3_1_extn", "1", "v_1_3_1", "1")
		if native == "port-vlan" {
			add("inputBox_interface_1_1_2", "", "inputBox_interface_1_3_2", "", "1.5.26.v_1_2_4", "42",
				"1.5.26.v_1_2_41", "1,42", "1.5.26.v_1_2_42", "None", "1.5.26.v_1_2_40", "0", "1.5.26.v_1_2_5", "AdmitTaggedOnly",
				"1.5.26.v_1_2_6", "Disable", "1.5.26.v_1_2_10", "Disable", "1.5.26.v_1_2_11", "1,42", "1.5.26.v_1_2_12", "None",
				"1.5.26.v_1_2_13", "None", "1.5.26.v_1_2_14", "None", "1.5.26.v_1_2_8", "0", "v_3_1_2", "Apply")
		} else {
			link := "Link Down"
			if s.linkUp || s.lateLink && s.nativeDone.Load() {
				link = "Link Up"
			}
			add("inputBox_interface_1_1_null", "", "inputBox_interface_1_3_null", "", "1.5.26.v_1_2_2", "Fixture",
				"1.5.26.v_1_2_6", "Disable", "1.5.26.v_1_2_7", "Enable", "1.5.26.v_1_2_17", "Auto", "1.5.26.v_1_2_18", "Auto",
				"1.5.26.v_1_2_10", link, "1.5.26.v_1_2_11", "Enable", "1.5.26.v_1_2_12", "1500", "1.5.26.v_1_2_20", "Disable",
				"1.5.26.v_1_2_15", "02:00:00:00:00:01", "1.5.26.v_1_2_16", "6", "1.5.26.v_1_2_13", "6",
				"v_1_4_1", "g1", "v_1_5_1", "", "v_2_1_2", "Apply")
		}
	}
	if r.ParseForm() != nil || !reflect.DeepEqual(r.PostForm, want) {
		t.Errorf("unexpected NETGEAR native request %s: %v", path, r.PostForm)
		http.Error(w, "unexpected native request", http.StatusBadRequest)
		return
	}
	if native == "member-admin" {
		if !s.ignore {
			s.memberDisabled.Store(!s.memberDisabled.Load())
		}
		io.WriteString(w, `<form method="post" action="/portsConfiguration.html/a1">
<input type="hidden" name="err_flag" value="1"><input type="hidden" name="err_msg" value="Cannot configure a trunk member"></form>`)
		return
	}
	if native == "port" {
		s.portDone.Store(true)
	} else {
		s.nativeDone.Store(true)
	}
	gs324tXUIStart(w, path)
	io.WriteString(w, "</form>")
}

func TestGS324TLAGMemberAdministrativeState(t *testing.T) {
	for _, test := range []struct {
		name      string
		changeSet bool
		ignore    bool
		tagged    bool
	}{
		{name: "typed interface"},
		{name: "staged interface", changeSet: true},
		{name: "tagged EtherChannel loses its last active member", tagged: true},
		{name: "unapplied write", ignore: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			// g6 is the active standalone management path when g24 goes down.
			state := &gs324tWriteFixture{management: 1, native: "member-admin", lagTarget: true, lagUp: true, linkUp: true, ignore: test.ignore, memberTagged: test.tagged}
			config, _, _ := gs324tFixtureWithWrite(t, gs324tLogin, "1.0.0.43", "g1-g23,g26", state)
			ctx := t.Context()
			client, err := switchclient.Connect(ctx, config)
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			intent := &switchclient.InterfaceIntent{Port: "g24", Enabled: new(false)}
			request := switchclient.Mutation{Resource: "interface", Action: "update", Interface: intent}
			if test.changeSet {
				ops := []changeset.Operation[switchclient.Mutation]{{Step: 1, Mutation: request}}
				preview, err := client.PreviewChangeSet(ctx, ops)
				if err != nil || preview.Steps[0].Status != "planned" || len(preview.Steps[0].Warnings) == 0 || state.writes.Load() != 0 {
					t.Fatalf("staged preview: %+v, %v; writes=%d", preview, err, state.writes.Load())
				}
				applied, err := client.CommitChangeSet(ctx, ops, &preview)
				if err != nil || !applied.Attempted || applied.Steps[0].Status != "verified" || state.writes.Load() != 1 {
					t.Fatalf("staged apply: %+v, %v; writes=%d", applied, err, state.writes.Load())
				}
			} else {
				preview, err := client.Plan(ctx, request)
				if err != nil || !preview.Changed || len(preview.Warnings) == 0 || state.writes.Load() != 0 {
					t.Fatalf("preview: %+v, %v; writes=%d", preview, err, state.writes.Load())
				}
				applied, err := client.Apply(ctx, request)
				if test.ignore {
					if !errors.Is(err, switchclient.ErrApplyUncertain) || state.writes.Load() != 1 {
						t.Fatalf("unconfirmed apply: %+v, %v; writes=%d", applied, err, state.writes.Load())
					}
					return
				}
				if err != nil || !applied.Changed || state.writes.Load() != 1 {
					t.Fatalf("apply: %+v, %v; writes=%d", applied, err, state.writes.Load())
				}
			}
			if same, err := client.Apply(ctx, request); err != nil || same.Changed || state.writes.Load() != 1 {
				t.Fatalf("repeat apply: %+v, %v; writes=%d", same, err, state.writes.Load())
			}
			intent.Enabled, intent.Description = new(true), new("changed")
			if _, err := client.Apply(ctx, request); !errors.Is(err, switchclient.ErrConflict) || state.writes.Load() != 1 {
				t.Fatalf("combined edit escaped guard: %v; writes=%d", err, state.writes.Load())
			}
			intent.Description = nil
			if _, err := client.Apply(ctx, request); err != nil || state.writes.Load() != 2 || state.memberDisabled.Load() {
				t.Fatalf("enable: %v; writes=%d; disabled=%t", err, state.writes.Load(), state.memberDisabled.Load())
			}
		})
	}
}

func TestGS324TInterfaceSecondStepAllowsLinkThatCameUp(t *testing.T) {
	state := &gs324tWriteFixture{management: 1, native: "both", lateLink: true}
	config, _, _ := gs324tFixtureWithWrite(t, gs324tLogin, "1.0.0.43", "g1 - g24, g26", state)
	client, err := switchclient.Connect(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	name, pvid, admission, disabled := "Fixture", 42, "tagged-only", false
	request := switchclient.Mutation{Resource: "interface", Action: "update", Interface: &switchclient.InterfaceIntent{
		Port: "g6", PVID: &pvid, Admission: &admission, Enabled: &disabled, Description: &name,
	}}
	if _, err := client.Plan(t.Context(), request); err != nil || state.writes.Load() != 0 {
		t.Fatalf("plan error = %v, writes = %d", err, state.writes.Load())
	}
	if _, err := client.Apply(t.Context(), request); err != nil || state.writes.Load() != 2 {
		t.Fatalf("apply error = %v, writes = %d", err, state.writes.Load())
	}
	ports, err := client.Interfaces(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	port := ports[5]
	if port.Port != "g6" || *port.PVID != 42 || *port.Enabled || *port.Description != name {
		t.Fatalf("interface readback = %+v", port)
	}
}

func TestGS324TNativeUpdates(t *testing.T) {
	name, pvid, admission, disabled := "Fixture", 42, "tagged-only", false
	for _, tc := range []struct {
		name    string
		request switchclient.Mutation
	}{
		{"create", switchclient.Mutation{Resource: "vlan", Action: "create", VLAN: &switchclient.VLANIntent{ID: 99, Name: &name}}},
		{"rename", switchclient.Mutation{Resource: "vlan", Action: "update", VLAN: &switchclient.VLANIntent{ID: 42, Name: &name}}},
		{"delete", switchclient.Mutation{Resource: "vlan", Action: "delete", VLAN: &switchclient.VLANIntent{ID: 99}}},
		{"port-vlan", switchclient.Mutation{Resource: "interface", Action: "update", Interface: &switchclient.InterfaceIntent{Port: "g6", PVID: &pvid, Admission: &admission}}},
		{"port", switchclient.Mutation{Resource: "interface", Action: "update", Interface: &switchclient.InterfaceIntent{Port: "g6", Description: &name, Enabled: &disabled}}},
		{"both", switchclient.Mutation{Resource: "interface", Action: "update", Interface: &switchclient.InterfaceIntent{Port: "g6", PVID: &pvid, Admission: &admission, Description: &name, Enabled: &disabled}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := &gs324tWriteFixture{management: 1, native: tc.name}
			config, _, _ := gs324tFixtureWithWrite(t, gs324tLogin, "1.0.0.43", "g1 - g24, g26", state)
			client, err := switchclient.Connect(t.Context(), config)
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			plan, err := client.Plan(t.Context(), tc.request)
			if err != nil || !plan.Changed || state.writes.Load() != 0 {
				t.Fatalf("plan = %+v, error = %v, writes = %d", plan, err, state.writes.Load())
			}
			applied, err := client.Apply(t.Context(), tc.request)
			wantWrites := int32(1)
			if tc.name == "both" {
				wantWrites = 2
			}
			if err != nil || !reflect.DeepEqual(plan, applied) || state.writes.Load() != wantWrites {
				t.Fatalf("apply = %+v, error = %v, writes = %d", applied, err, state.writes.Load())
			}
		})
	}
}

func TestGS324TRejectsUnqualifiedResponses(t *testing.T) {
	t.Run("login fingerprint", func(t *testing.T) {
		config, logins, _ := gs324tFixture(t, "<title>NETGEAR GS324T</title>", "1.0.0.43", "")
		if _, err := switchclient.Connect(t.Context(), config); !errors.Is(err, switchclient.ErrUnsupported) || logins.Load() != 0 {
			t.Fatalf("error = %v, login attempts = %d", err, logins.Load())
		}
	})
	t.Run("firmware", func(t *testing.T) {
		config, logins, logouts := gs324tFixture(t, gs324tLogin, "1.0.0.99", "")
		if _, err := switchclient.Connect(t.Context(), config); !errors.Is(err, switchclient.ErrUnsupported) || logins.Load() != 1 || logouts.Load() != 1 {
			t.Fatalf("error = %v, login attempts = %d, logouts = %d", err, logins.Load(), logouts.Load())
		}
	})
	t.Run("authentication", func(t *testing.T) {
		config, logins, logouts := gs324tFixture(t, gs324tLogin, "1.0.0.43", "")
		config.Password = "wrong-fixture-password"
		if _, err := switchclient.Connect(t.Context(), config); err == nil || errors.Is(err, switchclient.ErrUnsupported) ||
			strings.Contains(err.Error(), config.Password) || logins.Load() != 1 || logouts.Load() != 0 {
			t.Fatalf("error = %v, login attempts = %d, logouts = %d", err, logins.Load(), logouts.Load())
		}
	})
	t.Run("contradictory membership", func(t *testing.T) {
		config, _, _ := gs324tFixture(t, gs324tLogin, "1.0.0.43", "g1 - g25")
		client, err := switchclient.Connect(t.Context(), config)
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		if _, err := client.VLANs(t.Context()); err == nil {
			t.Fatal("inconsistent VLAN membership was accepted")
		}
	})
	t.Run("malformed VLAN row", func(t *testing.T) {
		config, _, _ := gs324tFixture(t, gs324tLogin, "1.0.0.43", "g1 - g24, g26", gs324tRow("2", "Missing VLAN ID", "4", ""))
		client, err := switchclient.Connect(t.Context(), config)
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		if _, err := client.VLANs(t.Context()); err == nil {
			t.Fatal("VLAN without an ID was silently dropped")
		}
	})
}
