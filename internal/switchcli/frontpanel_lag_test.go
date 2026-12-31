package switchcli

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestFrontPanelLAGOneShotTPLink(t *testing.T) {
	t.Setenv("LANCONTROL_PASSWORD", "fixture-password")
	const loginForm = `<FORM id="form0" method="POST" name="submitForm" action="%s"><input name="username"><input name="password"></FORM>`
	const smartPortPage = `<script>var all_info = {
 state:[1,1,1,1,1,1,1,0,0,0], spd_cfg:[1,1,1,1,1,1,1,1,0,0],
 spd_act:[0,0,0,0,0,6,0,0,0,0], fc_cfg:[0,0,0,0,0,0,0,0,0,0], fc_act:[0,0,0,0,0,0,0,0,0,0],
 trunk_info:[0,0,0,0,0,2,2,0,0,0]};</script>`
	for _, tc := range []struct {
		model, public, login, logout, portPage string
		pages                                  map[string]string
		wantReads                              int
	}{
		{
			model: "TL-SG108E", public: `www.tp-link.com ` + strings.Replace(loginForm, "%s", "/logon.cgi", 1),
			login: `<script>var logonInfo = new Array(0, 0);</script>`, logout: "/Logout.htm",
			portPage: "/PortSettingRpm.htm", wantReads: 1,
			pages: map[string]string{
				"/SystemInfoRpm.htm": `<script>var info_ds = {hardwareStr:["TL-SG108E 4.0"],
 firmwareStr:["1.0.0 Build 20211021 Rel.58928"],macStr:["02:00:00:00:00:03"]};</script>`,
				"/PortSettingRpm.htm": smartPortPage,
			},
		},
		{
			model: "TL-SG208E", public: `www.tp-link.com logonInfo js/index.88854d62.js ` + strings.Replace(loginForm, "%s", "logon.cgi", 1),
			login: `<script>var allow = 1;</script><script>top.location.href="homepage.html"</script>`, logout: "/logout.cgi",
			portPage: "/sys_portsetting.html", wantReads: 2, // Connect qualification plus one overlay read.
		},
	} {
		t.Run(tc.model, func(t *testing.T) {
			pages := tc.pages
			if pages == nil {
				pages = make(map[string]string)
				for _, page := range []string{"sys_SystemInfoRpm.html", "sys_portsetting.html", "portCur.xml", "vlan_8021q.html", "vlanEntry.xml", "sys_Ipsetting.html"} {
					data, err := os.ReadFile(filepath.Join("..", "drivers", "switching", "tplinkeasymanaged", "testdata", "tl-sg208e", page))
					if err != nil {
						t.Fatal(err)
					}
					pages["/"+page] = string(data)
				}
			}
			var mu sync.Mutex
			reads := make(map[string]int)
			authenticated := false
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				path := r.URL.Path
				reads[path]++
				switch path {
				case "/login.cgi":
					http.NotFound(w, r) // Earlier HRUI family probe.
				case "/":
					io.WriteString(w, tc.public)
				case "/logon.cgi":
					if r.Method != http.MethodPost || r.ParseForm() != nil ||
						r.PostForm.Get("username") != "fixture-user" || r.PostForm.Get("password") != "fixture-password" {
						t.Error("invalid fixture login")
						http.Error(w, "login rejected", http.StatusUnauthorized)
						return
					}
					if tc.model == "TL-SG208E" {
						http.SetCookie(w, &http.Cookie{Name: "Cookies", Value: "fixture-session"})
					}
					authenticated = true
					io.WriteString(w, tc.login)
				default:
					if !authenticated || r.Method != http.MethodGet {
						t.Errorf("unexpected unauthenticated or non-read request to %s", path)
						http.Error(w, "rejected", http.StatusUnauthorized)
						return
					}
					if path == tc.logout {
						authenticated = false
						return
					}
					body, ok := pages[path]
					if !ok {
						t.Errorf("unexpected native request to %s", path)
						http.NotFound(w, r)
						return
					}
					if path == "/sys_portsetting.html" && reads[path] > 1 {
						// The post-connect read must see the newer association.
						body = strings.Replace(body, "trunk_info:[0,0,0,0,0,0,0,0,]", "trunk_info:[0,0,0,0,0,0,2,2,]", 1)
					}
					io.WriteString(w, body)
				}
			}))
			defer server.Close()
			var out, stderr bytes.Buffer
			args := []string{"command", "--host", server.URL, "--username", "fixture-user", "show", "visual", "lagg"}
			if err := run(t.Context(), args, nil, &out, &stderr); err != nil {
				t.Fatalf("show visual lagg: %v (%s)", err, stderr.String())
			}
			if text := out.String(); !strings.Contains(text, tc.model) || strings.Count(text, "▌  2 ▐") != 2 {
				t.Fatalf("expected model and two members of group 2:\n%s", text)
			}
			mu.Lock()
			defer mu.Unlock()
			if reads[tc.portPage] != tc.wantReads || reads["/logon.cgi"] != 1 || reads[tc.logout] != 1 {
				t.Errorf("native requests = %v; want %d port reads, one login and one logout", reads, tc.wantReads)
			}
			if tc.model == "TL-SG208E" && (reads["/portCur.xml"] != 2 || reads["/vlan_8021q.html"] != 2 ||
				reads["/vlanEntry.xml"] != 2 || reads["/sys_Ipsetting.html"] != 2 || reads["/sys_SystemInfoRpm.html"] != 1) {
				t.Errorf("native requests = %v; want complete qualification and exactly one fresh snapshot", reads)
			}
		})
	}
}

func TestFrontPanelLAGOneShotTRENDnetRPC(t *testing.T) {
	t.Setenv("LANCONTROL_PASSWORD", "fixture-password")
	for _, tc := range []struct {
		name, right, wantLegend string
	}{
		{"matching member descriptions", "right lag.desc-NAS bundle", "1: NAS bundle"},
		{"conflicting member descriptions", "right lag.desc-Other bundle", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newAPITRENDnet(t)
			fixture.lagDescriptions = map[int]string{
				1: "Unrelated physical port", 2: "left lag.desc-NAS bundle", 3: tc.right,
			}
			server := httptest.NewServer(fixture)
			defer server.Close()
			var out, stderr bytes.Buffer
			args := []string{"command", "--host", server.URL, "--username", "admin", "show", "visual", "lagg"}
			if err := run(t.Context(), args, nil, &out, &stderr); err != nil {
				t.Fatalf("show visual lagg: %v (%s)", err, stderr.String())
			}
			text := out.String()
			// Ports 2 and 3 are configured; only port 2 forwards. The
			// canonical group ID is 1, while its description row uses po1.
			if !strings.Contains(text, " Visual-LAG ") || strings.Count(text, "▌  1 ▐") != 2 ||
				!strings.Contains(text, "▌    ▐ ▌  1 ▐") || strings.Contains(text, "po1") {
				t.Errorf("expected canonical ID in both member jacks and a blank ungrouped jack:\n%s", text)
			}
			if tc.wantLegend != "" && !strings.Contains(text, tc.wantLegend) {
				t.Errorf("missing %q:\n%s", tc.wantLegend, text)
			}
			if (tc.wantLegend == "" && strings.Contains(text, "bundle")) || strings.Contains(text, "Unrelated physical port") {
				t.Errorf("unexpected LAG description:\n%s", text)
			}
			if fixture.writeCount() != 0 {
				t.Fatal("visual read attempted a write")
			}
		})
	}
}

func TestFrontPanelLAGUsesDescriptionRatherThanGroupName(t *testing.T) {
	var out bytes.Buffer
	dev := testLAGDescriptions{}
	c := console{out: &out, device: &switches.Connection{
		Session: testPanelGS308T{}, Services: switches.Services{
			Status: testPortDescriptions{{Port: "g1"}, {Port: "g2"}},
			LAG:    dev, InterfaceDescRead: dev,
		},
	}}
	if err := c.execute(t.Context(), strings.Fields("show visual lagg")); err != nil {
		t.Fatal(err)
	}
	if text := out.String(); !strings.Contains(text, `l1: Lab "Backup"`) ||
		!strings.Contains(text, "▌ l1 ▐ ▌    ▐") || strings.Contains(text, "labgroup") {
		t.Fatalf("expected the native description and canonical ID:\n%s", text)
	}
}

type testPanelLAGs []switches.LAG

func (lags testPanelLAGs) LinkAggregation(context.Context) ([]switches.LAG, error) {
	return lags, nil
}

func TestFrontPanelLAGKeepsLongIDsWithoutDescriptions(t *testing.T) {
	var out bytes.Buffer
	c := console{out: &out, device: &switches.Connection{
		Session: testReadOnlySwitch{}, Services: switches.Services{
			Status: testPortDescriptions{{Port: "1"}, {Port: "2", LinkUp: new(true), Negotiated: "1G"}, {Port: "3"}},
			LAG: testPanelLAGs{
				{ID: "Trunk1", Members: []string{"1", "3"}, Name: "native name"},
				{ID: "Trunk2", Name: "empty slot", ActiveMembers: []string{"2"}},
			},
		},
	}}
	if err := c.execute(t.Context(), strings.Fields("show visual lagg")); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	if !strings.Contains(text, "▌Trunk1▐ ▌    ▐ ▌Trunk1▐") ||
		strings.Count(text, "Trunk1") != 3 || strings.Contains(text, "Trunk2") ||
		strings.Contains(text, "native name") {
		t.Fatalf("expected full IDs for configured members and an ID-only legend:\n%s", text)
	}
}
