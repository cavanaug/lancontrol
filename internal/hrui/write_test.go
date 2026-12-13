package hrui

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// This fixture includes the same form endpoints, zero-based port IDs, and
// two-row link status headings observed on the physical switch.
func writeFixture(t *testing.T) (*Device, *writeSwitch) {
	t.Helper()
	state := &writeSwitch{}
	server := httptest.NewServer(http.HandlerFunc(state.serve))
	t.Cleanup(server.Close)
	device, err := Open(context.Background(), server.URL, "lab-admin", "demo", true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(device.Close)
	return device, state
}

type writeSwitch struct {
	mu             sync.Mutex
	posts          int
	vlanName       string
	active         bool
	alterPVID      bool
	ignoreWrite    bool
	editAtLinkRead bool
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
			if r.FormValue("vid") != "120" || r.FormValue("vlanPort_2") != "1" ||
				r.FormValue("vlanPort_0") != "2" || r.FormValue("vlanPort_8") != "2" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if !s.ignoreWrite {
				s.vlanName = r.FormValue("name")
			}
			io.WriteString(w, "<html>Applied</html>")
			return
		}
		io.WriteString(w, `<form name="formVlanStatus"><table><tr><th>VLAN</th><th>Name</th><th>Members</th><th>Tagged</th><th>Untagged</th></tr>
<tr><td>1</td><td></td><td>1-9</td><td>-</td><td>1-9</td></tr>`)
		if s.vlanName != "" {
			fmt.Fprintf(w, "<tr><td>120</td><td>%s</td><td>3</td><td>3</td><td>-</td></tr>", s.vlanName)
		}
		io.WriteString(w, "</table></form>")
	case "/vlan.cgi?page=port_based":
		io.WriteString(w, `<table><tr><th>Port</th><th>PVID</th><th>Accepted Frame Type</th></tr>`)
		for i := 1; i <= 9; i++ {
			pvid := 1
			if s.alterPVID && i == 3 {
				pvid = 2
			}
			fmt.Fprintf(w, "<tr><td>Port %d</td><td>%d</td><td>All</td></tr>", i, pvid)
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
			fmt.Fprintf(w, "<tr><td>Port %d</td><td>Enable</td><td>Auto</td><td>%s</td><td>Off</td><td>Off</td></tr>", i, actual)
		}
		io.WriteString(w, "</table>")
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
	for _, reason := range []string{"active", "stale"} {
		t.Run(reason, func(t *testing.T) {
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
			state.active = reason == "active"
			state.alterPVID = reason == "stale"
			state.mu.Unlock()
			if attempted, err := plan.apply(ctx, t.TempDir()); attempted || err == nil || !strings.Contains(err.Error(), reason) {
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
