package netgearhtml

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestGS324TManagementLAGMemberAdmin(t *testing.T) {
	for _, tc := range []struct {
		name          string
		staged        bool
		both          bool
		peerActive    bool
		standalone    bool
		standaloneLAG bool
		tagged        bool
		nonManagement bool
		missingPolicy bool
		enable        bool
		lateLoss      bool
		blocked       bool
		bootDrift     string
	}{
		{name: "one shot last member", blocked: true},
		{name: "one shot last member on tagged management VLAN", tagged: true, blocked: true},
		{name: "one shot missing logical membership evidence", peerActive: true, missingPolicy: true, blocked: true},
		{name: "one shot contradictory standalone status", standalone: true, standaloneLAG: true, blocked: true},
		{name: "one shot preserves active peer", peerActive: true},
		{name: "one shot non-management LAG", nonManagement: true},
		{name: "one shot loses active peer during validation", peerActive: true, lateLoss: true, blocked: true},
		{name: "one shot recovery enable with unconfirmed membership policy", enable: true, missingPolicy: true},
		{name: "staged last member", staged: true, blocked: true},
		{name: "staged two shutdowns lose the last member", staged: true, both: true, peerActive: true, blocked: true},
		{name: "staged two shutdowns preserve standalone management", staged: true, both: true, peerActive: true, standalone: true},
		{name: "staged loses active peer after preflight", staged: true, peerActive: true, lateLoss: true, blocked: true},
		{name: "staged recovery enable", staged: true, enable: true},
		{name: "one shot boot drift after authentication", peerActive: true, bootDrift: "preview"},
		{name: "one shot boot drift during native prewrite", peerActive: true, bootDrift: "prewrite"},
		{name: "one shot boot drift after native submission", peerActive: true, bootDrift: "readback"},
		{name: "staged boot drift after authentication", staged: true, peerActive: true, bootDrift: "preview"},
		{name: "staged boot drift after preview", staged: true, peerActive: true, bootDrift: "commit"},
		{name: "staged boot drift during native prewrite", staged: true, peerActive: true, bootDrift: "prewrite"},
		{name: "staged boot drift after native submission", staged: true, peerActive: true, bootDrift: "readback"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := isolatedCapabilityFixture("MemberAdminGuard")
			var disabled, writes, groupReads atomic.Int32
			var lateLoss, identityChanged, nativeApply atomic.Bool
			if tc.enable {
				disabled.Store(1)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mask := disabled.Load()
				switch r.URL.Path {
				case identityPath:
					var body strings.Builder
					fixture.systemInfo(&body)
					page := body.String()
					if identityChanged.Load() {
						page = strings.Replace(page, rebootBootloader, "B1.0.0.6", 1)
					}
					io.WriteString(w, page)
				case "/ipConfiguration.html":
					mirrorGuardFixture(w, r, false, false, false)
				case pvidPath, pvidPath + "/a1":
					var body strings.Builder
					pvid := 1
					if tc.tagged || tc.nonManagement {
						pvid = 20
					}
					accessVLANFixturePVID(&body, r.FormValue("v_1_1_1_extn"), pvid, 0)
					page := body.String()
					page = editMemberAdminFixtureRow(page, "l1", func(row string) string {
						if tc.tagged {
							row = strings.Replace(row, `v_1_2_12" value="None"`, `v_1_2_12" value="1"`, 1)
						}
						if tc.missingPolicy {
							row = strings.Replace(row, "id=1_2_13", "id=unknown", 1)
						}
						return row
					})
					io.WriteString(w, page)
				case vlanPath:
					ports, other := "g1-g26,l1", ""
					if tc.tagged || tc.nonManagement {
						other = "l1"
						if tc.nonManagement {
							ports = "g1-g26"
						}
					} else if mask == 3 || tc.enable && mask == 1 {
						ports = "g1-g26"
					}
					fmt.Fprintf(w, `<table id=tbl1><tr><td id=1_2_1>VLAN ID</td></tr>
<tr><td id=1_2_1><input type=hidden value=1></td><td id=1_2_2><input type=hidden value=Default></td><td id=1_2_4><input type=hidden value=%q></td></tr>
<tr><td id=1_2_1><input type=hidden value=20></td><td id=1_2_2><input type=hidden value=SRV></td><td id=1_2_4><input type=hidden value=%q></td></tr></table>`, ports, other)
				case statusPath:
					memberAdminFixtureStatus(w, mask, tc.standalone)
				case statusPath + "/a1":
					writes.Add(1)
					if tc.bootDrift == "readback" {
						identityChanged.Store(true)
					}
					for i := range 2 {
						prefix := fmt.Sprintf("1.%d.26.", i+8)
						if r.FormValue(prefix+"gecb_1_2") == "on" && r.FormValue(prefix+"v_1_2_1") == fmt.Sprintf("g%d", i+9) {
							switch r.FormValue(prefix + "v_1_2_6") {
							case "Disable":
								disabled.Or(1 << i)
							case "Enable":
								disabled.And(^(1 << i))
							default:
								t.Error("unexpected native admin mode")
							}
							capabilityFormStart(w, strings.TrimPrefix(statusPath, "/"))
							io.WriteString(w, "</form>")
							return
						}
					}
					t.Error("unexpected native admin port selection")
				case lagConfigurationPath:
					read := groupReads.Add(1)
					var active []string
					if mask&1 == 0 {
						active = append(active, "g9")
					}
					if tc.peerActive && mask&2 == 0 && !lateLoss.Load() && (tc.staged || !tc.lateLoss || read == 1) {
						active = append(active, "g10")
					}
					var body strings.Builder
					changeSetLAGFixture(&body, "Enabled")
					io.WriteString(w, strings.Replace(body.String(), `id=1_1_10><input type=hidden value=""`,
						fmt.Sprintf(`id=1_1_10><input type=hidden value=%q`, strings.Join(active, " ")), 1))
				case lagMembersPath:
					slot := r.URL.Query().Get("p")
					if tc.bootDrift == "prewrite" && nativeApply.Load() && slot == "8" && (tc.staged || groupReads.Load() == 2) {
						identityChanged.Store(true)
					}
					members := ""
					if slot == "1" {
						members = "g9 g10"
					} else if slot == "2" && tc.standaloneLAG {
						members = "g1"
					}
					fmt.Fprintf(w, `<form><select aid=lag name=lag><option selected>LAG %s</option></select>
<input type=hidden id=hiddenPortMem name=hiddenPortMem value=%q></form>`, slot, members)
				default:
					fixture.serve(t, w, r)
				}
			}))
			defer server.Close()
			ctx := t.Context()
			conn, err := Connect(ctx, server.URL, true, func(bool) (string, string, error) { return "", "fixture-password", nil })
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			mutation := switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "g9", Enabled: &tc.enable}}
			checkBlocked := func(err error) {
				t.Helper()
				if !errors.Is(err, switches.ErrConflict) || writes.Load() != 0 {
					t.Fatalf("expected pre-write conflict, got %v; writes=%d", err, writes.Load())
				}
			}
			checkUncertain := func(err error) {
				t.Helper()
				if !errors.Is(err, switches.ErrApplyUncertain) || writes.Load() != 1 {
					t.Fatalf("expected uncertain after one native write, got %v; writes=%d", err, writes.Load())
				}
			}
			if tc.bootDrift == "preview" {
				identityChanged.Store(true)
			}
			if tc.staged {
				ops := []changeset.Operation[switches.Mutation]{{Step: 1, Mutation: mutation}}
				if tc.both {
					ops = append(ops, changeset.Operation[switches.Mutation]{Step: 2, Mutation: switches.Mutation{
						Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "g10", Enabled: new(false)},
					}})
				}
				preview, err := conn.ChangeSet.PreviewChangeSet(ctx, ops)
				if tc.blocked && !tc.lateLoss || tc.bootDrift == "preview" {
					checkBlocked(err)
					result, err := conn.ChangeSet.CommitChangeSet(ctx, ops, nil)
					checkBlocked(err)
					if result.Attempted {
						t.Fatalf("blocked batch attempted a write: %+v", result)
					}
					return
				}
				if err != nil || len(preview.Steps) != len(ops) || writes.Load() != 0 {
					t.Fatalf("preview: %+v, %v; writes=%d", preview.Steps, err, writes.Load())
				}
				if tc.bootDrift == "commit" {
					identityChanged.Store(true)
				}
				result, err := conn.ChangeSet.(changeset.GuardedService[switches.Mutation]).CommitGuardedChangeSet(ctx, ops, &preview, func(_ context.Context) error {
					lateLoss.Store(tc.lateLoss)
					nativeApply.Store(true)
					return nil
				})
				if tc.bootDrift == "readback" {
					checkUncertain(err)
					if !result.Attempted {
						t.Fatalf("native write was not reported as attempted: %+v", result)
					}
					return
				}
				if tc.blocked || tc.bootDrift != "" {
					checkBlocked(err)
					if result.Attempted {
						t.Fatalf("blocked batch attempted a write: %+v", result)
					}
					return
				}
				if err != nil || !result.Attempted || int(writes.Load()) != len(ops) {
					t.Fatalf("commit: %+v, %v; writes=%d", result, err, writes.Load())
				}
				for _, step := range result.Steps {
					if step.Status != "verified" {
						t.Fatalf("missing verified admin readback: %+v", step)
					}
				}
			} else {
				result, err := conn.InterfaceWrite.Mutate(ctx, mutation, false)
				if tc.blocked || tc.bootDrift == "preview" {
					checkBlocked(err)
					groupReads.Store(0)
					_, err = conn.InterfaceWrite.Mutate(ctx, mutation, true)
					checkBlocked(err)
					return
				}
				if err != nil || !result.Changed || writes.Load() != 0 {
					t.Fatalf("plan: %+v, %v; writes=%d", result, err, writes.Load())
				}
				groupReads.Store(0)
				nativeApply.Store(true)
				result, err = conn.InterfaceWrite.Mutate(ctx, mutation, true)
				if tc.bootDrift == "readback" {
					checkUncertain(err)
					return
				}
				if tc.bootDrift == "prewrite" {
					checkBlocked(err)
					return
				}
				if err != nil || !result.Changed || writes.Load() != 1 {
					t.Fatalf("apply: %+v, %v; writes=%d", result, err, writes.Load())
				}
			}
			want := int32(1)
			if tc.both {
				want = 3
			} else if tc.enable {
				want = 0
			}
			if disabled.Load() != want {
				t.Fatalf("native disabled mask = %b, want %b", disabled.Load(), want)
			}
		})
	}
}

func editMemberAdminFixtureRow(page, port string, edit func(string) string) string {
	label := strings.Index(page, `value="`+port+`"`)
	if label < 0 {
		return page
	}
	start := strings.LastIndex(page[:label], "<tr>")
	end := start + strings.Index(page[start:], "</tr>")
	return page[:start] + edit(page[start:end]) + page[end:]
}

func memberAdminFixtureStatus(w io.Writer, disabled int32, standalone bool) {
	capabilityFormStart(w, strings.TrimPrefix(statusPath, "/"))
	fmt.Fprint(w, `<input type=hidden name=v_1_4_1 value=g1><input type=hidden name=v_1_5_1 value="">
<table id=tbl1><tr><td id=1_2_1>Port</td></tr>`)
	for i := range physicalPorts {
		label := "g" + strconv.Itoa(i+1)
		kind, admin, link := "Normal", "Enable", "Link Down"
		switch {
		case i == 8 || i == 9:
			kind, link = "Trunk Member", "Link Up"
			if disabled&(1<<(i-8)) != 0 {
				admin, link = "Disable", "Link Down"
			}
		case i == 0 && standalone:
			link = "Link Up"
		}
		prefix := fmt.Sprintf("1.%d.26.", i)
		fmt.Fprintf(w, `<tr><td><input type=checkbox name="%sgecb_1_2"></td>`, prefix)
		for column, value := range map[int]string{
			1: label, 2: "", 4: kind, 6: admin, 7: "Enable", 9: "Unknown", 10: link, 11: "Enable", 12: "1500",
			13: label, 15: "02:00:00:00:00:01", 16: label, 17: "Auto", 18: "Auto", 20: "Disable",
		} {
			fmt.Fprintf(w, `<td id=1_2_%d><input type=hidden name="%sv_1_2_%d" value=%q></td>`, column, prefix, column, value)
		}
		fmt.Fprint(w, "</tr>")
	}
	fmt.Fprint(w, "</table></form>")
}
