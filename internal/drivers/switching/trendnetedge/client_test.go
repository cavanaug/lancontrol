package trendnetedge

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const stockLogin = `<script src="/DS/Const.js"></script><script src="/DS/ConfigBlink.js"></script>
<script>function submitForm(sForm,sCGI){method='post';action='/cgi/'+sCGI;}
var md=CryptoJS.MD5(Password);submitForm(document.fmLog,"login.cgi");</script>
<form name="fmLog"><input type="hidden" id="pass" name="pass"></form>`

type fixture struct {
	mu                 sync.Mutex
	model              string
	firmware           string
	boot               string
	loopFirstDown      bool
	portCount          int
	ipv4               string
	pvids              []int
	member10           string
	member20           string
	vlan20             string
	admin              int
	link               int
	trunkCount         int
	trunkEnabled       int
	trunkList          string
	trunkFallback      bool
	diagnostics        map[string]string
	fdbPages           []string
	fdbPage            int
	malformedPorts     bool
	noLogin            bool
	ignoreWrite        bool
	otherChange        bool
	trunkAfterWrite    string
	mirrorAfterDisable string
	writes             int
	logins             int
	logouts            int
}

func newFixture(t *testing.T, portCount int) (*fixture, string) {
	t.Helper()
	f := &fixture{
		model: fmt.Sprintf("TEG-S%d0ES", portCount), firmware: "1.01.020", boot: "1.00.004", portCount: portCount,
		pvids:      append([]int{1, 1, 1, 1, 10}, slices.Repeat([]int{1}, portCount-5)...),
		member10:   "0000U" + strings.Repeat("0", portCount-5),
		trunkCount: 1, trunkEnabled: 1, trunkList: fmt.Sprintf("['%s']", strings.Repeat("0", portCount)), admin: 1,
		ipv4: "[0,'192.0.2.4','255.255.255.0','192.0.2.1',7]",
	}
	server := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(server.Close)
	return f, server.URL
}

// NewLAGFixture supplies the loopback target for the switchclient integration tests.
func NewLAGFixture(t *testing.T, ports, slots, enabled int, list string, fallback bool) string {
	t.Helper()
	f, target := newFixture(t, ports)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.trunkCount, f.trunkEnabled, f.trunkList, f.trunkFallback = slots, enabled, list, fallback
	return target
}

func (f *fixture) trunkData() string {
	return fmt.Sprintf("var ds_TrunkStat=%d;\nvar ds_TrunkList=%s;\n", f.trunkEnabled, f.trunkList)
}

func (f *fixture) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	sid, _ := r.Cookie("SessID")
	token, _ := r.Cookie("Gambit")
	auth := sid != nil && sid.Value == "3" && token != nil && token.Value == "fixtureOnly"
	switch {
	case r.Method == "GET" && (r.URL.Path == "/login.html" || r.URL.Path == "/" && !auth):
		fmt.Fprint(w, stockLogin)
		return
	case r.Method == "GET" && r.URL.Path == "/DS/ConfigBlink.js":
		version := "1.01.020"
		if auth {
			version = f.firmware
		}
		fmt.Fprintf(w, "var g_SwitchInfo=['%s','%s','%s'];\nvar g_SavedFlag=0;", f.model, version, f.boot)
		return
	case r.Method == "POST" && r.URL.Path == "/cgi/login.cgi":
		f.logins++
		// MD5("test") is the browser's wire value, not a reusable device password.
		if r.FormValue("pass") != "098f6bcd4621d373cade4e832627b4f6" || f.noLogin {
			fmt.Fprint(w, `<script>top.location.href='/login.html';</script>`)
		} else {
			fmt.Fprint(w, "<script>\ndocument.cookie='SessID=3;path=/';\ndocument.cookie='Gambit=fixtureOnly;path=/';\n</script>\n<html><script>top.location.href='/';</script></html>")
		}
		return
	}
	if !auth {
		http.Error(w, "no session", http.StatusForbidden)
		return
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /":
		fmt.Fprint(w, `<script src="/iss/treeitems.js"></script><iframe name="myframe" id="myframe"></iframe>`)
	case "GET /DS/Const.js":
		fmt.Fprintf(w, "var g_PortNum=%d;\nvar g_MaxVlanNum=32;\nvar g_TrunkNum=%d;\nvar g_TrunkFstID=9;\nvar g_bPoE_Support=0;", f.portCount, f.trunkCount)
	case "GET /DS/switch.js":
		fmt.Fprintf(w, `var ds_TimeUp=[0,1,2,3];
var g_DeviceInfo=['V1.0R','fixture','02:00:00:00:02:34'];
var ds_IPInfo=%s;
var ds_SysInfo=['fixture','sample','',36000,''];`, f.ipv4)
	case "GET /DS/QVLAN.js":
		management := "UUUU0" + strings.Repeat("U", f.portCount-5)
		fmt.Fprintf(w, "var ds_QVEnable=1;\nvar ds_MgtEnable=1;\nvar ds_MgtVID=1;\nvar ds_AsyVlanEn=0;\nvar ds_QVLANList=[[1,'default','%s',1],[10,'testlan','%s',0]", management, f.member10)
		if f.member20 != "" {
			fmt.Fprintf(w, ",[20,'%s','%s',0]", f.vlan20, f.member20)
		}
		fmt.Fprintf(w, "];\nvar ds_PVID=[%s];\n", strings.Trim(strings.ReplaceAll(fmt.Sprint(f.pvids), " ", ","), "[]"))
		fmt.Fprint(w, f.trunkData(), "var ds_VVEnable=0;\nvar ds_SVEnable=0;\n")
	case "GET /DS/Port.js":
		rows := make([]string, f.portCount)
		for i := range rows {
			rows[i] = "[0,1,0,0,1]"
		}
		rows[0] = "[2,1,0,5,1]"
		if f.loopFirstDown {
			rows[0] = "[0,1,0,0,1]"
		}
		speed := 0
		if f.link == 2 {
			speed = 5
		}
		rows[4] = fmt.Sprintf("[%d,%d,0,%d,1]", f.link, f.admin, speed)
		if f.malformedPorts {
			rows[4] = "[0,0,0,0]"
		}
		fmt.Fprintf(w, "var ds_PortSetting=[%s];\n", strings.Join(rows, ","))
		if !f.trunkFallback {
			fmt.Fprint(w, f.trunkData())
		}
	case "GET /DS/Trunking.js":
		fmt.Fprint(w, f.trunkData())
	case "POST /cgi/set_ip.cgi":
		f.writes++
		_ = r.ParseForm()
		switch r.PostForm.Encode() {
		case "dhcp=0&dhcptm=7&gateway=192.0.2.2&ip=192.0.2.4&submask=255.255.255.128":
			f.ipv4 = "[0,'192.0.2.4','255.255.255.128','192.0.2.2',7]"
		case "dhcp=1&dhcptm=7&gateway=192.0.2.2&ip=192.0.2.4&submask=255.255.255.128":
			f.ipv4 = "[1,'192.0.2.4','255.255.255.128','192.0.2.2',7]"
		default:
			http.Error(w, "unexpected management IPv4 form", http.StatusBadRequest)
		}
	case "GET /DS/PVLAN.js":
		fmt.Fprint(w, "var ds_PVEnable=0;\nvar ds_PVLANList=[];")
	case "GET /cgi/logout.cgi", "POST /cgi/logout.cgi":
		f.logouts++
	case "POST /cgi/dft_sel_port.cgi":
		if r.FormValue("searchport") != "0" {
			http.Error(w, "expected the all-port filter", http.StatusBadRequest)
			return
		}
		f.fdbPage = 1
	case "POST /cgi/changePage.cgi":
		page, err := strconv.Atoi(r.FormValue("pagenum"))
		if r.FormValue("portsel") != "0" || err != nil || page < 1 || page > len(f.fdbPages) {
			http.Error(w, "invalid MAC table page request", http.StatusBadRequest)
			return
		}
		f.fdbPage = page
	case "GET /DS/DFT.js":
		if f.fdbPage < 1 || f.fdbPage > len(f.fdbPages) {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, f.fdbPages[f.fdbPage-1])
	case "POST /cgi/IGMPSNState.cgi":
		f.writes++
		_ = r.ParseForm()
		values := r.PostForm["IGS"]
		if len(r.PostForm) != 1 || len(values) != 1 || (values[0] != "0" && values[0] != "1") {
			http.Error(w, "wrong IGMP global form", http.StatusBadRequest)
			return
		}
		if !f.ignoreWrite {
			f.diagnostics["/DS/IGMP.js"] = "var ds_IGMPSEn=" + values[0] + ";"
		}
		if f.otherChange {
			f.admin = 0
		}
		if f.trunkAfterWrite != "" {
			f.trunkList = f.trunkAfterWrite
		}
	case "POST /cgi/lbdpersys.cgi":
		f.writes++
		_ = r.ParseForm()
		enable := r.FormValue("lbdStatus")
		if (enable == "1" && r.PostForm.Encode() != "lbdInterval=5&lbdRecoverTime=60&lbdStatus=1") ||
			(enable == "0" && r.PostForm.Encode() != "lbdStatus=0") || (enable != "0" && enable != "1") {
			http.Error(w, "wrong loop global form", http.StatusBadRequest)
			return
		}
		if !f.ignoreWrite {
			f.diagnostics["/DS/LBD.js"] = strings.Replace(f.diagnostics["/DS/LBD.js"], "ds_LBDEn="+strconv.Itoa(1-int(enable[0]-'0')), "ds_LBDEn="+enable, 1)
		}
		if f.otherChange {
			f.admin = 0
		}
	case "POST /cgi/PortMirroring.cgi":
		f.writes++
		_ = r.ParseForm()
		switch r.PostForm.Encode() {
		case "SrcLst=00110&cEn=1&sMode=2&sTagP=5":
			if !f.ignoreWrite {
				f.diagnostics["/DS/Mirror.js"] = "var ds_MirrorEn=3; var ds_MirrTag=5; var ds_MirrSrc='00110';"
			}
			if f.trunkAfterWrite != "" {
				f.trunkList = f.trunkAfterWrite
			}
		case "SrcLst=&cEn=0&sMode=2&sTagP=5":
			f.diagnostics["/DS/Mirror.js"] = "var ds_MirrorEn=0; var ds_MirrTag=5; var ds_MirrSrc='00110';"
			if f.mirrorAfterDisable != "" {
				f.diagnostics["/DS/Mirror.js"] = f.mirrorAfterDisable
			}
		case "SrcLst=00110000&cEn=1&sMode=2&sTagP=8":
			f.diagnostics["/DS/Mirror.js"] = "var ds_MirrorEn=3; var ds_MirrTag=8; var ds_MirrSrc='00110000';"
		case "SrcLst=&cEn=0&sMode=2&sTagP=8":
			f.diagnostics["/DS/Mirror.js"] = "var ds_MirrorEn=0; var ds_MirrTag=8; var ds_MirrSrc='00110000';"
		default:
			http.Error(w, "wrong mirror settings form", http.StatusBadRequest)
		}
	case "POST /cgi/q_vlan_add_edit.cgi":
		f.writes++
		if r.FormValue("VID") != "20" || r.FormValue("mem") != "0000T"+strings.Repeat("0", f.portCount-5) {
			http.Error(w, "wrong native VLAN request", http.StatusBadRequest)
		} else if !f.ignoreWrite {
			f.member20, f.vlan20 = r.FormValue("mem"), r.FormValue("VName")
		}
	case "POST /cgi/q_vlan_del.cgi":
		f.writes++
		if r.FormValue("tag_id") != "20" {
			http.Error(w, "wrong VLAN to remove", http.StatusBadRequest)
		} else {
			f.member20 = ""
		}
	case "POST /cgi/q_vlan_set_pvid.cgi":
		f.writes++
		_ = r.ParseForm()
		values := r.PostForm["Pvid"]
		if len(values) != f.portCount {
			http.Error(w, "wrong PVID vector", http.StatusBadRequest)
			return
		}
		for p, value := range values {
			vid, err := strconv.Atoi(value)
			if err != nil || p != 4 && vid != f.pvids[p] {
				http.Error(w, "unrelated PVID change", http.StatusBadRequest)
				return
			}
			f.pvids[p] = vid
		}
	case "POST /cgi/set_port.cgi":
		f.writes++
		if r.FormValue("port_f") != "4" || r.FormValue("port_t") != "4" ||
			r.FormValue("speed") != "0" || r.FormValue("flow") != "1" || r.FormValue("desc") != " " {
			http.Error(w, "wrong native port request", http.StatusBadRequest)
			return
		}
		f.admin, _ = strconv.Atoi(r.FormValue("stats"))
		if f.otherChange {
			f.pvids[4] = 20
		}
	default:
		if body, ok := f.diagnostics[r.URL.Path]; r.Method == http.MethodGet && ok {
			fmt.Fprint(w, body)
			return
		}
		http.NotFound(w, r)
	}
}

func credentials(usernameRequired bool) (string, string, error) {
	if !usernameRequired {
		return "", "", errors.New("username must be requested")
	}
	return "admin", "test", nil
}

func openFixture(t *testing.T, target string) *switches.Connection {
	t.Helper()
	conn, err := Connect(t.Context(), target, true, credentials)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	return conn
}

func TestReadsExactStockProfiles(t *testing.T) {
	for _, ports := range []int{5, 8} {
		t.Run(strconv.Itoa(ports), func(t *testing.T) {
			f, target := newFixture(t, ports)
			conn := openFixture(t, target)
			if !conn.Draft || conn.Identity().Model != f.model || conn.Identity().Hardware != "V1.0R" ||
				conn.Identity().Firmware != "1.01.020" || conn.Identity().Boot != "1.00.004" ||
				conn.VLANWrite == nil || conn.InterfaceWrite == nil {
				t.Fatalf("unexpected connection identity or capabilities: %+v", conn)
			}
			status, err := conn.Status.PortStatus(t.Context())
			if err != nil || len(status) != ports || status[4].Port != "5" || *status[4].LinkUp ||
				!*status[0].LinkUp || status[0].Negotiated == "" {
				t.Fatalf("unexpected port inventory: %+v, %v", status, err)
			}
			pvids, err := conn.PortVLAN.PortVLANs(t.Context())
			if err != nil || len(pvids) != ports || pvids[4].PVID != 10 {
				t.Fatalf("unexpected PVID inventory: %+v, %v", pvids, err)
			}
			vlans, err := conn.VLAN.VLANs(t.Context())
			if err != nil || len(vlans) != 2 ||
				!slices.Equal(vlans[1].Untagged, []string{"5"}) || vlans[1].Tagged == nil {
				t.Fatalf("unexpected VLAN inventory: %+v, %v", vlans, err)
			}
			ip, err := conn.ManagementIPv4Read.ManagementIPv4(t.Context())
			if err != nil || ip.Mode != "static" || ip.Configured == nil ||
				ip.Configured.Address != "192.0.2.4/24" || ip.Interface != "Vlan1" {
				t.Fatalf("unexpected IPv4: %+v, %v", ip, err)
			}
			conn.Close()
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.logouts != 1 {
				t.Errorf("logout count = %d", f.logouts)
			}
		})
	}
}

func TestStockProfilesDoNotExposeRemoteSyslog(t *testing.T) {
	for _, ports := range []int{5, 8} {
		t.Run(strconv.Itoa(ports), func(t *testing.T) {
			f, target := newFixture(t, ports)
			conn := openFixture(t, target)
			if conn.FirmwareLimitations&switches.FirmwareSyslog == 0 || conn.SyslogRead != nil || conn.SyslogWrite != nil {
				t.Fatal("stock menu has no remote syslog collector")
			}
			request := switches.Mutation{Resource: "syslog", Action: "create", Syslog: &switches.SyslogIntent{Host: "192.0.2.10"}}
			for _, apply := range []bool{false, true} {
				if _, err := conn.Mutate(t.Context(), request, apply); !errors.Is(err, switches.ErrUnsupported) {
					t.Fatalf("apply=%t: remote syslog returned %v", apply, err)
				}
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.writes != 0 {
				t.Fatalf("remote syslog sent %d writes", f.writes)
			}
		})
	}
}

func TestLoginAndRevisionRejection(t *testing.T) {
	_, target := newFixture(t, 5)
	forbiddenCredentials := func(bool) (string, string, error) {
		t.Error("asked for credentials without recognizing an enabled profile")
		return "", "", nil
	}
	if _, err := Connect(webmgmt.WithVerifiedOnly(t.Context()), target, true, forbiddenCredentials); !errors.Is(err, switches.ErrNoMatch) {
		t.Fatalf("disabled profile: %v", err)
	}
	demo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, strings.ReplaceAll(stockLogin, `"login.cgi"`, `"index.html"`))
	}))
	t.Cleanup(demo.Close)
	if _, err := Connect(t.Context(), demo.URL, true, forbiddenCredentials); !errors.Is(err, switches.ErrNoMatch) {
		t.Fatalf("canned login: %v", err)
	}
	f, target := newFixture(t, 8)
	f.mu.Lock()
	f.noLogin = true
	f.mu.Unlock()
	if _, err := Connect(t.Context(), target, true, credentials); err == nil || errors.Is(err, switches.ErrNoMatch) {
		t.Fatalf("login rejection: %v", err)
	}
	f.mu.Lock()
	f.noLogin, f.firmware = false, "1.01.019"
	f.mu.Unlock()
	if _, err := Connect(t.Context(), target, true, credentials); !errors.Is(err, switches.ErrUnsupported) {
		t.Fatalf("authenticated revision mismatch: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.logins != 2 || f.logouts != 1 {
		t.Errorf("login/logout = %d/%d", f.logins, f.logouts)
	}
}

func TestNativeWriteRoundTrip(t *testing.T) {
	f, target := newFixture(t, 8)
	conn := openFixture(t, target)
	name, tagged := "video", []string{"5"}
	intent := switches.Mutation{Resource: "vlan", Action: "create", VLAN: &switches.VLANIntent{ID: 20, Name: &name, Tagged: &tagged}}
	check := func(intent switches.Mutation, apply, changed bool, wantWrites int) {
		t.Helper()
		got, err := conn.Mutate(t.Context(), intent, apply)
		if err != nil || got.Changed != changed {
			t.Fatalf("mutation = %+v, %v", got, err)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.writes != wantWrites {
			t.Fatalf("writes = %d, want %d", f.writes, wantWrites)
		}
	}
	check(intent, false, true, 0)
	check(intent, true, true, 1)
	intent.Action = "update"
	check(intent, true, false, 1)
	name = "video2"
	check(intent, true, true, 2)
	pvid := 20
	port := switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "5", PVID: &pvid}}
	check(port, true, true, 3)
	remove := switches.Mutation{Resource: "vlan", Action: "delete", VLAN: &switches.VLANIntent{ID: 20}}
	if _, err := conn.Mutate(t.Context(), remove, true); !errors.Is(err, switches.ErrConflict) {
		t.Fatalf("delete referenced PVID = %v", err)
	}
	pvid = 10
	check(port, true, true, 4)
	check(remove, true, true, 5)
	disabled := false
	port.Interface.PVID, port.Interface.Enabled = nil, &disabled
	check(port, true, true, 6)
}

func TestWriteGuardsAndUncertainty(t *testing.T) {
	tests := []struct {
		name   string
		change func(*fixture, *switches.VLANIntent)
		want   error
		writes int
	}{
		{"stale", func(_ *fixture, intent *switches.VLANIntent) { intent.Expected = &switches.VLAN{ID: 20, Name: "old"} }, switches.ErrConflict, 0},
		{"active link", func(f *fixture, _ *switches.VLANIntent) { f.link = 2 }, nil, 1},
		{"trunk member", func(f *fixture, _ *switches.VLANIntent) { f.trunkList = "['00011']" }, switches.ErrConflict, 0},
		{"management VLAN", func(_ *fixture, intent *switches.VLANIntent) { intent.ID = 1 }, switches.ErrConflict, 0},
		{"malformed baseline", func(f *fixture, _ *switches.VLANIntent) { f.malformedPorts = true }, switches.ErrUnsupported, 0},
		{"CGI acknowledgement without change", func(f *fixture, _ *switches.VLANIntent) { f.ignoreWrite = true }, switches.ErrApplyUncertain, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, target := newFixture(t, 5)
			conn := openFixture(t, target)
			name, tagged := "video", []string{"5"}
			intent := switches.VLANIntent{ID: 20, Name: &name, Tagged: &tagged}
			f.mu.Lock()
			tt.change(f, &intent)
			f.mu.Unlock()
			action := "create"
			if intent.ID == 1 {
				action = "update"
			}
			_, err := conn.Mutate(t.Context(), switches.Mutation{Resource: "vlan", Action: action, VLAN: &intent}, true)
			if !errors.Is(err, tt.want) {
				t.Fatalf("mutation error = %v, want %v", err, tt.want)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.writes != tt.writes {
				t.Fatalf("writes = %d, want %d", f.writes, tt.writes)
			}
		})
	}
}

func TestReadbackRejectsUnrelatedPortChange(t *testing.T) {
	f, target := newFixture(t, 5)
	f.mu.Lock()
	f.otherChange = true
	f.member20, f.vlan20 = "0000T", "video"
	f.mu.Unlock()
	conn := openFixture(t, target)
	disabled := false
	_, err := conn.Mutate(t.Context(), switches.Mutation{
		Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "5", Enabled: &disabled},
	}, true)
	if !errors.Is(err, switches.ErrApplyUncertain) {
		t.Fatalf("mutation = %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.writes != 1 || f.pvids[4] != 20 {
		t.Fatalf("writes = %d, port 5 PVID = %d", f.writes, f.pvids[4])
	}
}
