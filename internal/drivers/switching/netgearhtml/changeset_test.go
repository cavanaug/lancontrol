package netgearhtml

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestGS324TChangeSetVerifiesUnchangedConfiguration(t *testing.T) {
	guardFailure := errors.New("additional configuration changed")
	for _, tc := range []struct {
		name                    string
		alterDraft              func([]changeset.Operation[switches.Mutation])
		stalePhysical           bool
		staleLogical            bool
		guarded                 bool
		plannedWrite            bool
		wantPreview, wantCommit error
	}{
		{name: "exported configuration"},
		{name: "guard confirms exported configuration", guarded: true},
		{name: "guard rejects after native write preflight", guarded: true, plannedWrite: true, wantCommit: guardFailure},
		{name: "rename protected VLAN", alterDraft: func(ops []changeset.Operation[switches.Mutation]) {
			ops[0].Mutation.VLAN.Name = new("Renamed")
		}, wantPreview: switches.ErrUnsupported},
		{name: "stale VLAN definition", alterDraft: func(ops []changeset.Operation[switches.Mutation]) {
			ops[1].Mutation.VLAN.Expected.Name = "Old"
		}, wantPreview: switches.ErrConflict},
		{name: "change physical admin", alterDraft: func(ops []changeset.Operation[switches.Mutation]) {
			ops[5].Mutation.Interface.Enabled = new(false)
		}, wantPreview: switches.ErrUnsupported},
		{name: "change logical description", alterDraft: func(ops []changeset.Operation[switches.Mutation]) {
			ops[2].Mutation.Interface.Description = new("Different")
		}, wantPreview: switches.ErrUnsupported},
		{name: "missing logical description is not an empty description", alterDraft: func(ops []changeset.Operation[switches.Mutation]) {
			ops[2].Mutation.Interface.Port = "l2"
			ops[2].Mutation.Interface.Description = new("")
		}, wantPreview: switches.ErrUnsupported},
		{name: "missing logical admin is not disabled", alterDraft: func(ops []changeset.Operation[switches.Mutation]) {
			ops[3].Mutation.Interface.Port = "l2"
		}, wantPreview: switches.ErrUnsupported},
		{name: "additional unsupported field", alterDraft: func(ops []changeset.Operation[switches.Mutation]) {
			ops[4].Mutation.Interface.Admission = new("all")
		}, wantPreview: switches.ErrUnsupported},
		{name: "duplicate physical description", alterDraft: func(ops []changeset.Operation[switches.Mutation]) {
			ops[5].Mutation.Interface = ops[4].Mutation.Interface
		}, wantPreview: switches.ErrUnsupported},
		{name: "stale staged description", alterDraft: func(ops []changeset.Operation[switches.Mutation]) {
			ops[4].Mutation.Interface.ExpectedDescription = new("Old")
		}, wantPreview: switches.ErrConflict},
		{name: "stale physical description after preview", stalePhysical: true, wantCommit: switches.ErrConflict},
		{name: "stale logical admin after preview", staleLogical: true, wantCommit: switches.ErrConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("XDG_STATE_HOME", t.TempDir())
			base := isolatedCapabilityFixture("ChangeSet")
			var stalePhysical, staleLogical atomic.Bool
			var writes, membershipReads atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/ipConfiguration.html", pvidPath, pvidPath + "/a1", vlanPath:
					if r.Method != http.MethodGet && (r.URL.Path != pvidPath+"/a1" || r.FormValue("submit_flag") != "1") {
						writes.Add(1)
					}
					if tc.plannedWrite && r.URL.Path == pvidPath+"/a1" {
						var page strings.Builder
						mirrorGuardFixture(&page, r, false, false, false)
						fmt.Fprint(w, strings.ReplaceAll(page.String(), "</tr>",
							`<td id="1_2_13"><input type=hidden value="None"></td><td id="1_2_14"><input type=hidden value="None"></td></tr>`))
						return
					}
					mirrorGuardFixture(w, r, false, false, false)
				case membershipPath:
					membershipReads.Add(1)
					changeSetMembershipFixture(w)
				case statusPath:
					description := "Rack 2 uplink"
					if stalePhysical.Load() {
						description = "Reassigned"
					}
					changeSetPortStatusFixture(w, description)
				case lagConfigurationPath:
					admin := "Disabled"
					if staleLogical.Load() {
						admin = "Enabled"
					}
					changeSetLAGFixture(w, admin)
				case statusPath + "/a1", lagConfigurationPath + "/a1", vlanConfigPath + "/a1", membershipAction:
					writes.Add(1)
					http.Error(w, "unexpected configuration write", http.StatusBadRequest)
				default:
					base.serve(t, w, r)
				}
			}))
			t.Cleanup(server.Close)
			ctx := t.Context()
			conn, err := Connect(ctx, server.URL, true, func(bool) (string, string, error) { return "", "fixture-password", nil })
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(conn.Close)
			if conn.ChangeSet == nil {
				t.Fatal("missing GS324T change-set service")
			}

			// Model the native draft of a running-config export: a named
			// protected VLAN, a declaration resolved with a native baseline,
			// and separate description and shutdown lines per interface.
			tagged := []string{}
			ops := []changeset.Operation[switches.Mutation]{
				{Step: 1, Mutation: switches.Mutation{Resource: "vlan", Action: "update", VLAN: &switches.VLANIntent{ID: 1, Name: new("Default")}}},
				{Step: 2, Mutation: switches.Mutation{Resource: "vlan", Action: "update", VLAN: &switches.VLANIntent{
					ID: 40, Tagged: &tagged, Expected: &switches.VLAN{ID: 40, Name: "Test", Tagged: tagged, Untagged: []string{"g20"}},
				}}},
				changeSetPortOperation(3, switches.InterfaceIntent{Port: "l1", Description: new("Core uplink")}),
				changeSetPortOperation(4, switches.InterfaceIntent{Port: "l1", Enabled: new(false)}),
				changeSetPortOperation(5, switches.InterfaceIntent{Port: "g20", Description: new("Rack 2 uplink")}),
			}
			for port := 1; port <= 26; port++ {
				ops = append(ops, changeSetPortOperation(port+5, switches.InterfaceIntent{Port: fmt.Sprintf("g%d", port), Enabled: new(true)}))
			}
			if tc.plannedWrite {
				ops[1].Mutation.VLAN = &switches.VLANIntent{ID: 40, Name: new("Test"), Tagged: new([]string{"g1"})}
			}
			if tc.alterDraft != nil {
				tc.alterDraft(ops)
			}
			preview, err := conn.ChangeSet.PreviewChangeSet(ctx, ops)
			if !errors.Is(err, tc.wantPreview) || writes.Load() != 0 {
				t.Fatalf("preview = %+v, %v; writes = %d", preview.Steps, err, writes.Load())
			}
			if tc.wantPreview != nil {
				return
			}
			if tc.plannedWrite {
				if len(preview.Steps) != len(ops) || preview.Steps[1].Status != "planned" {
					t.Fatalf("preview = %+v, want a planned VLAN membership addition", preview.Steps)
				}
			} else {
				checkUnchangedChangeSet(t, ops, preview.Steps)
			}
			stalePhysical.Store(tc.stalePhysical)
			staleLogical.Store(tc.staleLogical)
			var result changeset.Result
			if tc.guarded {
				guarded, ok := conn.ChangeSet.(changeset.GuardedService[switches.Mutation])
				if !ok {
					t.Fatal("missing guarded GS324T change-set service")
				}
				called := false
				result, err = guarded.CommitGuardedChangeSet(ctx, ops, &preview, func(ctx context.Context) error {
					called = true
					if tc.plannedWrite && membershipReads.Load() != 2 {
						t.Errorf("guard called before native write preflight: %d membership reads", membershipReads.Load())
					}
					lock, lockErr := lockWrite(base.beforeSerial)
					if lockErr == nil {
						lock.Close()
					}
					if !errors.Is(lockErr, switches.ErrConflict) {
						t.Errorf("guard ran without the native apply lock: %v", lockErr)
					}
					if _, readErr := conn.VLAN.VLANs(ctx); readErr != nil {
						t.Errorf("native read from guard: %v", readErr)
					}
					return tc.wantCommit
				})
				if !called || err != tc.wantCommit {
					t.Fatalf("guard called = %t; commit error = %v, want %v", called, err, tc.wantCommit)
				}
			} else {
				result, err = conn.ChangeSet.CommitChangeSet(ctx, ops, &preview)
			}
			if !errors.Is(err, tc.wantCommit) || result.Attempted || writes.Load() != 0 {
				t.Fatalf("commit = %+v, %v; writes = %d", result, err, writes.Load())
			}
			if tc.wantCommit == nil {
				checkUnchangedChangeSet(t, ops, result.Steps)
			}
		})
	}
}

func changeSetMembershipFixture(w io.Writer) {
	slots := make([]string, 34)
	for i := range slots {
		slots[i] = "0"
	}
	slots[19] = "2"
	fmt.Fprint(w, `<form method=post action="`+membershipAction+`">
<select name="vlanId"><option value="40" selected>40</option></select>
<select name="select"><option value="UntagAll" selected>UntagAll</option></select>`)
	for name, value := range map[string]string{
		"CSRFToken": "fixture", "err_flag": "0", "err_msg": "", "vlan_name": "Test", "vlan_type": "Static",
		"hiddenTagged": "", "hiddenUnTagged": "0/20,", "hiddenMem": strings.Join(slots, ",") + ",", "submt": "0",
		"cncel": "0", "port_id": "0", "selectedPorts": "", "ignoreMouseUp": "", "mouseX": "", "mouseY": "",
		"processedClick": "", "unitRowState": "1",
	} {
		fmt.Fprintf(w, `<input type=hidden name=%q value=%q>`, name, value)
	}
	fmt.Fprint(w, "</form>")
}

func changeSetPortOperation(step int, intent switches.InterfaceIntent) changeset.Operation[switches.Mutation] {
	return changeset.Operation[switches.Mutation]{Step: step, Mutation: switches.Mutation{Resource: "interface", Action: "update", Interface: &intent}}
}

func checkUnchangedChangeSet(t *testing.T, ops []changeset.Operation[switches.Mutation], steps []changeset.Step) {
	t.Helper()
	if len(steps) != len(ops) {
		t.Fatalf("got %d steps, want %d", len(steps), len(ops))
	}
	for i, step := range steps {
		if step.Step != ops[i].Step || step.Status != "unchanged" || step.Before == nil || step.After == nil || step.Persistence != nil {
			t.Fatalf("step %d = %+v, want unchanged with native before and after state", i, step)
		}
	}
}

func changeSetPortStatusFixture(w io.Writer, description string) {
	fmt.Fprint(w, `<table id=tbl1><tr><td id=1_2_1>Port</td></tr>`)
	for i := 1; i <= 26; i++ {
		name, kind := "", "Normal"
		if i == 20 {
			name, kind = description, "Trunk Member"
		}
		fmt.Fprint(w, "<tr>")
		for column, value := range map[int]string{
			1: fmt.Sprintf("g%d", i), 2: name, 4: kind, 6: "Enable", 17: "Auto",
			18: "Auto", 9: "Unknown", 10: "Link Down", 20: "Disable",
		} {
			fmt.Fprintf(w, `<td id="1_2_%d"><input type=hidden value=%q></td>`, column, value)
		}
		fmt.Fprint(w, "</tr>")
	}
	fmt.Fprint(w, "</table>")
}

func changeSetLAGFixture(w io.Writer, admin string) {
	fmt.Fprint(w, `<table id=tbl1 aid=1_1><tr><th id=1_1_3>LAG ID</th></tr>`)
	for i := 1; i <= 8; i++ {
		fmt.Fprintf(w, `<tr><td id=1_1_3><input type=hidden value="l%d"></td>
<td id=1_1_9><input type=hidden value="Static"></td><td id=1_1_10><input type=hidden value=""></td>`, i)
		if i == 1 {
			fmt.Fprintf(w, `<td id=1_1_2><input type=hidden value="Core uplink"></td><td id=1_1_4><input type=hidden value=%q></td>`, admin)
		}
		fmt.Fprint(w, "</tr>")
	}
	fmt.Fprint(w, "</table>")
}

func TestGS324TChangeSetNameAssertionPreservesMembershipScope(t *testing.T) {
	state := changeSetState{writeState: writeState{
		management: 1,
		vlans: []switches.VLAN{
			{ID: 1, Name: "Default", Untagged: []string{"g1", "g2"}},
			{ID: 40, Name: "Voice-VLAN", Tagged: []string{"g2"}},
		},
		ports: []portVLANRow{
			{PortVLAN: switches.PortVLAN{Port: "g1", PVID: 1}, untagged: []int{1}, membershipKnown: true},
			{PortVLAN: switches.PortVLAN{Port: "g2", PVID: 1}, untagged: []int{1}, tagged: []int{40}, membershipKnown: true},
		},
		status: []portStatusRow{
			{kind: "Normal", PortStatus: switches.PortStatus{Port: "g1", LinkUp: new(true)}},
			{kind: "Normal", PortStatus: switches.PortStatus{Port: "g2", LinkUp: new(false)}},
		},
	}}
	for _, tc := range []struct {
		name   string
		intent switches.VLANIntent
		want   error
	}{
		{name: "qualified membership addition on a named VLAN", intent: switches.VLANIntent{
			ID: 40, Name: new("Voice-VLAN"), Tagged: new([]string{"g1", "g2"}),
		}},
		{name: "unchanged name does not override management protection", intent: switches.VLANIntent{
			ID: 1, Name: new("Default"), Tagged: new([]string{"g1"}), Untagged: new([]string{"g2"}),
		}, want: switches.ErrConflict},
		{name: "unchanged name does not permit removing tagged membership", intent: switches.VLANIntent{
			ID: 40, Name: new("Voice-VLAN"), Tagged: new([]string{}),
		}, want: switches.ErrUnsupported},
		{name: "unchanged name does not bypass member validation", intent: switches.VLANIntent{
			ID: 40, Name: new("Voice-VLAN"), Tagged: new([]string{"g2", "g2"}),
		}, want: switches.ErrInvalidRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			op := changeset.Operation[switches.Mutation]{
				Step: 1, Mutation: switches.Mutation{Resource: "vlan", Action: "update", VLAN: &tc.intent},
			}
			change, err := state.planChangeSetStep(op, map[int]bool{}, map[int]changeSetPortFields{}, nil)
			if !errors.Is(err, tc.want) {
				t.Fatalf("plan = %+v, %v; want %v", change.preview, err, tc.want)
			}
			if tc.want != nil {
				return
			}
			if change.preview.Status != "planned" || change.xui != nil || change.membership == nil ||
				change.membership.Name != nil || !slices.Equal(*change.membership.Tagged, []string{"g1", "g2"}) {
				t.Fatalf("plan = %+v, membership = %+v; want a membership-only native operation", change.preview, change.membership)
			}
		})
	}
}
