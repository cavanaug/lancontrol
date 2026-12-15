package trendnetrest

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/cavanaug/switchctl/internal/switches"
)

func TestFirmwareWriteRoundTrip(t *testing.T) {
	conn, f := newFirmwareFixture(t)
	name, members := "LabTest", []string{"4"}
	create := switches.Mutation{Resource: "vlan", Action: "create", VLAN: &switches.VLANIntent{ID: 300, Name: &name, Untagged: &members}}
	rename := "LabRename"
	update := switches.Mutation{Resource: "vlan", Action: "update", VLAN: &switches.VLANIntent{ID: 300, Name: &rename}}
	pvid, description, enabled, frames := 300, "Lab port", false, "untagged-only"
	edit := switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{
		Port: "4", Description: &description, Enabled: &enabled, PVID: &pvid, Admission: &frames,
	}}
	remove := switches.Mutation{Resource: "vlan", Action: "delete", VLAN: &switches.VLANIntent{ID: 300}}
	for _, tc := range []struct {
		req            switches.Mutation
		apply, changed bool
		writes         int
	}{
		{create, false, true, 0},
		{create, true, true, 2},
		{update, true, true, 3},
		{update, true, false, 3},
		{edit, false, true, 3},
		{edit, true, true, 5},
	} {
		result, err := conn.Mutate(t.Context(), tc.req, tc.apply)
		if err != nil || result.Changed != tc.changed || f.count() != tc.writes {
			t.Fatalf("%s %s: %+v, %v, writes=%d; want %d", tc.req.Resource, tc.req.Action, result, err, f.count(), tc.writes)
		}
	}
	if _, err := conn.Mutate(t.Context(), remove, true); !errors.Is(err, switches.ErrConflict) || f.count() != 5 {
		t.Fatalf("removed an in-use PVID: %v, writes=%d", err, f.count())
	}
	pvid = 1
	if _, err := conn.Mutate(t.Context(), edit, true); err != nil {
		t.Fatal(err)
	}
	if result, err := conn.Mutate(t.Context(), remove, true); err != nil || result.After != nil || f.count() != 7 {
		t.Fatalf("delete = %+v, %v; writes=%d", result, err, f.count())
	}
}

func TestFirmwareWriteProtectionAndUncertain(t *testing.T) {
	conn, f := newFirmwareFixture(t)
	enabled := false
	for _, id := range []string{"2", "8", "t1"} {
		request := switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: id, Enabled: &enabled}}
		if _, err := conn.Mutate(t.Context(), request, true); err == nil || f.count() != 0 {
			t.Fatalf("protected or invalid port %s was written: %v", id, err)
		}
	}
	f.mu.Lock()
	f.ignorePatch = true
	f.mu.Unlock()
	request := switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "4", Enabled: &enabled}}
	if _, err := conn.Mutate(t.Context(), request, true); !errors.Is(err, switches.ErrApplyUncertain) || f.count() != 1 {
		t.Fatalf("unverified port write was not reported as uncertain: %v, writes=%d", err, f.count())
	}
}

func TestFirmwareVLANCreateReportsPartialApply(t *testing.T) {
	conn, f := newFirmwareFixture(t)
	f.mu.Lock()
	f.ignoreMembership = true
	f.mu.Unlock()
	name, members := "Lab", []string{"4"}
	request := switches.Mutation{Resource: "vlan", Action: "create", VLAN: &switches.VLANIntent{
		ID: 300, Name: &name, Tagged: &members,
	}}
	if _, err := conn.Mutate(t.Context(), request, true); !errors.Is(err, switches.ErrApplyUncertain) || f.count() != 2 {
		t.Fatalf("unverified second step did not return uncertain: %v, writes=%d", err, f.count())
	}
	vlans, err := conn.VLAN.VLANs(t.Context())
	if err != nil || len(vlans) != 3 || vlans[2].ID != 300 || len(vlans[2].Tagged) != 0 {
		t.Fatalf("partial state not visible in inventory: %v, %v", vlans, err)
	}
}

func TestFirmwareRechecksPortAfterProtectionReads(t *testing.T) {
	conn, f := newFirmwareFixture(t)
	f.mu.Lock()
	f.linkDuringRecheck = true
	f.mu.Unlock()
	enabled := false
	request := switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "4", Enabled: &enabled}}
	if _, err := conn.Mutate(t.Context(), request, true); !errors.Is(err, switches.ErrConflict) || f.count() != 0 {
		t.Fatalf("port that came up during recheck was not stopped: %v, writes=%d", err, f.count())
	}
}

func TestFirmwareSerializesAppliesByDeviceMAC(t *testing.T) {
	conn, f := newFirmwareFixture(t)
	lock, err := lockApply("02:00:00:00:03:10")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	enabled := false
	request := switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "4", Enabled: &enabled}}
	if _, err := conn.Mutate(t.Context(), request, true); !errors.Is(err, switches.ErrConflict) || f.count() != 0 {
		t.Fatalf("apply ran despite existing device lock: %v, writes=%d", err, f.count())
	}
}

func TestFirmwareRequiresExplicitManagementUplink(t *testing.T) {
	conn, f := newFirmwareFixture(t)
	f.mu.Lock()
	f.omitUplink = true
	f.mu.Unlock()
	enabled := false
	request := switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "4", Enabled: &enabled}}
	if _, err := conn.Mutate(t.Context(), request, true); err == nil || f.count() != 0 {
		t.Fatalf("apply proceeded without management uplink data: %v, writes=%d", err, f.count())
	}
}

func TestFirmwareRejectsDisagreeingPortMembership(t *testing.T) {
	conn, f := newFirmwareFixture(t)
	f.mu.Lock()
	f.badMembership = true
	f.mu.Unlock()
	description := "Lab"
	request := switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "4", Description: &description}}
	if _, err := conn.Mutate(t.Context(), request, true); !errors.Is(err, switches.ErrConflict) || f.count() != 0 {
		t.Fatalf("port form replayed conflicting VLAN data: %v, writes=%d", err, f.count())
	}
}

type firmwareFixture struct {
	mu                sync.Mutex
	vlans             map[int]map[string]any
	portChanges       map[string]any
	writes            int
	ignorePatch       bool
	ignoreMembership  bool
	linkDuringRecheck bool
	protectionReads   int
	omitUplink        bool
	badMembership     bool
}

func newFirmwareFixture(t *testing.T) (*switches.Connection, *firmwareFixture) {
	t.Helper()
	f := &firmwareFixture{
		vlans: map[int]map[string]any{
			1:  {"vlanID": 1, "vlanName": "Default", "tagged_ports": "", "untagged_ports": "1-10", "forbidden_ports": "", "advertise_state": true},
			50: {"vlanID": 50, "vlanName": "Uplink", "tagged_ports": "", "untagged_ports": "2", "forbidden_ports": "", "advertise_state": true},
		},
		portChanges: make(map[string]any),
	}
	target, _ := newFixture(t, map[string]string{
		"/":                  strings.Replace(loginPage, "</html>", `<script src="/static/js/main.3a004a2c.chunk.js"></script></html>`, 1),
		"/api/system/status": strings.Replace(deviceInfo, `"modelName":`, `"macAddr":"02:00:00:00:03:10","modelName":`, 1),
	}, func(w http.ResponseWriter, r *http.Request) bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		var reply string
		switch r.Method + " " + r.URL.Path {
		case "GET /api/customize_vlan", "GET /api/vlans/advanced":
			rows := make([]map[string]any, 0, len(f.vlans))
			for _, row := range f.vlans {
				if r.URL.Path == "/api/vlans/advanced" {
					row = map[string]any{"vlanID": row["vlanID"], "vlanStatus": "Static"}
				}
				rows = append(rows, row)
			}
			sort.Slice(rows, func(i, j int) bool { return rows[i]["vlanID"].(int) < rows[j]["vlanID"].(int) })
			key := "vlanConfs"
			if r.URL.Path == "/api/vlans/advanced" {
				key = "vlanAdvancedConfs"
			}
			reply = tableReply(t, key, rows)
		case "GET /api/ports":
			reply = portReply(t, func(rows []map[string]any) []map[string]any {
				for _, row := range rows {
					if row["portID"] == "4" {
						row["eapPassthrough"] = true
						row["linkSpeedConf"] = "1G"
						row["802_1p"] = 5
						for k, v := range f.portChanges {
							row[k] = v
						}
						for _, role := range []string{"tagged", "untagged"} {
							var ids []int
							for id, vlan := range f.vlans {
								var seen [physicalPorts + trunkPorts + 1]bool
								ports, _ := vlanMembers(vlan[role+"_ports"].(string), &seen)
								if slices.Contains(ports, "4") {
									ids = append(ids, id)
								}
							}
							slices.Sort(ids)
							list := make([]string, 0, len(ids))
							for _, id := range ids {
								list = append(list, strconv.Itoa(id))
							}
							row[role+"_vlans"] = strings.Join(list, ",")
						}
						if f.linkDuringRecheck && f.protectionReads > 1 {
							row["linkSpeed"] = "1G"
						}
						if f.badMembership {
							row["untagged_vlans"] = ""
						}
					}
				}
				return rows
			})
		case "GET /api/system/settings/mgmtinterface":
			reply = `{"restful_res":{"errCode":0,"mgmtInterface":{"vlanID":1,"uplinkPort":"8"}}}`
			if f.omitUplink {
				reply = `{"restful_res":{"errCode":0,"mgmtInterface":{"vlanID":1}}}`
			}
		case "GET /api/system/settings/network":
			reply = `{"restful_res":{"errCode":0,"networkConfs":[]}}`
		case "GET /api/system/settings/network/ipv6":
			reply = `{"restful_res":{"errCode":0,"networkIntfIPv6":[]}}`
		case "GET /api/system/settings/mgmtinterface/ipv6/advanced":
			reply = `{"restful_res":{"errCode":0,"mgmtIntfIPv6":{"mgmtIPv6Addr":[{"vlanID":1}]}}}`
		case "GET /api/voicevlan":
			reply = `{"restful_res":{"errCode":0,"voiceVlanConfs":{"voiceVlanState":"Disabled","voiceVlanID":0}}}`
		case "GET /api/lag":
			f.protectionReads++
			groups := make([]string, 0, 8)
			for i := 1; i <= 8; i++ {
				groups = append(groups, fmt.Sprintf(`{"lagID":%d,"memberPorts":"","activePorts":""}`, i))
			}
			reply = `{"restful_res":{"errCode":0,"lagConfs":{"portTrunkings":[` + strings.Join(groups, ",") + `]}}}`
		case "POST /api/customize_vlan", "PATCH /api/customize_vlan", "POST /api/delete_vlans", "PATCH /api/ports":
			f.writes++
			var rows []map[string]any
			if err := json.NewDecoder(r.Body).Decode(&rows); err != nil || len(rows) != 1 {
				t.Errorf("invalid native write payload")
				http.Error(w, "invalid body", http.StatusBadRequest)
				return true
			}
			row := rows[0]
			switch r.URL.Path {
			case "/api/ports":
				if row["portID"] != "4" || row["ingressFilter"] != true {
					t.Error("native port patch targeted the wrong port or changed the ingress setting")
				}
				want := []string{"acceptFrameType", "ingressFilter", "portID", "pvid"}
				if _, admin := row["enable"]; admin {
					want = append(want, "802_1p", "description", "enable", "flowControl", "isolation",
						"linkSpeed", "linkSpeedConf", "mtu", "portSecMaxCount", "tagged_vlans", "untagged_vlans")
					if row["linkSpeed"] != "1G" || row["linkSpeedConf"] != "1G" || row["802_1p"] != float64(5) {
						t.Error("physical port form did not preserve configured speed or priority")
					}
					if pvid, ok := f.portChanges["pvid"]; ok && row["pvid"] != pvid {
						t.Error("physical port form changed the PVID")
					}
					if admission, ok := f.portChanges["acceptFrameType"]; ok && row["acceptFrameType"] != admission {
						t.Error("physical port form changed frame admission")
					}
				}
				if len(row) != len(want) {
					t.Error("native port patch included unexpected fields")
				}
				for _, key := range want {
					if _, ok := row[key]; !ok {
						t.Errorf("native port patch omitted %s", key)
					}
				}
				if !f.ignorePatch {
					for name, value := range row {
						switch name {
						case "portID", "linkSpeed", "tagged_vlans", "untagged_vlans":
							continue
						}
						f.portChanges[name] = value
					}
				}
			default:
				id, ok := row["vlanID"].(float64)
				if !ok || id != 300 {
					t.Error("native VLAN request targeted the wrong VLAN")
				}
				if r.URL.Path == "/api/delete_vlans" {
					delete(f.vlans, int(id))
				} else {
					if r.Method == "POST" && (row["untagged_ports"] != "" || row["tagged_ports"] != "") {
						t.Error("native VLAN create should use the empty membership form")
					}
					row["vlanID"] = int(id)
					if r.Method != http.MethodPatch || !f.ignoreMembership {
						f.vlans[int(id)] = row
					}
				}
			}
			reply = `{"restful_res":{"errCode":0}}`
		default:
			return false
		}
		if r.Header.Get("Authorization") != "Bearer fixture-token" {
			t.Error("native management request did not use the vetted session")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return true
		}
		io.WriteString(w, reply)
		return true
	})
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(fixtureBundle)))
	conn, err := connect(t.Context(), target, true, credentials(t), digest)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	return conn, f
}

func (f *firmwareFixture) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.writes
}
