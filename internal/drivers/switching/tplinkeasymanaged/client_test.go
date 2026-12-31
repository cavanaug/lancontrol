package tplinkeasymanaged

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const stockLogin = `<script>
var logonInfo=new Array(0,0,0);
var login='<FORM id="form0" method="POST" name="submitForm"  action="logon.cgi">
<input name="username"><input name="password"></FORM>';
</script><a href="http://www.tp-link.com/en/"></a><script src="js/index.88854d62.js"></script>`

const omadaLogin = `<script>
var logonInfo=new Array(0,0,0);
var encryption = "js/libs/jsencrypt.min.js";
var login='<FORM id="form0" method="POST" name="submitForm"  action="logon.cgi">
<input name="username"><input id="displayPassword"><input name="password"></FORM>';
</script><a href="https://www.omadanetworks.com/en/"></a>`

type attemptedForm struct {
	path   string
	values url.Values
}

type loopback struct {
	mu        sync.Mutex
	t         *testing.T
	pages     fstest.MapFS
	login     string
	allow     int
	ambiguous bool
	cookie    bool
	logouts   int
	requests  int
	writes    []attemptedForm
	intercept func(*http.Request) bool
	apply     func(string, url.Values)
}

func newLoopback(t *testing.T) *loopback {
	t.Helper()
	return &loopback{
		t: t, login: stockLogin, allow: 1, cookie: true,
		pages: fixturePages(t, "TL-SG208E", "1.0", "1.0.1 Build 20250609 Rel.75246", 8, 2, false),
	}
}

func (f *loopback) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests++
	switch r.URL.Path {
	case "/":
		fmt.Fprint(w, f.login)
	case "/logon.cgi":
		if r.Method != http.MethodPost || r.URL.RawQuery != "" || r.ParseForm() != nil || !reflect.DeepEqual(r.PostForm,
			url.Values{"username": {"fixture-user"}, "password": {"fixture-password"}, "logon": {"Login"}}) {
			f.t.Errorf("wrong login form: %v %s %v", r.Method, r.URL, r.PostForm)
		}
		if f.cookie {
			http.SetCookie(w, &http.Cookie{Name: "Cookies", Value: "fixture-session", HttpOnly: f.login == omadaLogin})
		}
		fmt.Fprintf(w, `<script>var allow = %d;</script><script>function redirect(){1===allow?top.location.href="homepage.html":2===allow?top.location.href="resetpwd.html":top.location.href="index.html"}</script>`, f.allow)
		if f.ambiguous {
			fmt.Fprint(w, `<script>var allow = 0;</script>`)
		}
	default:
		session, err := r.Cookie("Cookies")
		if err != nil || session.Value != "fixture-session" {
			http.Error(w, "expected session cookie", http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/logout.cgi" {
			f.logouts++
			wantQuery := "Cookies=fixture-session"
			if f.login == omadaLogin {
				wantQuery = ""
			}
			if r.Method != http.MethodGet || r.URL.RawQuery != wantQuery {
				f.t.Errorf("wrong logout request: method %s, query present %t", r.Method, r.URL.RawQuery != "")
			}
			return
		}
		if f.intercept != nil && f.intercept(r) {
			http.Error(w, "fixture response failure", http.StatusServiceUnavailable)
			return
		}
		if r.Method != http.MethodGet {
			f.t.Errorf("unexpected method %s for %s", r.Method, r.URL.Path)
		}
		if strings.HasSuffix(r.URL.Path, ".cgi") {
			form := attemptedForm{path: r.URL.Path, values: r.URL.Query()}
			f.writes = append(f.writes, form)
			if f.apply != nil {
				f.apply(form.path, form.values)
			}
			return
		}
		page := f.pages[strings.TrimPrefix(r.URL.Path, "/")]
		if page == nil {
			http.NotFound(w, r)
			return
		}
		w.Write(page.Data)
	}
}

func credentials(required bool) (string, string, error) {
	if !required {
		return "", "", fmt.Errorf("TP-Link credentials should require a username")
	}
	return "fixture-user", "fixture-password", nil
}

func TestSystemInfoReadsCurrentAuthenticatedSummary(t *testing.T) {
	fixture := newLoopback(t)
	server := httptest.NewServer(fixture)
	defer server.Close()
	conn, err := Connect(t.Context(), server.URL, true, credentials)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if !conn.Draft || conn.SystemInfoRead == nil || conn.SystemSettingsWrite != nil {
		t.Fatalf("unexpected system services: %+v", conn.Services)
	}
	fixture.mu.Lock()
	page := fixture.pages[infoPage]
	page.Data = []byte(strings.NewReplacer(`sysnameStr:["fixture"]`, `sysnameStr:["Lab Switch"]`,
		`macStr:["02:00:00:00:00:01"]`, `macStr:["02:00:00:00:00:01"],serialNum:["FIXTURE00001"]`).Replace(string(page.Data)))
	fixture.mu.Unlock()
	name := "Lab Switch"
	want := switches.SystemInfo{
		Settings: &switches.SystemSettings{Name: &name},
		BaseMAC:  "02:00:00:00:00:01", SerialNumber: "FIXTURE00001",
	}
	info, err := conn.SystemInfoRead.SystemInfo(t.Context())
	if err != nil || !reflect.DeepEqual(info, want) {
		t.Fatalf("system info = %+v, %v; want %+v", info, err, want)
	}
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if len(fixture.writes) != 0 {
		t.Fatal("system info read performed a write")
	}
}

func TestInventoryViewsShareNativeSnapshot(t *testing.T) {
	f := newLoopback(t)
	srv := httptest.NewServer(f)
	defer srv.Close()
	conn, err := Connect(t.Context(), srv.URL, true, credentials)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	requests := func() int {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.requests
	}
	for range 2 {
		ctx := readsnapshot.Scope(t.Context())
		before := requests()
		if inv, err := conn.Inventory.Inventory(ctx); err != nil || len(inv.Interfaces) != 8 || requests() == before {
			t.Fatalf("did not load inventory: %+v, %v", inv, err)
		}
		loaded := requests()
		if status, err := conn.Status.PortStatus(ctx); err != nil || len(status) != 8 || requests() != loaded {
			t.Fatalf("port status did not reuse inventory: %d rows, %d extra requests, %v", len(status), requests()-loaded, err)
		}
	}
}

func TestNativeDraftAuthentication(t *testing.T) {
	for _, test := range []struct {
		name            string
		verifiedOnly    bool
		configure       func(*loopback)
		prompt, success bool
		noMatch         bool
		unsupported     bool
		logout          int
	}{
		{name: "verified only", verifiedOnly: true, noMatch: true},
		{name: "demo", noMatch: true, configure: func(f *loopback) {
			f.login = strings.NewReplacer(`method="POST"`, `method="GET"`, `action="logon.cgi"`, `action="homepage.html"`).Replace(stockLogin)
		}},
		{name: "bad credentials", prompt: true, configure: func(f *loopback) { f.allow = 0 }},
		{name: "password setup", prompt: true, configure: func(f *loopback) { f.allow = 2 }},
		{name: "missing cookie", prompt: true, configure: func(f *loopback) { f.cookie = false }},
		{name: "ambiguous login result", prompt: true, configure: func(f *loopback) { f.ambiguous = true }},
		{name: "Omada HTTP", unsupported: true, configure: func(f *loopback) { f.login = omadaLogin }},
		{name: "unqualified captured model", prompt: true, unsupported: true, logout: 1, configure: func(f *loopback) {
			f.pages["sys_SystemInfoRpm.html"].Data = []byte(strings.ReplaceAll(string(f.pages["sys_SystemInfoRpm.html"].Data), "TL-SG208E", "TL-SG108E"))
		}},
		{name: "qualified", prompt: true, success: true, logout: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := t.Context()
			if test.verifiedOnly {
				ctx = webmgmt.WithVerifiedOnly(ctx)
			}
			fixture := newLoopback(t)
			if test.configure != nil {
				test.configure(fixture)
			}
			server := httptest.NewServer(fixture)
			defer server.Close()
			prompted := false
			conn, err := Connect(ctx, server.URL, true, func(required bool) (string, string, error) {
				prompted = true
				return credentials(required)
			})
			if prompted != test.prompt || (err == nil) != test.success ||
				errors.Is(err, switches.ErrNoMatch) != test.noMatch || errors.Is(err, switches.ErrUnsupported) != test.unsupported {
				t.Fatalf("prompted = %v, connection = %v, error = %v", prompted, conn, err)
			}
			if conn != nil {
				if !conn.Draft || conn.VLANWrite == nil || conn.InterfaceWrite == nil || conn.VLANEdit == nil {
					t.Fatal("default draft capabilities were not qualified correctly")
				}
				inventory, err := conn.Inventory.Inventory(t.Context())
				if err != nil || len(inventory.Interfaces) != 8 {
					t.Errorf("inventory = %+v, error = %v", inventory, err)
				}
				conn.Close()
				conn.Close()
			}
			fixture.mu.Lock()
			defer fixture.mu.Unlock()
			if fixture.logouts != test.logout || test.verifiedOnly && fixture.requests != 0 {
				t.Fatalf("requests = %d, logouts = %d", fixture.requests, fixture.logouts)
			}
		})
	}
}

func TestNativeOmadaHTTPSProfiles(t *testing.T) {
	for _, test := range []struct {
		model, firmware string
		ports           int
		unsupported     bool
	}{
		{"ES205G", "2.0.0 Build 20260421 Rel.25651", 5, false},
		{"ES208G", "2.0.0 Build 20260421 Rel.25651", 8, false},
		{"ES208GP", "2.0.0 Build 20260516 Rel.11815", 8, false},
		{"unqualified Omada", "2.0.0 Build 20260421 Rel.25651", 8, true},
	} {
		t.Run(test.model, func(t *testing.T) {
			fixture := newLoopback(t)
			fixture.login = omadaLogin
			fixture.pages = fixturePages(t, test.model, "2.0", test.firmware, test.ports, 2, true)
			summary := fixture.pages[infoPage]
			summary.Data = []byte(strings.Replace(string(summary.Data), "};", `,serialNum:["AGILE00001"]};`, 1))
			fixture.pages[igmpPage] = &fstest.MapFile{Data: []byte(`<script>
var igmp_ds={state:1,fastleaveState:0,suppressionState:0,rstic:0,rdyna:0,vlanState:2,count:128};
var fast_leave = [1` + strings.Repeat(",0", test.ports-1) + `];</script>`)}
			fixture.pages[groupsPage] = &fstest.MapFile{
				Data: []byte(fmt.Sprintf("0;16;0xef010203,42,0x%x&;1;1", (1<<test.ports)|2)),
			}
			server := httptest.NewTLSServer(fixture)
			defer server.Close()
			previousTransport := http.DefaultTransport
			http.DefaultTransport = server.Client().Transport
			defer func() { http.DefaultTransport = previousTransport }()
			conn, err := Connect(t.Context(), server.URL, false, credentials)
			t.Cleanup(func() {
				fixture.mu.Lock()
				defer fixture.mu.Unlock()
				if fixture.logouts != 1 {
					t.Errorf("logout count = %d, want 1", fixture.logouts)
				}
			})
			if test.unsupported {
				if conn != nil || !errors.Is(err, switches.ErrUnsupported) {
					t.Fatalf("unqualified Omada: connection = %v, error = %v", conn, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if conn.Identity().Model != test.model || !conn.Draft || conn.VLANWrite == nil || conn.InterfaceWrite == nil ||
				conn.VLANEdit == nil || conn.PortEdit == nil || conn.ManagementIPv4Plan != nil {
				t.Fatalf("wrong draft services for %s: %+v", test.model, conn.Services)
			}
			if conn.SystemInfoRead == nil || conn.SystemSettingsWrite != nil {
				t.Fatalf("unexpected Agile system services: %+v", conn.Services)
			}
			info, err := conn.SystemInfoRead.SystemInfo(t.Context())
			name := "fixture"
			want := switches.SystemInfo{Settings: &switches.SystemSettings{Name: &name}, BaseMAC: "02:00:00:00:00:01", SerialNumber: "AGILE00001"}
			if err != nil || !reflect.DeepEqual(info, want) {
				t.Fatalf("system info = %+v, %v; want %+v", info, err, want)
			}
			ports, err := conn.Status.PortStatus(t.Context())
			if err != nil || len(ports) != test.ports || ports[0].Description == nil {
				t.Fatalf("ports = %+v, error = %v", ports, err)
			}
			if conn.IGMPFastLeaveRead == nil {
				t.Fatal("qualified Agile profile did not expose per-port fast leave")
			}
			fastLeave, err := conn.IGMPFastLeaveRead.IGMPFastLeave(t.Context())
			if err != nil || len(fastLeave) != test.ports ||
				fastLeave[0] != (switches.MulticastFastLeave{Port: "1", Enabled: true}) ||
				fastLeave[1] != (switches.MulticastFastLeave{Port: "2", Enabled: false}) {
				t.Fatalf("per-port fast leave = %+v, %v", fastLeave, err)
			}
			groups, err := conn.IGMPGroupsRead.IGMPGroups(t.Context())
			wantGroups := []switches.MulticastGroup{
				{Address: "239.1.2.3", VLAN: 42, Port: "1"},
				{Address: "239.1.2.3", VLAN: 42, Port: fmt.Sprint(test.ports)},
			}
			if err != nil || !reflect.DeepEqual(groups, wantGroups) {
				t.Fatalf("IGMP groups = %+v, %v; want %+v", groups, err, wantGroups)
			}
		})
	}
}

func TestNativeLoopProtectionReadsCurrentPortStates(t *testing.T) {
	fixture := newLoopback(t)
	fixture.pages[loopPage] = &fstest.MapFile{Data: []byte(`<script>
var lpEn=[1]; var portState = [0,0,0,0,0,0,0,0];</script>`)}
	server := httptest.NewServer(fixture)
	defer server.Close()
	conn, err := Connect(t.Context(), server.URL, true, credentials)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if conn.Loop == nil {
		t.Fatal("qualified TL-SG208E did not expose loop protection")
	}

	// Change the observations after login to exercise the operational read.
	fixture.replace(loopPage, "portState = [0,0,0,", "portState = [0,1,2,")
	want := switches.LoopStatus{Mode: "enabled", Ports: []switches.LoopPortStatus{
		{Port: "1", State: "clear"},
		{Port: "2", State: "blocked"},
		{Port: "3", State: "loop-detected"},
		{Port: "4", State: "clear"},
		{Port: "5", State: "clear"},
		{Port: "6", State: "clear"},
		{Port: "7", State: "clear"},
		{Port: "8", State: "clear"},
	}}
	got, err := conn.Loop.LoopProtection(t.Context())
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("loop protection = %+v, error = %v; want %+v", got, err, want)
	}

	fixture.replace(loopPage, "portState = [0,1,2,", "portState = [0,1,3,")
	got, err = conn.Loop.LoopProtection(t.Context())
	if err == nil || len(got.Ports) != 0 {
		t.Fatalf("read accepted unknown loop state: %+v, error = %v", got, err)
	}
}

func TestNativeLoopProtectionOnTLSG208PE(t *testing.T) {
	fixture := newLoopback(t)
	fixture.pages = fixturePages(t, "TL-SG208PE", "1.0", "1.0.0 Build 20250610 Rel.54994", 8, 2, false)
	fixture.pages[loopPage] = &fstest.MapFile{Data: []byte(`<script>
var lpEn=[0]; var portState=[0,0,0,0,0,0,0,0];</script>`)}
	server := httptest.NewServer(fixture)
	defer server.Close()
	conn, err := Connect(t.Context(), server.URL, true, credentials)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if conn.Loop == nil {
		t.Fatal("qualified TL-SG208PE did not expose loop protection")
	}
	status, err := conn.Loop.LoopProtection(t.Context())
	if err != nil || status.Mode != "disabled" || len(status.Ports) != 8 {
		t.Fatalf("TL-SG208PE loop protection = %+v, %v", status, err)
	}
}

func TestNativeWriteRejectsLoopProtectedPorts(t *testing.T) {
	for _, test := range []struct {
		name, state string
	}{
		{"blocked", "1"},
		{"looping", "2"},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newLoopback(t)
			fixture.replace(portPage, "portState = [0,0,", "portState = [0,"+test.state+",")
			server := httptest.NewServer(fixture)
			defer server.Close()
			conn, err := Connect(t.Context(), server.URL, true, credentials)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()

			disabled := false
			request := switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "2", Enabled: &disabled}}
			for _, apply := range []bool{false, true} {
				if _, err := conn.Mutate(t.Context(), request, apply); !errors.Is(err, switches.ErrConflict) || len(fixture.forms()) != 0 {
					t.Errorf("apply %t: error = %v, writes = %v", apply, err, fixture.forms())
				}
			}
		})
	}
}

func TestNativeWriteRequiresUnicastDeviceMAC(t *testing.T) {
	for _, address := range []string{"00:00:00:00:00:00", "01:00:00:00:00:01", "ff:ff:ff:ff:ff:ff", "02:00:00:00:00:00:00:01"} {
		t.Run(address, func(t *testing.T) {
			fixture := newLoopback(t)
			fixture.replace(infoPage, "02:00:00:00:00:01", address)
			server := httptest.NewServer(fixture)
			defer server.Close()
			conn, err := Connect(t.Context(), server.URL, true, credentials)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if conn.VLANWrite != nil || conn.InterfaceWrite != nil || conn.VLANEdit != nil || conn.PortEdit != nil {
				t.Error("invalid device MAC enabled writes")
			}
			if _, err := conn.Inventory.Inventory(t.Context()); err != nil {
				t.Errorf("invalid device MAC prevented reads: %v", err)
			}
		})
	}
}

func TestNativeWriteComparesManagementConfiguration(t *testing.T) {
	for _, test := range []struct {
		name, mode, autoDNS string
		change              []string
		afterWrite          bool
		want                error
	}{
		{"DHCP lease changes before write", "1", "1",
			[]string{"192.0.2.30", "192.0.2.31", "192.0.2.1", "192.0.2.2", "198.51.100.1", "198.51.100.2"}, false, nil},
		{"DHCP lease changes during readback", "1", "1",
			[]string{"192.0.2.30", "192.0.2.31", "192.0.2.1", "192.0.2.2", "198.51.100.1", "198.51.100.2"}, true, nil},
		{"manual DNS changes", "1", "0", []string{"198.51.100.1", "198.51.100.2"}, false, switches.ErrConflict},
		{"DNS policy changes", "1", "1", []string{"autodnsstate:1", "autodnsstate:0"}, false, switches.ErrConflict},
		{"management mode changes", "1", "0", []string{"state:1", "state:0"}, false, switches.ErrConflict},
		{"static address changes", "0", "0", []string{"192.0.2.30", "192.0.2.31"}, false, switches.ErrConflict},
		{"static gateway changes during readback", "0", "0", []string{"192.0.2.1", "192.0.2.2"}, true, switches.ErrApplyUncertain},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newLoopback(t)
			fixture.pages[ipPage].Data = fmt.Appendf(nil, `<script>var ip_ds={state:%s,vlan:1,maxVlan:4094,autodnsstate:%s,
				ipStr:['192.0.2.30'],netmaskStr:['255.255.255.0'],gatewayStr:['192.0.2.1'],dnsStr:['198.51.100.1']};</script>`,
				test.mode, test.autoDNS)
			alterManagement := func() {
				for i := 0; i < len(test.change); i += 2 {
					fixture.replace(ipPage, test.change[i], test.change[i+1])
				}
			}
			var managementReads int
			fixture.intercept = func(r *http.Request) bool {
				if r.URL.Path == "/"+ipPage {
					managementReads++
					if managementReads == 3 && !test.afterWrite {
						alterManagement()
					}
				}
				return false
			}
			fixture.apply = func(string, url.Values) {
				fixture.replace(portPage, "state:[1,", "state:[0,")
				if test.afterWrite {
					alterManagement()
				}
			}
			server := httptest.NewServer(fixture)
			defer server.Close()
			conn, err := Connect(t.Context(), server.URL, true, credentials)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()

			disabled := false
			request := switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "1", Enabled: &disabled}}
			result, err := conn.Mutate(t.Context(), request, true)
			wantWrites := 1
			if test.want == switches.ErrConflict {
				wantWrites = 0
			}
			if !errors.Is(err, test.want) || (test.want == nil && !result.Changed) || len(fixture.forms()) != wantWrites {
				t.Fatalf("result = %+v, error = %v, writes = %v; want error %v and %d writes", result, err, fixture.forms(), test.want, wantWrites)
			}
		})
	}
}

func TestNativeWriteContract(t *testing.T) {
	fixture := newLoopback(t)
	fixture.apply = func(path string, fields url.Values) {
		switch {
		case path == "/qvlanSet.cgi" && fields.Get("action") == "add":
			fixture.replace("vlan_8021q.html", "count:1", "count:2")
			fixture.replace("vlanEntry.xml", "510;", "510;2,40,Guest,0,0,2;")
		case path == "/qvlanSet.cgi" && fields.Get("action") == "mod":
			fixture.replace("vlanEntry.xml", "2,40,Guest,0,0,2;", "2,40,Guest,0,4,2;")
		case path == "/qvlanPvidSet.cgi" && fields.Get("vid") == "40":
			fixture.replace("vlan_8021q.html", "pvids = [1,", "pvids = [40,")
		case path == "/qvlanPvidSet.cgi" && fields.Get("vid") == "1":
			fixture.replace("vlan_8021q.html", "pvids = [40,", "pvids = [1,")
		case path == "/port_setting.cgi":
			fixture.replace("sys_portsetting.html", "state:[1,", "state:[0,")
		case path == "/qvlanSet.cgi" && fields.Get("action") == "del":
			fixture.replace("vlan_8021q.html", "count:2", "count:1")
			fixture.replace("vlanEntry.xml", "2,40,Guest,0,4,2;", "")
		default:
			t.Errorf("unexpected fixture mutation %s %v", path, fields)
		}
	}
	server := httptest.NewServer(fixture)
	defer server.Close()
	conn, err := Connect(t.Context(), server.URL, true, credentials)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	name, port1, port2 := "Guest", []string{"1"}, []string{"2"}
	pvid40, pvid1, disabled := 40, 1, false
	absent := switches.VLAN{}
	create := switches.Mutation{Resource: "vlan", Action: "create", VLAN: &switches.VLANIntent{ID: 40, Name: &name, Untagged: &port1, Expected: &absent}}
	addTagged := switches.Mutation{Resource: "vlan", Action: "update", VLAN: &switches.VLANIntent{ID: 40, Tagged: &port2}}
	editPort := switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "1", PVID: &pvid40, Enabled: &disabled}}
	resetPVID := switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "1", PVID: &pvid1}}
	remove := switches.Mutation{Resource: "vlan", Action: "delete", VLAN: &switches.VLANIntent{ID: 40}}
	if result, err := conn.Mutate(t.Context(), create, false); err != nil || !result.Changed || len(fixture.forms()) != 0 {
		t.Fatalf("plan wrote or failed: %+v, %v, %v", result, err, fixture.forms())
	}
	for _, mutation := range []switches.Mutation{create, addTagged, editPort} {
		if result, err := conn.Mutate(t.Context(), mutation, true); err != nil || !result.Changed {
			t.Fatalf("apply %s: %+v, %v", mutation.Resource, result, err)
		}
	}
	if result, err := conn.Mutate(t.Context(), editPort, true); err != nil || result.Changed || len(fixture.forms()) != 4 {
		t.Fatalf("no-op did not stay local: %+v, %v, %v", result, err, fixture.forms())
	}
	expectedStale := switches.PortVLAN{Port: "1", PVID: 1}
	stale := switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "1", PVID: &pvid1, Expected: &expectedStale}}
	for _, mutation := range []switches.Mutation{remove, stale} {
		if _, err := conn.Mutate(t.Context(), mutation, true); !errors.Is(err, switches.ErrConflict) || len(fixture.forms()) != 4 {
			t.Fatalf("unsafe or stale write reached fixture: %v, %v", err, fixture.forms())
		}
	}
	for _, mutation := range []switches.Mutation{resetPVID, remove} {
		if result, err := conn.Mutate(t.Context(), mutation, true); err != nil || !result.Changed {
			t.Fatalf("cleanup %s: %+v, %v", mutation.Resource, result, err)
		}
	}
	want := []attemptedForm{
		{"/qvlanSet.cgi", url.Values{"action": {"add"}, "vid": {"40"}, "vidx": {"2"}, "name": {"Guest"}, "untagMbrs": {"2"}, "tagMbrs": {"0"}}},
		{"/qvlanSet.cgi", url.Values{"action": {"mod"}, "vid": {"40"}, "vidx": {"2"}, "untagMbrs": {"2"}, "tagMbrs": {"4"}, "addPbmp": {"4"}, "delPbmp": {"0"}, "changePcnt": {"1"}}},
		{"/qvlanPvidSet.cgi", url.Values{"vid": {"40"}, "ingressCheck": {"1"}, "changePbmp": {"2"}, "changePcnt": {"1"}}},
		{"/port_setting.cgi", url.Values{"port_bit": {"1"}, "state": {"0"}}},
		{"/qvlanPvidSet.cgi", url.Values{"vid": {"1"}, "ingressCheck": {"1"}, "changePbmp": {"2"}, "changePcnt": {"1"}}},
		{"/qvlanSet.cgi", url.Values{"action": {"del"}, "vid": {"40"}, "vidx": {"2"}, "untagMbrs": {"2"}, "tagMbrs": {"4"}}},
	}
	if got := fixture.forms(); !reflect.DeepEqual(got, want) {
		t.Fatalf("native form sequence = %v, want %v", got, want)
	}
}

func TestNativeWriteUncertainWhenReadbackDiffers(t *testing.T) {
	fixture := newLoopback(t)
	server := httptest.NewServer(fixture)
	defer server.Close()
	conn, err := Connect(t.Context(), server.URL, true, credentials)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	disabled := false
	request := switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "1", Enabled: &disabled}}
	if _, err := conn.Mutate(t.Context(), request, true); !errors.Is(err, switches.ErrApplyUncertain) || len(fixture.forms()) != 1 {
		t.Fatalf("acknowledged but unchanged write = %v, forms = %v", err, fixture.forms())
	}
}

func TestNativeWriteAllowsLinkThatComesUpDuringApply(t *testing.T) {
	fixture := newLoopback(t)
	fixture.replace("vlan_8021q.html", "vlan_info:[],count:1", "vlan_info:[],count:2")
	fixture.replace("vlanEntry.xml", "510;", "510;2,40,Guest,0,0,2;")
	fixture.apply = func(path string, fields url.Values) {
		switch {
		case path == "/qvlanPvidSet.cgi" && fields.Get("vid") == "40":
			fixture.replace("vlan_8021q.html", "pvids = [1,", "pvids = [40,")
			fixture.replace("portCur.xml", "0,0,0,0,0,0,0,1,&", "1,0,0,0,0,0,0,1,&")
		case path == "/port_setting.cgi" && fields.Get("state") == "0":
			fixture.replace("sys_portsetting.html", "state:[1,", "state:[0,")
			fixture.replace("portCur.xml", "1,0,0,0,0,0,0,1,&", "0,0,0,0,0,0,0,1,&")
		default:
			t.Errorf("unexpected write: %s %v", path, fields)
		}
	}
	server := httptest.NewServer(fixture)
	defer server.Close()
	conn, err := Connect(t.Context(), server.URL, true, credentials)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	disabled, pvid := false, 40
	request := switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "1", PVID: &pvid, Enabled: &disabled}}
	if _, err := conn.Mutate(t.Context(), request, true); err != nil || len(fixture.forms()) != 2 {
		t.Fatalf("multi-step change = %v, forms = %v", err, fixture.forms())
	}
}

func (f *loopback) replace(page, from, to string) {
	old := string(f.pages[page].Data)
	updated := strings.Replace(old, from, to, 1)
	if updated == old {
		f.t.Errorf("fixture does not contain %q in %s", from, page)
	}
	f.pages[page].Data = []byte(updated)
}

func (f *loopback) forms() []attemptedForm {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]attemptedForm(nil), f.writes...)
}
