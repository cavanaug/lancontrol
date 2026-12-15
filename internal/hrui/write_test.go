package hrui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/cavanaug/switchctl/internal/switches"
)

// This fixture includes the same form endpoints, zero-based port IDs, and
// two-row link status headings observed on the physical switch.
func writeFixture(t *testing.T) (*Device, *writeSwitch) {
	t.Helper()
	conn, state := writeConnectionFixture(t)
	return conn.Session.(*Device), state
}

func writeConnectionFixture(t *testing.T) (*switches.Connection, *writeSwitch) {
	t.Helper()
	state := &writeSwitch{pvid: 1, admission: "All"}
	server := httptest.NewServer(http.HandlerFunc(state.serve))
	t.Cleanup(server.Close)
	conn, err := Connect(context.Background(), server.URL, true, func(bool) (string, string, error) {
		return "lab-admin", "demo", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	return conn, state
}

type writeSwitch struct {
	mu             sync.Mutex
	posts          int
	vlanName       string
	untagged       bool
	pvid           int
	admission      string
	active         bool
	alterPVID      bool
	ignoreWrite    bool
	editAtLinkRead bool
	riseAtVLANRead bool
	linkRead       bool
}

func (s *writeSwitch) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch r.URL.RequestURI() {
	case "/login.cgi":
		if r.Method == http.MethodPost {
			io.WriteString(w, "<html>Signed in</html>")
		} else {
			io.WriteString(w, loginForm)
		}
	case "/info.cgi":
		io.WriteString(w, systemPage)
	case "/vlan.cgi?page=static":
		if r.Method == http.MethodPost {
			s.posts++
			membership := r.FormValue("vlanPort_2")
			if r.FormValue("vid") != "120" || (membership != "1" && membership != "0") ||
				r.FormValue("vlanPort_0") != "2" || r.FormValue("vlanPort_8") != "2" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if !s.ignoreWrite {
				s.vlanName = r.FormValue("name")
				s.untagged = membership == "0"
			}
			io.WriteString(w, "<html>Applied</html>")
			return
		}
		if s.riseAtVLANRead && s.linkRead {
			s.active = true
		}
		io.WriteString(w, `<form name="formVlanStatus"><table><tr><th>VLAN</th><th>Name</th><th>Members</th><th>Tagged</th><th>Untagged</th></tr>
<tr><td>1</td><td></td><td>1-9</td><td>-</td><td>1-9</td></tr>`)
		if s.vlanName != "" {
			tagged, untagged := "3", "-"
			if s.untagged {
				tagged, untagged = "-", "3"
			}
			fmt.Fprintf(w, "<tr><td>120</td><td>%s</td><td>3</td><td>%s</td><td>%s</td></tr>", s.vlanName, tagged, untagged)
		}
		io.WriteString(w, "</table></form>")
	case "/vlan.cgi?page=getRmvVlanEntry":
		if r.Method != http.MethodPost || r.FormValue("remove_120") != "on" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		s.posts++
		if !s.ignoreWrite {
			s.vlanName = ""
		}
		io.WriteString(w, "<html>Applied</html>")
	case "/vlan.cgi?page=port_based":
		if r.Method == http.MethodPost {
			s.posts++
			var pvid int
			switch r.FormValue("pvid") {
			case "1":
				pvid = 1
			case "120":
				pvid = 120
			}
			admission := map[string]string{"0": "All", "1": "Tag-only", "2": "Untag-only"}[r.FormValue("vlan_accept_frame_type")]
			if r.FormValue("ports") != "2" || pvid == 0 || admission == "" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if !s.ignoreWrite {
				s.pvid, s.admission = pvid, admission
			}
			io.WriteString(w, "<html>Applied</html>")
			return
		}
		io.WriteString(w, `<table><tr><th>Port</th><th>PVID</th><th>Accepted Frame Type</th></tr>`)
		for i := 1; i <= 9; i++ {
			pvid, admission := 1, "All"
			if i == 3 {
				pvid, admission = s.pvid, s.admission
				if s.alterPVID {
					pvid = 2
				}
			}
			fmt.Fprintf(w, "<tr><td>Port %d</td><td>%d</td><td>%s</td></tr>", i, pvid, admission)
		}
		io.WriteString(w, "</table>")
	case "/trunk.cgi":
		io.WriteString(w, `<table><tr><th>Group ID</th><th>Type</th><th>Member port</th><th>Aggregated Port</th></tr></table>`)
	case "/port.cgi":
		io.WriteString(w, `<table><tr><th>Port</th><th>State</th><th colspan="2">Speed/Duplex</th><th colspan="2">Flow Control</th></tr><tr><th>Config</th><th>Actual</th><th>Config</th><th>Actual</th></tr>`)
		for i := 1; i <= 9; i++ {
			actual := "Link Down"
			if i == 9 || (i == 3 && s.active) {
				actual = "10GFull"
			}
			admin := "Enable"
			if i == 3 {
				admin = "Disable"
			}
			fmt.Fprintf(w, "<tr><td>Port %d</td><td>%s</td><td>Auto</td><td>%s</td><td>Off</td><td>Off</td></tr>", i, admin, actual)
		}
		io.WriteString(w, "</table>")
		s.linkRead = true
		if s.editAtLinkRead {
			s.vlanName = "other change"
		}
	default:
		http.NotFound(w, r)
	}
}

func (s *writeSwitch) inspect() (int, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.posts, s.vlanName
}

func TestAutomationVLANAndInterfaceChanges(t *testing.T) {
	conn, state := writeConnectionFixture(t)
	if conn.VLANWrite == nil || conn.InterfaceWrite == nil {
		t.Fatal("SODOLA profile did not bind the automation write services")
	}
	ctx := context.Background()
	name := "Lab"
	port3, empty := []string{"3"}, []string{}
	request := switches.Mutation{Resource: "vlan", Action: "create", VLAN: &switches.VLANIntent{ID: 120, Name: &name, Tagged: &port3}}
	wantTagged := switches.VLAN{ID: 120, Name: name, Tagged: port3, Untagged: empty}
	for _, apply := range []bool{false, true} {
		result, err := conn.VLANWrite.Mutate(ctx, request, apply)
		if err != nil || !result.Changed || result.Before != nil || !reflect.DeepEqual(result.After, wantTagged) {
			t.Fatalf("create with apply=%t: result %+v, error %v", apply, result, err)
		}
		wantPosts := 0
		if apply {
			wantPosts = 1
		}
		if posts, _ := state.inspect(); posts != wantPosts {
			t.Fatalf("create with apply=%t: %d posts, want %d", apply, posts, wantPosts)
		}
	}
	request.Action = "update"
	result, err := conn.VLANWrite.Mutate(ctx, request, true)
	if err != nil || result.Changed || !reflect.DeepEqual(result.Before, wantTagged) || !reflect.DeepEqual(result.After, wantTagged) {
		t.Fatalf("no-op VLAN update: result %+v, error %v", result, err)
	}
	request.VLAN.Tagged, request.VLAN.Untagged = &empty, &port3
	result, err = conn.VLANWrite.Mutate(ctx, request, true)
	wantUntagged := switches.VLAN{ID: 120, Name: name, Tagged: empty, Untagged: port3}
	if err != nil || !result.Changed || !reflect.DeepEqual(result.After, wantUntagged) {
		t.Fatalf("tagged to untagged: result %+v, error %v", result, err)
	}
	pvid, admission := 120, "tagged-only"
	portRequest := switches.Mutation{Resource: "interface", Action: "update",
		Interface: &switches.InterfaceIntent{Port: "3", PVID: &pvid, Admission: &admission}}
	result, err = conn.InterfaceWrite.Mutate(ctx, portRequest, true)
	off := false
	wantPort := switches.Interface{Port: "3", PVID: &pvid, Admission: admission, Enabled: &off, LinkUp: &off}
	if err != nil || !result.Changed || !reflect.DeepEqual(result.After, wantPort) {
		t.Fatalf("port update: result %+v, error %v", result, err)
	}
	request.Action = "delete"
	if _, err := conn.VLANWrite.Mutate(ctx, request, true); !errors.Is(err, switches.ErrConflict) {
		t.Fatalf("delete VLAN in use: got %v, want a conflict", err)
	}
	if posts, _ := state.inspect(); posts != 3 {
		t.Fatalf("unsafe or redundant writes reached the switch: %d posts, want 3", posts)
	}
	pvid, admission = 1, "all"
	if _, err := conn.InterfaceWrite.Mutate(ctx, portRequest, true); err != nil {
		t.Fatalf("restore port before deleting VLAN: %v", err)
	}
	if result, err := conn.VLANWrite.Mutate(ctx, request, true); err != nil || !result.Changed || result.After != nil {
		t.Fatalf("delete VLAN: result %+v, error %v", result, err)
	}
	if result, err := conn.VLANWrite.Mutate(ctx, request, true); err != nil || result.Changed || result.Before != nil || result.After != nil {
		t.Fatalf("delete absent VLAN: result %+v, error %v", result, err)
	}
	if posts, name := state.inspect(); posts != 5 || name != "" {
		t.Fatalf("unexpected final state: %d writes, VLAN %q", posts, name)
	}
}

func TestVLANCommitRejectsLinkThatComesUpDuringValidation(t *testing.T) {
	device, state := writeFixture(t)
	ctx := context.Background()
	plan, err := device.EditVLAN(ctx, 120, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := plan.SetMembers(true, []string{"3"}); err != nil {
		t.Fatal(err)
	}
	state.mu.Lock()
	state.riseAtVLANRead = true
	state.mu.Unlock()
	if attempted, err := plan.apply(ctx, t.TempDir()); attempted || !errors.Is(err, switches.ErrConflict) {
		t.Fatalf("apply after carrier change: attempted %t, error %v", attempted, err)
	}
	if posts, _ := state.inspect(); posts != 0 {
		t.Fatalf("wrote to switch after carrier changed: %d writes", posts)
	}
}

func TestAutomationReportsUnverifiedWrite(t *testing.T) {
	conn, state := writeConnectionFixture(t)
	if conn.VLANWrite == nil {
		t.Fatal("SODOLA profile did not bind the automation VLAN write service")
	}
	state.mu.Lock()
	state.ignoreWrite = true
	state.mu.Unlock()
	name, ports := "Lab", []string{"3"}
	request := switches.Mutation{Resource: "vlan", Action: "create",
		VLAN: &switches.VLANIntent{ID: 120, Name: &name, Tagged: &ports}}
	if _, err := conn.VLANWrite.Mutate(context.Background(), request, true); !errors.Is(err, switches.ErrApplyUncertain) {
		t.Fatalf("unverified VLAN write: got %v, want an uncertain outcome", err)
	}
	if posts, name := state.inspect(); posts != 1 || name != "" {
		t.Fatalf("unverified write was retried or changed the baseline: %d posts, VLAN %q", posts, name)
	}
}

func TestVLANCommitPreviewAndReadback(t *testing.T) {
	device, state := writeFixture(t)
	ctx := context.Background()
	plan, err := device.EditVLAN(ctx, 120, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := plan.SetName("Test"); err != nil {
		t.Fatal(err)
	}
	if err := plan.SetMembers(true, []string{"3"}); err != nil {
		t.Fatal(err)
	}
	if err := plan.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if posts, _ := state.inspect(); posts != 0 {
		t.Fatal("commit check wrote to the switch")
	}
	if attempted, err := plan.apply(ctx, t.TempDir()); !attempted || err != nil {
		t.Fatalf("apply: attempted %t, error %v", attempted, err)
	}
	if posts, name := state.inspect(); posts != 1 || name != "Test" {
		t.Fatal("candidate was not sent exactly once")
	}
	plan, err = device.EditVLAN(ctx, 120, false)
	if err != nil {
		t.Fatal(err)
	}
	if attempted, err := plan.apply(ctx, t.TempDir()); attempted || err != nil {
		t.Fatalf("no-op apply: attempted %t, error %v", attempted, err)
	}
}

func TestVLANCommitRejectsActivePortAndStaleBaseline(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		renew        bool
	}{
		{"active", "active", false},
		{"stale", "stale", false},
		{"stale after renewal", "stale", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			device, state := writeFixture(t)
			ctx := context.Background()
			plan, err := device.EditVLAN(ctx, 120, false)
			if err != nil {
				t.Fatal(err)
			}
			if err := plan.SetMembers(true, []string{"3"}); err != nil {
				t.Fatal(err)
			}
			state.mu.Lock()
			state.active = tc.reason == "active"
			state.alterPVID = tc.reason == "stale"
			state.mu.Unlock()
			if tc.renew {
				if err := device.RenewSession(ctx, func(bool) (string, string, error) {
					return "lab-admin", "demo", nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			if attempted, err := plan.apply(ctx, t.TempDir()); attempted || err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("apply: attempted %t, error %v", attempted, err)
			}
			if posts, _ := state.inspect(); posts != 0 {
				t.Fatal("unsafe plan wrote to the switch")
			}
		})
	}
}

func TestVLANCommitFailsIfDeviceAcknowledgesWithoutChangingState(t *testing.T) {
	device, state := writeFixture(t)
	state.mu.Lock()
	state.ignoreWrite = true
	state.mu.Unlock()
	ctx := context.Background()
	plan, err := device.EditVLAN(ctx, 120, false)
	if err != nil {
		t.Fatal(err)
	}
	if err = plan.SetMembers(true, []string{"3"}); err != nil {
		t.Fatal(err)
	}
	if attempted, err := plan.apply(ctx, t.TempDir()); !attempted || err == nil || !strings.Contains(err.Error(), "readback") {
		t.Fatalf("apply: attempted %t, error %v", attempted, err)
	}
}

func TestVLANCommitRechecksTargetAfterPortProtectionReads(t *testing.T) {
	device, state := writeFixture(t)
	ctx := context.Background()
	plan, err := device.EditVLAN(ctx, 120, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := plan.SetMembers(true, []string{"3"}); err != nil {
		t.Fatal(err)
	}
	state.mu.Lock()
	state.editAtLinkRead = true
	state.mu.Unlock()
	if attempted, err := plan.apply(ctx, t.TempDir()); attempted || err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatalf("expected last-moment stale rejection; attempted %t, error %v", attempted, err)
	}
	if posts, name := state.inspect(); posts != 0 || name != "other change" {
		t.Fatal("last-moment change was overwritten")
	}
}

func TestDeleteRejectsVLANInUseAsPVID(t *testing.T) {
	plan := Plan{
		vlanID: 120,
		before: switchState{
			vlans: map[int]VLAN{120: {ID: 120}},
			ports: map[string]PortVLAN{"3": {Port: "3", PVID: 120}},
		},
	}
	if path, _, _, err := plan.writeForm(); path != "" || err == nil || !strings.Contains(err.Error(), "in use as a PVID") {
		t.Fatalf("unexpected delete result: path %q, error %v", path, err)
	}
}

func TestPVIDFormUsesNativePortIndexAndPreservesFrameAdmission(t *testing.T) {
	plan := Plan{
		port: &PortVLAN{Port: "7", PVID: 1, Admission: "Untag-only"},
		before: switchState{
			vlans: map[int]VLAN{120: {ID: 120, Untagged: []string{"7"}}},
		},
	}
	if err := plan.SetPVID(120); err != nil {
		t.Fatal(err)
	}
	path, form, affected, err := plan.writeForm()
	if err != nil || path != "/vlan.cgi?page=port_based" ||
		form.Encode() != "ports=6&pvid=120&vlan_accept_frame_type=2" ||
		strings.Join(affected, ",") != "7" {
		t.Fatalf("unexpected port form: %q %v affected %v, error %v", path, form, affected, err)
	}
	if err := plan.SetPVID(121); err != nil {
		t.Fatal(err)
	}
	if path, _, _, err = plan.writeForm(); path != "" || err == nil {
		t.Fatalf("PVID without untagged membership was accepted: %q, %v", path, err)
	}
}

func TestAdmissionOnlyCanRejectUntaggedTrafficWithoutChangingPVID(t *testing.T) {
	old := PortVLAN{Port: "7", PVID: 1, Admission: "All"}
	candidate := old
	plan := Plan{
		port: &candidate,
		before: switchState{
			vlans: map[int]VLAN{1: {ID: 1}},
			ports: map[string]PortVLAN{"7": old},
		},
	}
	if err := plan.SetAdmission("tagged-only"); err != nil {
		t.Fatal(err)
	}
	if path, form, _, err := plan.writeForm(); err != nil || path != portForm ||
		form.Get("pvid") != "1" || form.Get("vlan_accept_frame_type") != "1" {
		t.Fatalf("tagged-only disposition rejected: %q %v %v", path, form, err)
	}
	if err := plan.SetAdmission("untagged-only"); err != nil {
		t.Fatal(err)
	}
	if path, _, _, err := plan.writeForm(); path != "" || err == nil {
		t.Fatalf("untagged admission without membership was accepted: %q, %v", path, err)
	}
}
