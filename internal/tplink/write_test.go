package tplink

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/cavanaug/switchctl/internal/switches"
)

func TestWriteRoundTrip(t *testing.T) {
	ctx := context.Background()
	f := newWriteFixture(t)
	name := "Lab"
	ports := []string{"2", "3"}
	create := switches.Mutation{Resource: "vlan", Action: "create", VLAN: &switches.VLANIntent{
		ID: 42, Name: &name, Untagged: &ports,
	}}
	result, err := f.connection.Mutate(ctx, create, false)
	if err != nil || !result.Changed || result.Before != nil || f.writeCount() != 0 {
		t.Fatalf("preview = %+v, %v; writes = %d", result, err, f.writeCount())
	}
	f.mutate(t, create, true, 1)

	newName := "Devices"
	update := switches.Mutation{Resource: "vlan", Action: "update", VLAN: &switches.VLANIntent{ID: 42, Name: &newName}}
	f.mutate(t, update, true, 2)
	f.mutate(t, update, false, 2)

	pvid, enabled := 42, false
	edit := switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{
		Port: "2", PVID: &pvid, Enabled: &enabled,
	}}
	result = f.mutate(t, edit, true, 4)
	after := result.After.(switches.Interface)
	if *after.PVID != 42 || *after.Enabled {
		t.Fatalf("incorrect native readback: %+v", after)
	}

	del := switches.Mutation{Resource: "vlan", Action: "delete", VLAN: &switches.VLANIntent{ID: 42}}
	if _, err := f.connection.Mutate(ctx, del, true); !errors.Is(err, switches.ErrConflict) || f.writeCount() != 4 {
		t.Fatalf("deleted an in-use PVID: %v", err)
	}
	pvid = 1
	f.mutate(t, edit, true, 5)
	f.mutate(t, del, true, 6)
	f.mutate(t, del, false, 6)
}

func TestStagedVLANRejectsChangedBaseline(t *testing.T) {
	f := newWriteFixture(t)
	f.mu.Lock()
	f.name, f.untag = "Lab", 2
	f.mu.Unlock()
	editor := f.connection.VLANEdit
	if editor == nil {
		t.Fatal("qualified TP-Link profile has no staged VLAN editor")
	}
	plan, err := editor.StageVLAN(t.Context(), 42, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := plan.SetName("Devices"); err != nil {
		t.Fatal(err)
	}
	if err := plan.Check(t.Context()); err != nil || f.writeCount() != 0 {
		t.Fatalf("preview should not write: %v", err)
	}
	f.mu.Lock()
	f.name = "External"
	f.mu.Unlock()
	if attempted, err := plan.Apply(t.Context()); attempted || !errors.Is(err, switches.ErrConflict) || f.writeCount() != 0 {
		t.Fatalf("apply should reject a stale draft: attempted=%v error=%v", attempted, err)
	}
	f.mu.Lock()
	f.name = "Lab"
	f.mu.Unlock()
	if attempted, err := plan.Apply(t.Context()); !attempted || err != nil || f.writeCount() != 1 {
		t.Fatalf("apply should write the staged VLAN: attempted=%v error=%v", attempted, err)
	}
}

func TestWriteProtectsPortsAndReportsUncertainResults(t *testing.T) {
	ctx := context.Background()
	f := newWriteFixture(t)
	disable := false
	intent := &switches.InterfaceIntent{Port: "8", Enabled: &disable}
	request := switches.Mutation{Resource: "interface", Action: "update", Interface: intent}
	for _, port := range []string{"8", "7"} {
		intent.Port = port
		if _, err := f.connection.Mutate(ctx, request, true); !errors.Is(err, switches.ErrConflict) || f.writeCount() != 0 {
			t.Fatalf("port %s was not protected: %v", port, err)
		}
	}

	intent.Port = "2"
	f.mu.Lock()
	f.ignoreWrites = true
	f.mu.Unlock()
	if _, err := f.connection.Mutate(ctx, request, true); !errors.Is(err, switches.ErrApplyUncertain) || f.writeCount() != 1 {
		t.Fatalf("unverified write did not report an uncertain apply: %v", err)
	}
}

func TestWriteRequires8021QForVLANChanges(t *testing.T) {
	f := newWriteFixture(t)
	f.mu.Lock()
	f.mode = 0
	f.mu.Unlock()
	name := "Lab"
	ports := []string{"2"}
	request := switches.Mutation{Resource: "vlan", Action: "create", VLAN: &switches.VLANIntent{
		ID: 42, Name: &name, Untagged: &ports,
	}}
	if _, err := f.connection.Mutate(context.Background(), request, true); !errors.Is(err, switches.ErrConflict) || f.writeCount() != 0 {
		t.Fatalf("VLAN write with 802.1Q disabled: %v", err)
	}
	disable := false
	// Administrative state is independent of 802.1Q mode.
	f.mutate(t, switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{
		Port: "2", Enabled: &disable,
	}}, true, 1)
}

func TestWriteStopsAfterVerifiedPVIDChangeIfLinkComesUp(t *testing.T) {
	f := newWriteFixture(t)
	f.mu.Lock()
	f.name, f.untag, f.linkAfterPVID = "Lab", 2, true
	f.mu.Unlock()
	pvid, disable := 42, false
	request := switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{
		Port: "2", PVID: &pvid, Enabled: &disable,
	}}
	_, err := f.connection.Mutate(context.Background(), request, true)
	if !errors.Is(err, switches.ErrApplyUncertain) || f.writeCount() != 1 {
		t.Fatalf("expected only the PVID write to run and a partial apply to be reported, got %v", err)
	}
}

func TestWriteRejectsConfigurationDriftBeforeFirstRequest(t *testing.T) {
	f := newWriteFixture(t)
	f.mu.Lock()
	f.changeSpeedOnRecheck = true
	f.mu.Unlock()
	disable := false
	request := switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{
		Port: "2", Enabled: &disable,
	}}
	_, err := f.connection.Mutate(context.Background(), request, true)
	if !errors.Is(err, switches.ErrConflict) || f.writeCount() != 0 {
		t.Fatalf("drift should stop apply before the first write: %v", err)
	}
}

func TestWriteDoesNotTreatNullLinkAsDown(t *testing.T) {
	f := newWriteFixture(t)
	f.mu.Lock()
	f.nullLink = true
	f.mu.Unlock()
	disable := false
	request := switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{
		Port: "2", Enabled: &disable,
	}}
	_, err := f.connection.Mutate(context.Background(), request, true)
	if err == nil || f.writeCount() != 0 {
		t.Fatalf("incomplete link inventory should stop apply, got %v", err)
	}
}

func TestWriteProtectsTaggedMembershipInCurrentPVID(t *testing.T) {
	f := newWriteFixture(t)
	f.mu.Lock()
	f.name, f.tag, f.untag, f.pvid = "Lab", 2, 4, 42
	f.mu.Unlock()
	noTagged := []string{}
	request := switches.Mutation{Resource: "vlan", Action: "update", VLAN: &switches.VLANIntent{
		ID: 42, Tagged: &noTagged,
	}}
	_, err := f.connection.Mutate(context.Background(), request, true)
	if !errors.Is(err, switches.ErrConflict) || f.writeCount() != 0 {
		t.Fatalf("removed its current PVID membership: %v", err)
	}
}

func TestConcurrentSessionIsRejectedBeforeLogin(t *testing.T) {
	f := newWriteFixture(t)
	called := false
	alias := strings.Replace(f.origin, "127.0.0.1", "localhost", 1)
	connection, err := Connect(context.Background(), alias, true, func(bool) (string, string, error) {
		called = true
		return "fixture-user", "fixture-password", nil
	})
	if connection != nil {
		connection.Close()
	}
	if !errors.Is(err, switches.ErrConflict) || called {
		t.Fatalf("second connection to the same endpoint should stop before credentials: %v, prompted %t", err, called)
	}
}

func TestEnableDot1Q(t *testing.T) {
	ctx := context.Background()
	request := switches.Mutation{Resource: "vlan_mode", Action: "enable", VLANMode: &switches.VLANModeIntent{Mode: "802.1q"}}
	for _, tc := range []struct {
		name           string
		portBasedMask  uint
		portBased, mtu int
		ignoreWrite    bool
		wantErr        error
	}{
		{"factory port-based VLAN", 0xff, 1, 0, false, nil},
		{"custom port-based VLAN", 0x7f, 1, 0, false, switches.ErrConflict},
		{"active MTU VLAN", 0xff, 0, 1, false, switches.ErrConflict},
		{"unverified enable", 0xff, 1, 0, true, switches.ErrApplyUncertain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newWriteFixture(t)
			f.mu.Lock()
			f.mode, f.lag, f.portBased, f.mtu = 0, 0, tc.portBased, tc.mtu
			f.portBasedMask, f.ignoreWrites = tc.portBasedMask, tc.ignoreWrite
			f.mu.Unlock()
			result, err := f.connection.Mutate(ctx, request, false)
			if tc.wantErr == switches.ErrConflict {
				if !errors.Is(err, tc.wantErr) || f.writeCount() != 0 {
					t.Fatalf("unsafe preview was not blocked: %v", err)
				}
				if _, err := f.connection.Mutate(ctx, request, true); !errors.Is(err, tc.wantErr) || f.writeCount() != 0 {
					t.Fatalf("unsafe apply was not blocked: %v", err)
				}
				return
			}
			if err != nil || !result.Changed || f.writeCount() != 0 {
				t.Fatalf("preview = %+v, %v; writes = %d", result, err, f.writeCount())
			}
			before, after := result.Before.(switches.VLANMode), result.After.(switches.VLANMode)
			if before.Mode != "port-based" || after.Mode != "802.1q" || len(after.VLAN1Members) != 8 || after.PVIDs["8"] != 1 {
				t.Fatalf("unexpected preview: %+v -> %+v", before, after)
			}
			if tc.wantErr != nil {
				if _, err := f.connection.Mutate(ctx, request, true); !errors.Is(err, tc.wantErr) || f.writeCount() != 1 {
					t.Fatalf("unverified enable did not return uncertain: %v", err)
				}
				return
			}
			f.mutate(t, request, true, 1)
			f.mutate(t, request, false, 1)
		})
	}
}

type writeFixture struct {
	mu                   sync.Mutex
	connection           *switches.Connection
	origin               string
	mode                 int
	writes               int
	ignoreWrites         bool
	linkAfterPVID        bool
	changeSpeedOnRecheck bool
	settingsReads        int
	nullLink             bool
	name                 string
	tag, untag           uint
	pvid                 int
	admin                int
	lag                  int
	portBased, mtu       int
	portBasedMask        uint
}

func newWriteFixture(t *testing.T) *writeFixture {
	t.Helper()
	f := &writeFixture{mode: 1, pvid: 1, admin: 1, lag: 1}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch r.URL.Path {
		case "/":
			fmt.Fprint(w, `<script>var g_title='TL-SG108E';frmOp("name=topFrame src=Top.htm");frmOp("name=bottomLeftFrame src=Menu.htm")</script>`)
		case loginPath:
			fmt.Fprint(w, `<script>var logonInfo = new Array(0, 0);</script>`)
		case logoutPath:
		case identityPath:
			fmt.Fprint(w, `<script>var info_ds = {hardwareStr:["TL-SG108E 4.0"], firmwareStr:["1.0.0 Build 20211021 Rel.58928"], macStr:["02:00:00:00:00:42"]};</script>`)
		case portPath:
			f.settingsReads++
			link := "0"
			if f.linkAfterPVID && f.pvid != 1 {
				link = "6"
			}
			if f.nullLink {
				link = "null"
			}
			speed := 1
			if f.changeSpeedOnRecheck && f.settingsReads > 1 {
				speed = 4
			}
			fmt.Fprintf(w, `<script>var all_info = {state:[1,%d,1,1,1,1,1,1,0,0], spd_cfg:[%d,6,1,1,1,1,1,1,0,0],
spd_act:[0,%s,0,0,0,0,0,6,0,0], fc_cfg:[0,1,0,0,0,0,0,0,0,0], fc_act:[0,0,0,0,0,0,0,0,0,0], trunk_info:[0,0,0,0,0,%d,%d,0,0,0]};</script>`, f.admin, speed, link, f.lag, f.lag)
		case vlanPath:
			switch {
			case f.mode == 0:
				fmt.Fprint(w, `<script>var qvlan_ds = {state:0, portNum:8, count:0, maxVids:32,
vids:[], names:[], tagMbrs:[], untagMbrs:[]};</script>`)
			case f.name == "":
				fmt.Fprint(w, `<script>var qvlan_ds = {state:1, portNum:8, count:1, maxVids:32,
vids:[1], names:['Default'], tagMbrs:[0], untagMbrs:[0xff]};</script>`)
			default:
				fmt.Fprintf(w, `<script>var qvlan_ds = {state:1, portNum:8, count:2, maxVids:32,
vids:[1,42], names:["Default",%q], tagMbrs:[0,%#x], untagMbrs:[0xff,%#x]};</script>`, f.name, f.tag, f.untag)
			}
		case pvidPath:
			fmt.Fprintf(w, `<script>var pvid_ds = {state:%d, portNum:8, pvids:[1,%d,1,1,1,1,1,1]};</script>`, f.mode, f.pvid)
		case "/VlanPortBasicRpm.htm":
			if f.portBased == 1 {
				fmt.Fprintf(w, `<script>var pvlan_ds = {state:1, portNum:8, vids:[1], count:1, mbrs:[%#x]};</script>`, f.portBasedMask)
			} else {
				fmt.Fprint(w, `<script>var pvlan_ds = {state:0, portNum:8, vids:[], count:0, mbrs:[]};</script>`)
			}
		case "/VlanMtuRpm.htm":
			fmt.Fprintf(w, `<script>var mtu_ds = {state:%d, portNum:8, uplinkPort:1};</script>`, f.mtu)
		case "/qvlanSet.cgi", "/vlanPvidSet.cgi", "/port_setting.cgi":
			f.writes++
			if r.Method != http.MethodGet {
				t.Errorf("expected a native GET form, got %s", r.Method)
			}
			query := r.URL.Query()
			switch r.URL.Path {
			case "/qvlanSet.cgi":
				switch {
				case query.Get("qvlan_mode") == "Apply" && query.Get("qvlan_en") == "1" && len(query) == 2:
					if !f.ignoreWrites {
						f.mode, f.portBased = 1, 0
					}
				case query.Get("qvlan_add") == "Add/Modify" && query.Get("vid") == "42":
					f.name, f.tag, f.untag = query.Get("vname"), 0, 0
					for port := range portCount {
						switch query.Get("selType_" + strconv.Itoa(port+1)) {
						case "0":
							f.untag |= 1 << port
						case "1":
							f.tag |= 1 << port
						case "2":
						default:
							t.Errorf("missing or invalid membership for port %d", port+1)
						}
					}
				case query.Get("qvlan_del") == "Delete" && query.Get("selVlans") == "42":
					f.name = ""
				default:
					t.Error("unexpected VLAN form")
				}
			case "/vlanPvidSet.cgi":
				if query.Get("pbm") != "2" {
					t.Error("PVID write changed the wrong port mask")
				}
				f.pvid, _ = strconv.Atoi(query.Get("pvid"))
			case "/port_setting.cgi":
				if query.Get("portid") != "2" || query.Get("speed") != "6" || query.Get("flowcontrol") != "1" {
					t.Error("port settings form did not preserve speed or flow control")
				}
				if !f.ignoreWrites {
					f.admin, _ = strconv.Atoi(query.Get("state"))
				}
			}
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	connection, err := Connect(context.Background(), server.URL, true, func(bool) (string, string, error) {
		return "fixture-user", "fixture-password", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(connection.Close)
	f.connection = connection
	f.origin = server.URL
	return f
}

func (f *writeFixture) writeCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.writes
}

func (f *writeFixture) mutate(t *testing.T, request switches.Mutation, changed bool, writes int) switches.Result {
	t.Helper()
	result, err := f.connection.Mutate(context.Background(), request, true)
	if err != nil || result.Changed != changed || f.writeCount() != writes {
		t.Fatalf("%s %s: %+v, %v; writes = %d, want %d", strings.ToUpper(request.Resource), request.Action, result, err, f.writeCount(), writes)
	}
	return result
}
