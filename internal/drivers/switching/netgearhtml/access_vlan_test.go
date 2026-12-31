package netgearhtml

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestGS324TLogicalAccessVLANMove(t *testing.T) {
	for _, test := range []struct {
		name           string
		staleMembers   bool
		noManagement   bool
		uncertain      bool
		omitFromStatus bool
		drift          string
		when           string
	}{
		{name: "active LAG"},
		{name: "inactive LAG", omitFromStatus: true},
		{name: "stale members", staleMembers: true},
		{name: "no alternate management port", noManagement: true},
		{name: "readback differs", uncertain: true},
		{name: "boot drift before preview", drift: "boot", when: "preview"},
		{name: "missing boot at commit", drift: "missing boot", when: "commit"},
		{name: "boot drift after preview", drift: "boot", when: "commit"},
		{name: "stable replacement serial before unpreviewed commit", drift: "serial", when: "unpreviewed"},
		{name: "boot drift after commit preflight", drift: "boot", when: "apply"},
		{name: "serial drift during live form validation", drift: "serial", when: "form"},
		{name: "boot drift after native write", drift: "boot", when: "readback"},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := isolatedCapabilityFixture("LogicalAccessVLAN")
			var vlan, forbidden, writes atomic.Int32
			var membersChanged, identityChanged, applying atomic.Bool
			vlan.Store(1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				current := int(vlan.Load())
				switch r.URL.Path {
				case identityPath:
					var body strings.Builder
					fixture.systemInfo(&body)
					page := body.String()
					if identityChanged.Load() {
						switch test.drift {
						case "boot":
							page = strings.Replace(page, rebootBootloader, "B1.0.0.6", 1)
						case "missing boot":
							page = strings.Replace(page, "<td>Boot Version</td>", "", 1)
							page = strings.Replace(page, "<td>"+rebootBootloader+"</td>", "", 1)
						case "serial":
							page = strings.Replace(page, fixture.beforeSerial, "OtherFixtureChassis", 1)
						}
					}
					io.WriteString(w, page)
				case "/ipConfiguration.html":
					mirrorGuardFixture(w, r, false, false, false)
				case pvidPath, pvidPath + "/a1":
					view := r.FormValue("v_1_1_1_extn")
					if test.when == "form" && applying.Load() && view == "LAG" {
						identityChanged.Store(true)
					}
					if r.FormValue("submit_flag") == "8" {
						prefix := "1.0.8.v_1_2_"
						target := "20"
						if current == 20 {
							target = "1"
						}
						if view != "LAG" || r.FormValue("v_1_1_2") != "^Channel$" ||
							r.FormValue("1.0.8.gecb_1_2") != "on" || r.FormValue(prefix+"1") != "l1" ||
							r.FormValue(prefix+"4") != target || r.FormValue(prefix+"41") != target ||
							r.FormValue(prefix+"42") != "None" || r.FormValue(prefix+"5") != "Admit All" ||
							r.FormValue(prefix+"6") != "Disable" {
							t.Errorf("unexpected logical PVID/XUI write: %v", r.PostForm)
						}
						writes.Add(1)
						if test.when == "readback" {
							identityChanged.Store(true)
						}
						if !test.uncertain {
							next, _ := strconv.Atoi(target)
							forbidden.Store(int32(current))
							vlan.Store(int32(next))
						}
					}
					accessVLANFixturePVID(w, view, int(vlan.Load()), int(forbidden.Load()))
				case vlanPath:
					defaultPorts := "g1-g26"
					newPorts := ""
					if !test.omitFromStatus {
						if current == 1 {
							defaultPorts += ",l1"
						} else {
							newPorts = "l1"
						}
					}
					fmt.Fprintf(w, `<table id=tbl1><tr><td id=1_2_1>VLAN ID</td></tr>
<tr><td id=1_2_1><input type=hidden value=1></td><td id=1_2_2><input type=hidden value=Default></td><td id=1_2_4><input type=hidden value=%q></td></tr>
<tr><td id=1_2_1><input type=hidden value=20></td><td id=1_2_2><input type=hidden value=SRV></td><td id=1_2_4><input type=hidden value=%q></td></tr></table>`, defaultPorts, newPorts)
				case statusPath:
					var body strings.Builder
					changeSetPortStatusFixture(&body, "")
					page := body.String()
					for _, port := range []string{"g9", "g10", "g11"} {
						label := strings.Index(page, `value="`+port+`"`)
						start := strings.LastIndex(page[:label], "<tr>")
						end := start + strings.Index(page[start:], "</tr>")
						page = page[:start] + strings.Replace(page[start:end], `value="Normal"`, `value="Trunk Member"`, 1) + page[end:]
					}
					if !test.noManagement {
						page = strings.Replace(page, `value="Link Down"`, `value="Link Up"`, 1)
					}
					io.WriteString(w, page)
				case lagConfigurationPath:
					var body strings.Builder
					changeSetLAGFixture(&body, "Enabled")
					page := strings.Replace(body.String(), `value="Static"`, `value="LACP"`, 1)
					if !test.omitFromStatus {
						page = strings.Replace(page, `id=1_1_10><input type=hidden value=""`, `id=1_1_10><input type=hidden value="g9"`, 1)
					}
					io.WriteString(w, page)
				case lagMembersPath:
					slot := r.URL.Query().Get("p")
					members := ""
					if slot == "1" {
						members = "g9 g10"
						if membersChanged.Load() {
							members = "g9 g11"
						}
					}
					fmt.Fprintf(w, `<form><select aid=lag name=lag><option selected>LAG %s</option></select>
<input type=hidden id=hiddenPortMem name=hiddenPortMem value=%q></form>`, slot, members)
				case membershipPath, membershipAction:
					id, _ := strconv.Atoi(r.FormValue("vlanId"))
					if id == 0 {
						id = 1
					}
					if r.FormValue("submt") == "16" {
						t.Error("unexpected VLAN bitmap write")
					}
					accessVLANFixtureMembership(w, id, current)
				default:
					fixture.serve(t, w, r)
				}
			}))
			defer server.Close()
			ctx := readsnapshot.Scope(t.Context())
			conn, err := Connect(ctx, server.URL, true, func(bool) (string, string, error) { return "", "fixture-password", nil })
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			service := conn.AccessVLANChangeSet
			if service == nil {
				t.Fatal("GS324T logical access VLAN service is missing")
			}
			// Even a caller that carries a prior display scope into a write
			// must get fresh native membership at each guarded boundary.
			if _, err := conn.LAG.LinkAggregation(ctx); err != nil {
				t.Fatal(err)
			}
			ops := []changeset.Operation[switches.Mutation]{{Step: 1, Mutation: switches.Mutation{
				Resource: "access_vlan", Action: "update", AccessVLAN: &switches.AccessVLAN{Port: "l1", VLAN: 20},
			}}}
			if test.when == "unpreviewed" {
				identityChanged.Store(true)
				result, err := service.CommitChangeSet(ctx, ops, nil)
				if !errors.Is(err, switches.ErrConflict) || result.Attempted || writes.Load() != 0 {
					t.Fatalf("unpreviewed identity drift: %+v, %v; writes=%d", result, err, writes.Load())
				}
				return
			}
			identityChanged.Store(test.when == "preview")
			preview, err := service.PreviewChangeSet(ctx, ops)
			if test.noManagement || test.when == "preview" {
				if !errors.Is(err, switches.ErrConflict) || writes.Load() != 0 {
					t.Fatalf("expected pre-write conflict: %v; writes=%d", err, writes.Load())
				}
				return
			}
			if err != nil || len(preview.Steps) != 1 || preview.Steps[0].Status != "planned" ||
				preview.Steps[0].Before != (switches.AccessVLAN{Port: "l1", VLAN: 1}) ||
				preview.Steps[0].After != *ops[0].Mutation.AccessVLAN || writes.Load() != 0 {
				t.Fatalf("preview: %+v, %v; writes=%d", preview.Steps, err, writes.Load())
			}
			membersChanged.Store(test.staleMembers)
			identityChanged.Store(test.when == "commit")
			result, err := service.(changeset.GuardedService[switches.Mutation]).CommitGuardedChangeSet(ctx, ops, &preview, func(context.Context) error {
				applying.Store(true)
				if test.when == "apply" {
					identityChanged.Store(true)
				}
				return nil
			})
			if test.staleMembers || test.when == "commit" || test.when == "apply" || test.when == "form" {
				if !errors.Is(err, switches.ErrConflict) || result.Attempted || writes.Load() != 0 {
					t.Fatalf("expected pre-write conflict: %+v, %v; writes=%d", result, err, writes.Load())
				}
				return
			}
			if test.uncertain || test.when == "readback" {
				if !errors.Is(err, switches.ErrApplyUncertain) || !result.Attempted || writes.Load() != 1 {
					t.Fatalf("readback failure: %+v, %v; writes=%d", result, err, writes.Load())
				}
				return
			}
			if err != nil || !result.Attempted || result.Steps[0].Status != "verified" || writes.Load() != 1 {
				t.Fatalf("commit: %+v, %v; writes=%d", result, err, writes.Load())
			}
			inventory, err := conn.Inventory.Inventory(ctx)
			if err != nil || slices.Contains(inventory.VLANs[0].Untagged, "l1") ||
				!slices.Contains(inventory.VLANs[1].Untagged, "l1") {
				t.Fatalf("independent inventory: %+v, %v", inventory.VLANs, err)
			}
			result, err = service.CommitChangeSet(ctx, ops, nil)
			if err != nil || result.Attempted || result.Steps[0].Status != "unchanged" || writes.Load() != 1 {
				t.Fatalf("reapply: %+v, %v; writes=%d", result, err, writes.Load())
			}
			ops[0].Mutation.AccessVLAN.VLAN = 1
			result, err = service.CommitChangeSet(ctx, ops, nil)
			if err != nil || !result.Attempted || result.Steps[0].Status != "verified" ||
				writes.Load() != 2 || vlan.Load() != 1 || forbidden.Load() != 20 {
				t.Fatalf("reverse: %+v, %v; writes=%d, vlan=%d, forbidden=%d",
					result, err, writes.Load(), vlan.Load(), forbidden.Load())
			}
		})
	}
}

func accessVLANFixturePVID(w io.Writer, view string, vlan, previous int) {
	capabilityFormStart(w, "portPvidConfiguration.html")
	fmt.Fprint(w, `<table id=tbl1><tr><td id=1_2_1>Interface</td></tr>`)
	for i := 0; i < physicalPorts+logicalPorts; i++ {
		isLogical := i >= physicalPorts
		if view == "LAG" && !isLogical || view == "" && isLogical {
			continue
		}
		port, pvid, forbidden := fmt.Sprintf("g%d", i+1), "1", "None"
		nativeIndex := i
		if isLogical {
			nativeIndex = i - physicalPorts
			port = fmt.Sprintf("l%d", nativeIndex+1)
		}
		if port == "l1" {
			pvid = strconv.Itoa(vlan)
			if previous != 0 {
				forbidden = strconv.Itoa(previous)
			}
		}
		prefix := fmt.Sprintf("1.%d.8.", nativeIndex)
		fmt.Fprintf(w, `<tr><td><input type=checkbox name="%sgecb_1_2"></td>`, prefix)
		for column, value := range map[int]string{
			1: port, 4: pvid, 41: pvid, 42: "None", 40: "0", 5: "Admit All", 6: "Disable",
			10: "Disable", 11: pvid, 12: "None", 13: forbidden, 14: "None", 8: "0",
		} {
			fmt.Fprintf(w, `<td id=1_2_%d><input type=hidden name="%sv_1_2_%d" value=%q></td>`, column, prefix, column, value)
		}
		fmt.Fprint(w, "</tr>")
	}
	fmt.Fprint(w, "</table></form>")
}

func accessVLANFixtureMembership(w io.Writer, id, current int) {
	name, kind, slot := "SRV", "Static", "3"
	bitmap := slices.Repeat([]string{"3"}, physicalPorts+logicalPorts)
	if id == 1 {
		name, kind = "Default", "Default"
		bitmap = slices.Repeat([]string{"2"}, len(bitmap))
	}
	if id == current {
		slot = "2"
	}
	bitmap[physicalPorts] = slot
	fmt.Fprintf(w, `<form method=post action=%q>
<select name=vlanId><option value=%d selected>%d</option></select>
<select name=select><option value=UntagAll selected>UntagAll</option></select>`, membershipAction, id, id)
	for name, value := range map[string]string{
		"CSRFToken": "fixture", "err_flag": "0", "err_msg": "", "vlan_name": name, "vlan_type": kind,
		"hiddenTagged": "", "hiddenUnTagged": "", "hiddenMem": strings.Join(bitmap, ",") + ",", "submt": "0",
		"cncel": "0", "port_id": "0", "selectedPorts": "", "ignoreMouseUp": "", "mouseX": "", "mouseY": "",
		"processedClick": "", "unitRowState": "1",
	} {
		fmt.Fprintf(w, `<input type=hidden name=%q value=%q>`, name, value)
	}
	fmt.Fprint(w, "</form>")
}
