package netgearhtml

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

func TestGS324TMirrorAppliesDirectionsAndVerifiesEachWrite(t *testing.T) {
	for _, tc := range []struct {
		name                               string
		apply, stale, live, missing, reset bool
		omitOther, unmarkedProbe           bool
		lagDestination, omittedTaggedProbe bool
		failAt, writes                     int
		want                               error
	}{
		{name: "plan"},
		{name: "destination and sources", apply: true, writes: 2},
		{name: "second write fails", apply: true, failAt: 2, writes: 2, want: switches.ErrApplyUncertain},
		{name: "live destination", apply: true, live: true, want: switches.ErrConflict},
		{name: "stale settings", apply: true, stale: true, want: switches.ErrConflict},
		{name: "missing row selector", apply: true, missing: true, want: switches.ErrConflict},
		{name: "clear session", apply: true, reset: true, writes: 2},
		{name: "unrelated member also omitted", apply: true, reset: true, omitOther: true},
		{name: "destination missing native probe role", apply: true, reset: true, unmarkedProbe: true},
		{name: "destination is a configured LAG member", apply: true, lagDestination: true, want: switches.ErrConflict},
		{name: "probe tagged membership omitted", apply: true, reset: true, omittedTaggedProbe: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := isolatedCapabilityFixture("Mirror")
			var mu sync.Mutex
			writes := 0
			mode, destination := "Disable", "None"
			directions := map[int]string{}
			if tc.reset {
				mode, destination, directions[1], directions[2] = "Enable", "g20", "Tx and Rx", "Rx"
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case mirrorPath, mirrorPath + "/a1":
					mu.Lock()
					defer mu.Unlock()
					if err := r.ParseForm(); err != nil {
						t.Error(err)
					}
					if r.PostForm.Get("submit_flag") == "8" {
						writes++
						if writes == tc.failAt {
							w.WriteHeader(http.StatusBadGateway)
							return
						}
						wantDirection, row := "Tx and Rx", "1.0.26."
						if writes == 2 {
							wantDirection, row = "Rx", "1.1.26."
						}
						mode, destination = r.PostForm.Get("v_1_2_1"), r.PostForm.Get("v_1_3_1")
						if tc.reset {
							if writes == 1 && (mode != "Enable" || destination != "g20" || r.PostForm.Get("1.0.26.v_2_2_2") != "None" ||
								r.PostForm.Get("1.1.26.v_2_2_2") != "None") ||
								writes == 2 && (mode != "Disable" || destination != "None" || r.PostForm.Get("1.0.26.gecb_2_2") != "") {
								t.Errorf("unexpected mirror reset: %v", r.PostForm)
							}
							clear(directions)
							mirrorFixturePage(w, false, mode, destination, directions, false)
							return
						}
						if mode != "Enable" || destination != "g20" || r.PostForm.Get("v_1_1_1") != "1" ||
							r.PostForm.Get("v_5_2_1") != "Apply" || r.PostForm.Get(row+"gecb_2_2") != "on" ||
							r.PostForm.Get(row+"v_2_2_1") != fmt.Sprintf("g%d", writes) || r.PostForm.Get(row+"v_2_2_2") != wantDirection {
							t.Errorf("unexpected mirror write: %v", r.PostForm)
						}
						directions[writes] = wantDirection
					}
					mirrorFixturePage(w, r.PostForm.Get("submit_flag") == "1", mode, destination, directions, tc.missing)
				case statusPath:
					mu.Lock()
					roles := make(map[int]string)
					if mode == "Enable" {
						dest := interfaceNumber(destination)
						if !tc.unmarkedProbe {
							roles[dest] = "Probe"
						}
						for port, direction := range directions {
							if direction != "None" {
								roles[port] = "Mirrored"
							}
						}
					}
					capabilityPortStatusWithRoles(w, tc.live, roles)
					mu.Unlock()
				case lagConfigurationPath, lagMembersPath:
					if tc.lagDestination && r.URL.Path == lagMembersPath && r.URL.Query().Get("p") == "1" {
						fmt.Fprint(w, `<form><select aid=lag name=lag><option selected>LAG 1</option></select>
<input type=hidden id=hiddenPortMem name=hiddenPortMem value="g20"></form>`)
					} else {
						capabilityLAGFixture(w, r)
					}
				case "/ipConfiguration.html", pvidPath, pvidPath + "/a1", vlanPath:
					mu.Lock()
					mirrorGuardFixture(w, r, mode == "Enable", tc.omitOther, tc.omittedTaggedProbe)
					mu.Unlock()
				default:
					base.serve(t, w, r)
				}
			}))
			t.Cleanup(server.Close)
			conn, err := Connect(t.Context(), server.URL, true, func(bool) (string, string, error) { return "", "fixture-password", nil })
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(conn.Close)
			if conn.MirroringWrite == nil {
				t.Fatal("exact GS324T did not expose mirroring writes")
			}
			rx, tx := []string{"g1", "g2"}, []string{"g1"}
			intent := switches.MirrorIntent{ID: 1, DestinationPort: new("g20"), RXSourcePorts: &rx, TXSourcePorts: &tx}
			if tc.reset {
				intent = switches.MirrorIntent{ID: 1, Enabled: new(false)}
			}
			if tc.stale {
				intent.Expected = &switches.MirrorSession{ID: 1, Enabled: true}
			}
			result, err := conn.MirroringWrite.SetPortMirroring(t.Context(), intent, tc.apply)
			if err == nil && tc.apply {
				again, repeatErr := conn.MirroringWrite.SetPortMirroring(t.Context(), intent, true)
				if repeatErr != nil || again.Changed {
					t.Fatalf("apply of running state: %+v, %v", again, repeatErr)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if tc.omitOther || tc.unmarkedProbe || tc.omittedTaggedProbe {
				if err == nil || !strings.Contains(err.Error(), "VLAN and interface membership disagree") || writes != 0 {
					t.Fatalf("unexpected VLAN mismatch result %+v, %v; writes %d", result, err, writes)
				}
				return
			}
			if !errors.Is(err, tc.want) || writes != tc.writes || (err == nil && !result.Changed) {
				t.Fatalf("mirror result %+v, %v; writes %d", result, err, writes)
			}
		})
	}
}

func TestGS324TVLANReadsWithActiveMirrorProbe(t *testing.T) {
	defaultPorts := make([]string, 0, physicalPorts-1)
	for i := 1; i <= physicalPorts; i++ {
		if i != 20 {
			defaultPorts = append(defaultPorts, fmt.Sprintf("g%d", i))
		}
	}
	want := []switches.VLAN{
		{ID: 1, Name: "Default", Tagged: []string{}, Untagged: defaultPorts},
		{ID: 40, Name: "Test", Tagged: []string{}, Untagged: []string{"g20"}},
	}
	for _, tc := range []struct {
		name, mode, destination                 string
		verifiedOnly, present, noRole, twoRoles bool
		omitOther, omitTagged, unreadable       bool
		wantMismatch                            bool
	}{
		{name: "active probe"},
		{name: "verified only", verifiedOnly: true},
		{name: "no omission needs no mirror read", present: true},
		{name: "disabled session", mode: "Disable", wantMismatch: true},
		{name: "different destination", destination: "g21", wantMismatch: true},
		{name: "unreadable session", unreadable: true, wantMismatch: true},
		{name: "no native probe role", noRole: true, wantMismatch: true},
		{name: "conflicting probe roles", twoRoles: true, wantMismatch: true},
		{name: "unrelated omission", omitOther: true, wantMismatch: true},
		{name: "tagged probe omission", omitTagged: true, wantMismatch: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := isolatedCapabilityFixture("MirrorReads")
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case mirrorPath, mirrorPath + "/a1":
					if tc.present || tc.noRole {
						t.Error("unexpected mirror read without a candidate omission")
					}
					if r.Method == http.MethodPost && r.FormValue("submit_flag") != "1" {
						t.Error("VLAN read attempted to change the mirror configuration")
						http.Error(w, "not a view request", http.StatusBadRequest)
						return
					}
					if tc.unreadable {
						http.Error(w, "mirror view unavailable", http.StatusBadGateway)
						return
					}
					mode, destination := tc.mode, tc.destination
					if mode == "" {
						mode = "Enable"
					}
					if destination == "" {
						destination = "g20"
					}
					mirrorFixturePage(w, r.Method == http.MethodPost, mode, destination, map[int]string{1: "Tx and Rx", 2: "Rx"}, false)
				case statusPath:
					roles := map[int]string{1: "Mirrored", 2: "Mirrored"}
					if !tc.noRole {
						roles[20] = "Probe"
					}
					if tc.twoRoles {
						roles[21] = "Probe"
					}
					capabilityPortStatusWithRoles(w, false, roles)
				case lagConfigurationPath, lagMembersPath:
					capabilityLAGFixture(w, r)
				case pvidPath, pvidPath + "/a1", vlanPath:
					mirrorGuardFixture(w, r, !tc.present, tc.omitOther, tc.omitTagged)
				default:
					base.serve(t, w, r)
				}
			}))
			t.Cleanup(server.Close)
			ctx := t.Context()
			if tc.verifiedOnly {
				ctx = webmgmt.WithVerifiedOnly(ctx)
			}
			conn, err := Connect(ctx, server.URL, true, func(bool) (string, string, error) { return "", "fixture-password", nil })
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(conn.Close)

			vlans, vlanErr := conn.VLAN.VLANs(ctx)
			inventory, inventoryErr := conn.Inventory.Inventory(ctx)
			if tc.wantMismatch {
				if !errors.Is(vlanErr, errVLANMembership) || vlans != nil ||
					!errors.Is(inventoryErr, errVLANMembership) || inventory.VLANs != nil {
					t.Fatalf("expected membership conflicts, got VLANs %+v (%v), inventory VLANs %+v (%v)",
						vlans, vlanErr, inventory.VLANs, inventoryErr)
				}
				return
			}
			if vlanErr != nil || !reflect.DeepEqual(vlans, want) {
				t.Fatalf("VLANs = %+v, %v; want %+v", vlans, vlanErr, want)
			}
			if inventoryErr != nil || !reflect.DeepEqual(inventory.VLANs, want) {
				t.Fatalf("inventory VLANs = %+v, %v; want %+v", inventory.VLANs, inventoryErr, want)
			}
			if len(inventory.Interfaces) != physicalPorts+logicalPorts {
				t.Fatalf("inventory has %d interfaces", len(inventory.Interfaces))
			}
			probe := inventory.Interfaces[19]
			if probe.Port != "g20" || probe.PVID == nil || *probe.PVID != 40 {
				t.Fatalf("inventory did not retain g20's PVID: %+v", probe)
			}
		})
	}
}

func mirrorGuardFixture(w io.Writer, r *http.Request, activeProbe, omitOther, omittedTaggedProbe bool) {
	switch r.URL.Path {
	case "/ipConfiguration.html":
		fmt.Fprint(w, `<form action="/ipConfiguration.html/a1" method=post>
<input type=hidden name=v_2_1_1 value=1><input type=hidden name=v_2_1_2 value=1></form>`)
	case pvidPath:
		capabilityFormStart(w, "portPvidConfiguration.html")
		fmt.Fprint(w, "</form>")
	case pvidPath + "/a1":
		fmt.Fprint(w, `<table id=tbl1><tr><td id=1_2_1>Interface</td></tr>`)
		for i := 1; i <= 34; i++ {
			port := fmt.Sprintf("g%d", i)
			pvid := 1
			tagged := ""
			if i == 20 {
				pvid = 40
				if omittedTaggedProbe {
					tagged = "1"
				}
			}
			if i > 26 {
				port = fmt.Sprintf("l%d", i-26)
			}
			fmt.Fprintf(w, `<tr><td id=1_2_1><input type=hidden value=%q></td>
<td id=1_2_4><input type=hidden value=%d></td><td id=1_2_5><input type=hidden value="Admit All"></td>
<td id=1_2_11><input type=hidden value=%d></td><td id=1_2_12><input type=hidden value=%q></td></tr>`, port, pvid, pvid, tagged)
		}
		fmt.Fprint(w, "</table>")
	case vlanPath:
		defaultMembers, probeMembers := "g1-g19,g21-g26", "g20"
		if omitOther {
			defaultMembers = "g1-g17,g19,g21-g26"
		}
		if activeProbe {
			probeMembers = ""
		}
		fmt.Fprintf(w, `<table id=tbl1><tr><td id=1_2_1>VLAN ID</td></tr>
<tr><td id=1_2_1><input type=hidden value=1></td><td id=1_2_2><input type=hidden value=Default></td>
<td id=1_2_4><input type=hidden value=%q></td></tr>
<tr><td id=1_2_1><input type=hidden value=40></td><td id=1_2_2><input type=hidden value=Test></td>
<td id=1_2_4><input type=hidden value=%q></td></tr></table>`, defaultMembers, probeMembers)
	}
}

func mirrorFixturePage(w io.Writer, all bool, mode, destination string, directions map[int]string, missing bool) {
	capabilityFormStart(w, "multiple_port_mirror.html")
	view, filter := "1", "^Physical$"
	if all {
		view, filter = "All", "^Physical$|^Channel$|^CPU$"
	}
	fmt.Fprintf(w, `<input type=hidden name=v_1_1_1 value=1><input type=hidden name=v_1_2_1 value=%q>
<input type=hidden name=v_1_3_1 value=%q><input type=hidden name=v_2_1_1 value=1>
<input type=hidden name=v_2_1_1_extn value=%q><input type=hidden name=v_2_1_2 value=%q>
<input type=hidden name=v_2_3_1 value=1><input type=hidden name=v_5_2_1 value=Apply>
<table><tr><td></td><td id=2_2_1>Interface</td><td id=2_2_2>Direction</td></tr>`, mode, destination, view, filter)
	for i := 1; i <= 35; i++ {
		if !all && i > 26 {
			break
		}
		label := "g" + strconv.Itoa(i)
		if i > 26 {
			label = "l" + strconv.Itoa(i-26)
		}
		if i == 35 {
			label = "cpu"
		}
		direction := directions[i]
		if direction == "" {
			direction = "None"
		}
		prefix := fmt.Sprintf("1.%d.26.", i-1)
		fmt.Fprint(w, `<tr id="2_2"><td>`)
		if !missing || i != 1 {
			fmt.Fprintf(w, `<input type=checkbox name="%sgecb_2_2">`, prefix)
		}
		fmt.Fprintf(w, `</td><td id=2_2_1><input type=hidden name="%sv_2_2_1" value=%q>%s</td>
<td id=2_2_2><input type=hidden name="%sv_2_2_2" value=%q>%s</td></tr>`, prefix, label, label, prefix, direction, direction)
	}
	fmt.Fprint(w, "</table></form>")
}

func TestGS324TMirroringUsesAllInterfaceView(t *testing.T) {
	for _, missingCPU := range []bool{false, true} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			const path = "/multiple_port_mirror.html"
			switch {
			case r.Method == http.MethodGet && r.URL.Path == path:
				io.WriteString(w, `<form action="/multiple_port_mirror.html/a1" method="post"><input type="hidden" name="CSRFToken" value="fixture-token"></form>`)
			case r.Method == http.MethodPost && r.URL.Path == path+"/a1":
				err := r.ParseForm()
				want := url.Values{
					"CSRFToken": {"fixture-token"}, "v_2_1_1_extn": {"All"}, "v_2_1_2": {"^Physical$|^Channel$|^CPU$"},
					"inputBox_interface_2_1_null": {""}, "v_2_3_1_extn": {"All"}, "inputBox_interface_2_3_null": {""},
					"submit_flag": {"1"}, "submit_target": {"multiple_port_mirror.html"}, "clazz_information": {"multiple_port_mirror.html"},
					"err_flag": {"0"}, "err_msg": {""},
				}
				if err != nil || !reflect.DeepEqual(r.PostForm, want) {
					t.Errorf("request must only select the All view: %v, %v", r.PostForm, err)
				}
				io.WriteString(w, `<form action="/multiple_port_mirror.html/a1" method="post">
<input type=hidden name=err_flag value=0><input type=hidden name=err_msg value="">
<input type=hidden name=v_1_1_1 value=1><input type=hidden name=v_1_2_1 value=Enable><input type=hidden name=v_1_3_1 value=g26>
<input type=hidden name=v_2_1_1_extn value=All><input type=hidden name=v_2_1_2 value="^Physical$|^Channel$|^CPU$">
<table><tr><td></td><td id=2_2_1>Interface</td><td id=2_2_2>Direction</td><td id=2_2_3>Status</td></tr>
<tr id=g_2_2><td></td><td id=g_2_2_1></td><td id=g_2_2_2></td><td id=g_2_2_3></td></tr>`)
				row := func(label, direction string) {
					fmt.Fprintf(w, `<tr><td></td><td id=2_2_1>%s</td><td id=2_2_2>%s</td><td id=2_2_3></td></tr>`, label, direction)
				}
				for i := 1; i <= 26; i++ {
					direction := "None"
					if i == 2 {
						direction = "Rx"
					}
					row(fmt.Sprintf("g%d", i), direction)
				}
				if !missingCPU {
					row("cpu", "Tx")
				}
				for i := 1; i <= 8; i++ {
					direction := "None"
					if i == 1 {
						direction = "Tx and Rx"
					}
					row(fmt.Sprintf("l%d", i), direction)
				}
				io.WriteString(w, `</table></form>`)
			default:
				t.Errorf("unexpected mirror request: %s %s", r.Method, r.URL.Path)
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(server.Close)
		origin, err := url.Parse(server.URL)
		if err != nil {
			t.Fatal(err)
		}
		d := &device{origin: origin, client: server.Client(), identity: gs324t}
		d.identity.Boot = "B1.0.0.5"
		got, err := d.PortMirroring(t.Context())
		want := []switches.MirrorSession{{ID: 1, Enabled: true, DestinationPort: "g26",
			RXSourcePorts: []string{"g2", "l1"}, TXSourcePorts: []string{"l1", "CPU"}}}
		if missingCPU {
			if err == nil || got != nil {
				t.Fatalf("incomplete All view yielded %+v, %v", got, err)
			}
		} else if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("mirror sessions = %+v, %v; want %+v", got, err, want)
		}
	}
}
