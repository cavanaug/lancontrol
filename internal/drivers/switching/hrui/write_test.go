package hrui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/gofrs/flock"

	"github.com/cavanaug/lancontrol/internal/firmware"
	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

type writeFixtureProfile struct {
	brand, model, hardware, firmware string
	ports                            int
	staticTrunks                     bool
}

var sodolaWriteFixture = writeFixtureProfile{"SODOLA", "SL-SWTGW218AS", "V1.1", "V1.9", 9, false}

var draftWriteFixtures = []writeFixtureProfile{
	{"Horaco", "ZX-SWTGW218AS", "V1.1", "V1.9.1", 9, false},
	{"Horaco", "ZX-SWTG124AS", "V1.0", "V1.9", 6, false},
	{"SODOLA", "SL-SWTGW215AS", "V1.1", "V1.3", 6, true},
}

// This fixture includes the same form endpoints, zero-based port IDs, and
// two-row link status headings observed on the physical switch.
func writeFixture(t *testing.T) (*Device, *writeSwitch) {
	t.Helper()
	conn, state := writeConnectionFixture(t)
	return conn.Session.(*Device), state
}

func writeConnectionFixture(t *testing.T) (*switches.Connection, *writeSwitch) {
	t.Helper()
	return openWriteFixture(t, &writeSwitch{profile: sodolaWriteFixture, pvid: 1, admission: "All"})
}

func openWriteFixture(t *testing.T, state *writeSwitch) (*switches.Connection, *writeSwitch) {
	t.Helper()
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
	mu               sync.Mutex
	profile          writeFixtureProfile
	posts            int
	vlanName         string
	untagged         bool
	pvid             int
	admission        string
	active           bool
	alterPVID        bool
	ignoreWrite      bool
	editAtLinkRead   bool
	riseAtVLANRead   bool
	linkRead         bool
	missingPort      bool
	configuredLAG    bool
	replacedMAC      bool
	replaceAfterVLAN bool
	alterAfterVLAN   bool
	ignorePortWrite  bool
	editAfterVLAN    bool
	validatedVLAN    bool
}

func (s *writeSwitch) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch r.URL.RequestURI() {
	case "/login.cgi":
		if r.Method == http.MethodPost {
			io.WriteString(w, "<html>Signed in</html>")
		} else {
			io.WriteString(w, strings.Replace(loginForm, sodolaWriteFixture.model, s.profile.model, 1))
		}
	case "/info.cgi":
		page := strings.NewReplacer(
			sodolaWriteFixture.model, s.profile.model,
			sodolaWriteFixture.hardware, s.profile.hardware,
			sodolaWriteFixture.firmware, s.profile.firmware,
		).Replace(systemPage)
		if s.replacedMAC || s.replaceAfterVLAN && s.vlanName != "" {
			page = strings.Replace(page, "00:11:22:33:44:55", "02:00:00:00:00:02", 1)
		}
		io.WriteString(w, page)
	case "/vlan.cgi?page=static":
		if r.Method == http.MethodPost {
			s.posts++
			membership := r.FormValue("vlanPort_2")
			if r.FormValue("vid") != "120" || (membership != "1" && membership != "0") ||
				len(r.PostForm) != s.profile.ports+2 {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			for port := 0; port < s.profile.ports; port++ {
				if port != 2 && r.FormValue(fmt.Sprintf("vlanPort_%d", port)) != "2" {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
			}
			if !s.ignoreWrite {
				s.vlanName = r.FormValue("name")
				s.untagged = membership == "0"
				if s.alterAfterVLAN {
					s.alterPVID = true
				}
			}
			io.WriteString(w, "<html>Applied</html>")
			return
		}
		if s.riseAtVLANRead && s.linkRead {
			s.active = true
		}
		if s.editAfterVLAN {
			s.validatedVLAN = true
		}
		fmt.Fprintf(w, `<form name="formVlanStatus"><table><tr><th>VLAN</th><th>VLAN Name</th><th>Member Ports</th><th>Tagged Ports</th><th>Untagged Ports</th></tr>
<tr><td>1</td><td></td><td>1-%d</td><td>-</td><td>1-%d</td></tr>`, s.profile.ports, s.profile.ports)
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
			if pvid == 120 && (s.vlanName == "" || !s.untagged) {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if !s.ignoreWrite && !s.ignorePortWrite {
				s.pvid, s.admission = pvid, admission
			}
			io.WriteString(w, "<html>Applied</html>")
			return
		}
		io.WriteString(w, `<table><tr><th>Port</th><th>PVID</th><th>Accepted Frame Type</th></tr>`)
		for i := 1; i <= s.profile.ports; i++ {
			if s.missingPort && i == s.profile.ports {
				break
			}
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
		if s.profile.staticTrunks {
			io.WriteString(w, `<form method="post" action="/trunk.cgi?page=group_remove"><table><tr><th>Group ID</th><th>Port</th><th>Select</th></tr>`)
			if s.configuredLAG {
				io.WriteString(w, `<tr><td>Trunk1</td><td>1,3</td><td><input type="checkbox" name="remove_1"></td></tr>`)
			}
			io.WriteString(w, `</table></form>`)
		} else {
			io.WriteString(w, `<table><tr><th>Group ID</th><th>Type</th><th>Member port</th><th>Aggregated Port</th></tr></table>`)
		}
	case "/port.cgi":
		io.WriteString(w, `<table><tr><th>Port</th><th>State</th><th colspan="2">Speed/Duplex</th><th colspan="2">Flow Control</th></tr><tr><th>Config</th><th>Actual</th><th>Config</th><th>Actual</th></tr>`)
		for i := 1; i <= s.profile.ports; i++ {
			actual := "Link Down"
			if i == s.profile.ports || (i == 3 && s.active) {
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
		if s.validatedVLAN {
			s.alterPVID = true
		}
	case "/port.cgi?page=stats":
		io.WriteString(w, `<table><tr><th>Port</th><th>State</th><th>Link Status</th><th>TxGoodPkt</th><th>TxBadPkt</th><th>RxGoodPkt</th><th>RxBadPkt</th></tr>`)
		for i := 1; i <= s.profile.ports; i++ {
			fmt.Fprintf(w, "<tr><td>Port %d</td><td>Enable</td><td>Link Down</td><td>10</td><td>1</td><td>20</td><td>2</td></tr>", i)
		}
		io.WriteString(w, "</table>")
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
	for _, profile := range append([]writeFixtureProfile{sodolaWriteFixture}, draftWriteFixtures...) {
		t.Run(profile.model, func(t *testing.T) {
			conn, state := openWriteFixture(t, &writeSwitch{profile: profile, pvid: 1, admission: "All"})
			testAutomationVLANAndInterfaceChanges(t, conn, state)
		})
	}
}

func testAutomationVLANAndInterfaceChanges(t *testing.T, conn *switches.Connection, state *writeSwitch) {
	t.Helper()
	profile := state.profile
	want := switches.Identity{Brand: profile.brand, Model: profile.model, Hardware: profile.hardware, Firmware: profile.firmware}
	if conn.Session.Identity() != want || conn.Draft != (profile != sodolaWriteFixture) {
		t.Fatalf("identity %+v, draft %t; want %+v, draft %t", conn.Session.Identity(), conn.Draft, want, profile != sodolaWriteFixture)
	}
	if conn.Draft && (conn.Backup != nil || conn.ManagementIPv4Read != nil) {
		t.Fatal("draft inherited unrelated SODOLA services")
	}
	if conn.VLANWrite == nil || conn.InterfaceWrite == nil {
		t.Fatal("profile did not bind the automation write services")
	}
	ctx := context.Background()
	if conn.Draft {
		if conn.Counters == nil {
			t.Fatal("draft did not bind classic packet counters")
		}
		counters, err := conn.Counters.PortCounters(ctx)
		if err != nil || len(counters) != profile.ports || counters[len(counters)-1].RXBad != 2 {
			t.Fatalf("counters = %+v, %v", counters, err)
		}
	}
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

func TestDraftProfileAdmission(t *testing.T) {
	profile := draftWriteFixtures[0]
	for _, tc := range []struct {
		name         string
		hardware     string
		firmware     string
		missingPort  bool
		verifiedOnly bool
	}{
		{"wrong hardware", "V1.0", "V1.9.1", false, false},
		{"wrong firmware", "V1.1", "V200.2.4", false, false},
		{"wrong port layout", "V1.1", "V1.9.1", true, false},
		{"verified only", "V1.1", "V1.9.1", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := &writeSwitch{profile: profile, pvid: 1, admission: "All", missingPort: tc.missingPort}
			state.profile.hardware, state.profile.firmware = tc.hardware, tc.firmware
			server := httptest.NewServer(http.HandlerFunc(state.serve))
			t.Cleanup(server.Close)
			ctx := t.Context()
			if tc.verifiedOnly {
				ctx = webmgmt.WithVerifiedOnly(ctx)
			}
			conn, err := Connect(ctx, server.URL, true, func(bool) (string, string, error) {
				if tc.verifiedOnly {
					t.Error("draft-only login title prompted for credentials")
				}
				return "lab-admin", "demo", nil
			})
			if conn != nil || !errors.Is(err, switches.ErrUnsupported) {
				t.Fatalf("connection = %v, error = %v; want unsupported", conn, err)
			}
		})
	}
}

func TestOlderDraftFirmwareHasNoUpgradeRecommendation(t *testing.T) {
	profile := draftWriteFixtures[2]
	profile.firmware = "V1.2"
	state := &writeSwitch{profile: profile, pvid: 1, admission: "All"}
	server := httptest.NewServer(http.HandlerFunc(state.serve))
	t.Cleanup(server.Close)
	conn, err := Connect(t.Context(), server.URL, true, func(bool) (string, string, error) {
		return "lab-admin", "demo", nil
	})
	var outdated *firmware.Outdated
	if conn != nil || !errors.Is(err, switches.ErrUnsupported) || errors.As(err, &outdated) {
		t.Fatalf("older draft firmware: connection %v, error %v; want unsupported without upgrade advice", conn, err)
	}
}

func TestStaticTrunkBlocksPhysicalVLANChange(t *testing.T) {
	state := &writeSwitch{profile: draftWriteFixtures[2], pvid: 1, admission: "All", configuredLAG: true}
	conn, _ := openWriteFixture(t, state)
	groups, err := conn.LAG.LinkAggregation(t.Context())
	if err != nil || len(groups) != 1 || groups[0].ID != "Trunk1" || groups[0].Mode != "Static" ||
		!reflect.DeepEqual(groups[0].Members, []string{"1", "3"}) || len(groups[0].ActiveMembers) != 0 {
		t.Fatalf("static trunks = %+v, %v", groups, err)
	}
	name, tagged := "Lab", []string{"3"}
	request := switches.Mutation{Resource: "vlan", Action: "create", VLAN: &switches.VLANIntent{ID: 120, Name: &name, Tagged: &tagged}}
	if _, err := conn.VLANWrite.Mutate(t.Context(), request, true); !errors.Is(err, switches.ErrConflict) {
		t.Fatalf("write with a configured trunk = %v; want conflict", err)
	}
	if posts, _ := state.inspect(); posts != 0 {
		t.Fatalf("write with a configured trunk sent %d POSTs", posts)
	}
}

func TestDraftApplyRejectsReplacementWithSameModel(t *testing.T) {
	state := &writeSwitch{profile: draftWriteFixtures[0], pvid: 1, admission: "All"}
	conn, _ := openWriteFixture(t, state)
	plan, err := conn.Session.(*Device).EditVLAN(t.Context(), 120, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := plan.SetName("Lab"); err != nil {
		t.Fatal(err)
	}
	state.mu.Lock()
	state.replacedMAC = true
	state.mu.Unlock()
	if attempted, err := plan.apply(t.Context(), t.TempDir()); attempted || !errors.Is(err, switches.ErrConflict) {
		t.Fatalf("replacement apply attempted = %t, error = %v; want conflict before write", attempted, err)
	}
}

func TestVerifiedSODOLAApplyHonorsLegacyLock(t *testing.T) {
	device, state := writeFixture(t)
	plan, err := device.EditVLAN(t.Context(), 120, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := plan.SetName("Lab"); err != nil {
		t.Fatal(err)
	}
	lockDir := t.TempDir()
	lock := flock.New(filepath.Join(lockDir, "sodola-apply.lock"))
	if locked, err := lock.TryLock(); err != nil || !locked {
		t.Fatalf("could not take legacy lock: %t, %v", locked, err)
	}
	t.Cleanup(func() { _ = lock.Unlock() })
	if attempted, err := plan.apply(t.Context(), lockDir); attempted || !errors.Is(err, switches.ErrConflict) {
		t.Fatalf("apply while legacy lock held: attempted %t, error %v", attempted, err)
	}
	if posts, _ := state.inspect(); posts != 0 {
		t.Fatalf("apply while legacy lock held sent %d POSTs", posts)
	}
}

func TestVLANCommitDoesNotReadPortStatusAfterCheckingBaseline(t *testing.T) {
	device, state := writeFixture(t)
	plan, err := device.EditVLAN(t.Context(), 120, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := plan.SetName("Lab"); err != nil {
		t.Fatal(err)
	}
	if err := plan.SetMembers(true, []string{"3"}); err != nil {
		t.Fatal(err)
	}
	// A concurrent PVID change occurs if another link status request opens
	// a gap between the fresh VLAN/PVID snapshot and the write.
	state.mu.Lock()
	state.editAfterVLAN = true
	state.mu.Unlock()
	if attempted, err := plan.apply(t.Context(), t.TempDir()); !attempted || err != nil {
		t.Fatalf("apply with no intervening change expected: attempted %t, error %v", attempted, err)
	}
}

func TestVLANCommitAllowsLinkThatComesUpDuringValidation(t *testing.T) {
	device, state := writeFixture(t)
	ctx := context.Background()
	plan, err := device.EditVLAN(ctx, 120, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := plan.SetName("Live"); err != nil {
		t.Fatal(err)
	}
	if err := plan.SetMembers(true, []string{"3"}); err != nil {
		t.Fatal(err)
	}
	state.mu.Lock()
	state.riseAtVLANRead = true
	state.mu.Unlock()
	if attempted, err := plan.apply(ctx, t.TempDir()); !attempted || err != nil {
		t.Fatalf("apply after carrier change: attempted %t, error %v", attempted, err)
	}
	if posts, _ := state.inspect(); posts != 1 {
		t.Fatalf("expected one write after carrier changed; got %d", posts)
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

func TestVLANCommitRejectsStaleBaseline(t *testing.T) {
	for _, tc := range []struct {
		name  string
		renew bool
	}{
		{"stale", false},
		{"stale after renewal", true},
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
			state.alterPVID = true
			state.mu.Unlock()
			if tc.renew {
				if err := device.RenewSession(ctx, func(bool) (string, string, error) {
					return "lab-admin", "demo", nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			if attempted, err := plan.apply(ctx, t.TempDir()); attempted || !errors.Is(err, switches.ErrConflict) {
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
