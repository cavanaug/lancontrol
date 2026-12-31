package lancli

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/cavanaug/lancontrol/internal/shellio"
)

func TestOneShotVLANShortcuts(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("LANCONTROL_PASSWORD", "fixture-password")
	for _, tc := range []struct {
		name          string
		command       []string
		before, after easySmartVLANState
		change        string
	}{
		{"enable", []string{"vlan", "dot1q", "enable"}, easySmartVLANState{}, easySmartVLANState{mode: 1}, `"mode":"802.1q"`},
		{"disable", []string{"vlan", "dot1q", "disable"}, easySmartVLANState{mode: 1}, easySmartVLANState{}, `"mode":"none"`},
		{"rename", []string{"vlan", "rename", "42", "New_Lab"}, easySmartVLANState{1, "Old_Lab"}, easySmartVLANState{1, "New_Lab"}, `"name":"New_Lab"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, fixture := easySmartVLANFixture(t, tc.before, true)
			invoke := func(before, after []string, text string, want easySmartVLANState, wantWrites, wantLogins int) {
				t.Helper()
				args := append([]string{"command", "--host", server, "--username", "admin", "--verified-only"}, before...)
				args = append(append(args, tc.command...), after...)
				var out, stderr bytes.Buffer
				if rc := Run(t.Context(), args, nil, &out, &stderr, "test-version"); rc != 0 || !strings.Contains(out.String(), text) {
					t.Fatalf("exit %d; stdout %q; stderr %q; want %q", rc, &out, &stderr, text)
				}
				fixture.mu.Lock()
				defer fixture.mu.Unlock()
				if fixture.state != want || fixture.writes != wantWrites || fixture.logins != wantLogins || fixture.logouts != wantLogins || fixture.writes > 0 && fixture.readbackWrites != fixture.writes {
					t.Fatalf("state = %+v, writes = %d, logins/logouts = %d/%d, writes read back = %d; want %+v, %d writes, %d logins/logouts", fixture.state, fixture.writes, fixture.logins, fixture.logouts, fixture.readbackWrites, want, wantWrites, wantLogins)
				}
				if wantWrites == 0 && !strings.Contains(out.String(), tc.change) {
					t.Fatalf("preview lacks requested change %q: %s", tc.change, &out)
				}
			}
			invoke([]string{"--dry-run"}, nil, "Would change", tc.before, 0, 1)
			invoke(nil, []string{"--dry-run"}, "Would change", tc.before, 0, 2)
			invoke(nil, nil, "Applied and verified", tc.after, 1, 3)
			invoke(nil, nil, "No changes.", tc.after, 1, 4)
		})
	}
}

func TestOneShotVLANShortcutRejectsInvalidOrUnsafeInvocation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("LANCONTROL_PASSWORD", "fixture-password")
	start := easySmartVLANState{1, "Old_Lab"}
	for _, tc := range []struct {
		name, diagnostic string
		words            []string
		connect          bool
		noWriter         bool
		previewOnly      bool
	}{
		{name: "invalid ID", diagnostic: "invalid write command fields", words: strings.Fields("vlan rename 4095 New_Lab")},
		{name: "invalid mode", diagnostic: "expected vlan dot1q", words: strings.Fields("vlan dot1q auto")},
		{name: "unsafe flag", diagnostic: "--force is not supported", words: strings.Fields("vlan dot1q disable --force")},
		{name: "unsupported flag", diagnostic: "flag provided but not defined", words: strings.Fields("vlan rename 42 New_Lab --apply")},
		{name: "no boolean override", diagnostic: "does not take a value", words: strings.Fields("--dry-run vlan rename 42 New_Lab --dry-run=false")},
		{name: "cannot force profile", diagnostic: "edit on this switch profile", words: strings.Fields("--force vlan rename 42 New_Lab"), connect: true},
		{name: "cannot change non-default mode state", diagnostic: "replace existing TP-Link VLAN configuration", words: strings.Fields("vlan dot1q disable"), connect: true},
		{name: "writer unavailable", diagnostic: "has not implemented a vlan writer", words: strings.Fields("vlan rename 42 New_Lab --dry-run"), connect: true, noWriter: true},
		{name: "preview-only context", diagnostic: "preview-only configuration block", words: strings.Fields("vlan rename 42 New_Lab"), connect: true, previewOnly: true},
		{name: "no shortcut inside staged block", diagnostic: "staged edits and reads", words: []string{"configure session\nvlan rename 42 New_Lab\ncommit"}},
		{name: "no cable action after staged mode", diagnostic: "staged edits and reads", words: []string{"--dry-run", "configure session\nipv6 mld snooping\nend\ntest l1 cable base-t interfaces 2 --apply\ncommit"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, fixture := easySmartVLANFixture(t, start, !tc.noWriter)
			args := append([]string{"command", "--host", server, "--username", "admin"}, tc.words...)
			var out, stderr bytes.Buffer
			ctx := t.Context()
			if tc.previewOnly {
				ctx = shellio.WithPreviewOnly(ctx)
			}
			if rc := Run(ctx, args, nil, &out, &stderr, "test-version"); rc == 0 || out.Len() != 0 || !strings.Contains(stderr.String(), tc.diagnostic) {
				t.Fatalf("exit %d; stdout %q; stderr %q; want rejection %q", rc, &out, &stderr, tc.diagnostic)
			}
			fixture.mu.Lock()
			defer fixture.mu.Unlock()
			if fixture.state != start || fixture.writes != 0 ||
				!tc.connect && fixture.requests != 0 || tc.connect && (fixture.logins != 1 || fixture.logouts != 1) {
				t.Fatalf("unexpected effects: state=%+v writes=%d requests=%d logins/logouts=%d/%d", fixture.state, fixture.writes, fixture.requests, fixture.logins, fixture.logouts)
			}
		})
	}
}

type easySmartVLANState struct {
	mode int
	name string // If present, VLAN 42 is tagged on 2 and untagged on 3.
}

type easySmartVLANFixtureState struct {
	mu                                                sync.Mutex
	state                                             easySmartVLANState
	requests, logins, logouts, writes, readbackWrites int
}

func easySmartVLANFixture(t *testing.T, start easySmartVLANState, writeCapable bool) (string, *easySmartVLANFixtureState) {
	t.Helper()
	f := &easySmartVLANFixtureState{state: start}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.requests++
		switch r.URL.Path {
		case "/":
			fmt.Fprint(w, `<script>var g_title='TL-SG108E';frmOp("name=topFrame src=Top.htm");frmOp("name=bottomLeftFrame src=Menu.htm")</script>`)
		case "/logon.cgi":
			f.logins++
			if f.logins != f.logouts+1 || r.Method != http.MethodPost || r.PostFormValue("username") != "admin" || r.PostFormValue("password") != "fixture-password" {
				t.Error("unexpected TP-Link fixture login")
			}
			fmt.Fprint(w, `<script>var logonInfo = new Array(0, 0);</script>`)
		case "/Logout.htm":
			f.logouts++
		case "/SystemInfoRpm.htm":
			mac := `[]`
			if writeCapable {
				mac = `["02:00:00:00:ad:43"]`
			}
			fmt.Fprintf(w, `<script>var info_ds = {hardwareStr:["TL-SG108E 4.0"], firmwareStr:["1.0.0 Build 20211021 Rel.58928"], macStr:%s};</script>`, mac)
		case "/PortSettingRpm.htm":
			fmt.Fprint(w, `<script>var all_info = {state:[1,1,1,1,1,1,1,1,0,0], spd_cfg:[1,1,1,1,1,1,1,1,0,0], spd_act:[6,0,0,0,0,0,0,0,0,0], fc_cfg:[0,0,0,0,0,0,0,0,0,0], fc_act:[0,0,0,0,0,0,0,0,0,0], trunk_info:[0,0,0,0,0,0,0,0,0,0]};</script>`)
		case "/Vlan8021QRpm.htm":
			f.readbackWrites = f.writes
			switch {
			case f.state.mode == 0:
				fmt.Fprint(w, `<script>var qvlan_ds = {state:0, portNum:8, count:0, maxVids:32, vids:[], names:[], tagMbrs:[], untagMbrs:[]};</script>`)
			case f.state.name == "":
				fmt.Fprint(w, `<script>var qvlan_ds = {state:1, portNum:8, count:1, maxVids:32, vids:[1], names:['Default'], tagMbrs:[0], untagMbrs:[0xff]};</script>`)
			default:
				fmt.Fprintf(w, `<script>var qvlan_ds = {state:1, portNum:8, count:2, maxVids:32, vids:[1,42], names:['Default',%q], tagMbrs:[0,2], untagMbrs:[0xff,4]};</script>`, f.state.name)
			}
		case "/Vlan8021QPvidRpm.htm":
			fmt.Fprintf(w, `<script>var pvid_ds = {state:%d, portNum:8, pvids:[1,1,1,1,1,1,1,1]};</script>`, f.state.mode)
		case "/VlanPortBasicRpm.htm":
			fmt.Fprint(w, `<script>var pvlan_ds = {state:0, portNum:8, vids:[], count:0, mbrs:[]};</script>`)
		case "/VlanMtuRpm.htm":
			fmt.Fprint(w, `<script>var mtu_ds = {state:0, portNum:8, uplinkPort:1};</script>`)
		case "/IpSettingRpm.htm":
			fmt.Fprint(w, `<script>var ip_ds = {state:0, vlan:1, ipStr:['192.0.2.20'], netmaskStr:['255.255.255.0'], gatewayStr:['192.0.2.1']};</script>`)
		case "/qvlanSet.cgi":
			f.writes++
			q := r.URL.Query()
			if r.Method != http.MethodGet || !strings.HasSuffix(r.Referer(), "/Vlan8021QRpm.htm") || f.logins != f.logouts+1 {
				t.Error("unexpected TP-Link fixture write request")
			}
			switch {
			case len(q) == 2 && q.Get("qvlan_mode") == "Apply" && (q.Get("qvlan_en") == "1" || q.Get("qvlan_en") == "0"):
				f.state.mode, _ = strconv.Atoi(q.Get("qvlan_en"))
			case len(q) == 11 && q.Get("qvlan_add") == "Add/Modify" && q.Get("vid") == "42":
				for i, member := range []string{"2", "1", "0", "2", "2", "2", "2", "2"} {
					if q.Get("selType_"+strconv.Itoa(i+1)) != member {
						t.Error("VLAN rename changed unrelated membership")
					}
				}
				f.state.name = q.Get("vname")
			default:
				t.Error("unexpected 802.1Q write form")
				http.Error(w, "unexpected form", http.StatusBadRequest)
			}
		default:
			http.NotFound(w, r) // Other families' discovery probes.
		}
	}))
	t.Cleanup(server.Close)
	return server.URL, f
}
