package trendnetrest

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

func TestStockSiblingMirrorNativeRoundTrip(t *testing.T) {
	for _, model := range draftFixtureModels {
		if model.protocol != "v3.01.326" && model.protocol != "v3.01.372" {
			continue
		}
		t.Run(model.model, func(t *testing.T) {
			p := profileForFixture(t, model)
			conn, _ := newFirmwareFixtureFor(t, p, model.overrides(t), "4")
			const (
				path     = "/api/mirroring"
				empty    = `{"id":1,"sessionState":false,"destPort":0,"ingressState":false,"srcRxPorts":"","srcTxPorts":""}`
				enabled  = `{"id":1,"sessionState":true,"destPort":4,"ingressState":true,"srcRxPorts":"5,6","srcTxPorts":"7"}`
				sibling  = `{"id":2,"sessionState":true,"destPort":9,"ingressState":false,"srcRxPorts":"10","srcTxPorts":""}`
				disabled = `{"id":1,"sessionState":false}`
			)
			readReply := func(row string) string { return `"mirrorConfs":[` + row + `,` + sibling + `]` }
			board := fmt.Sprintf(`"boardInfo":{"maxFrontPortNo":%d,"maxSfpPortNo":4,"maxMirrorSessionNo":2}`, model.total)
			_, f := advancedFixture(t, conn, map[string]string{path: readReply(empty), physicalBoardPath: board},
				advancedFixtureWrite{path: path, method: "PATCH", body: `[` + enabled + `,` + sibling + `]`, readPath: path, reply: readReply(enabled)},
				advancedFixtureWrite{path: path, method: "PATCH", body: `[` + disabled + `,` + sibling + `]`, readPath: path, reply: readReply(empty)},
			)
			if conn.MirroringRead == nil || conn.MirroringWrite == nil {
				t.Fatal("exact stock profile did not bind mirror reads and writes")
			}
			ctx := t.Context()
			dest, rx, tx := "4", []string{"6", "5"}, []string{"7"}
			intent := switches.MirrorIntent{ID: 1, Enabled: new(true), DestinationPort: &dest, DestinationIngress: new(true), RXSourcePorts: &rx, TXSourcePorts: &tx}
			update := func(intent switches.MirrorIntent, apply bool, changed bool, wantErr error, writes int) {
				t.Helper()
				req := switches.Mutation{Resource: "mirror_sessions", Action: "update", Mirror: &intent}
				result, err := conn.Mutate(ctx, req, apply)
				if !errors.Is(err, wantErr) || result.Changed != changed || f.seen != writes {
					t.Fatalf("mirror apply=%v: %+v, %v after %d writes; want changed=%v, %v and %d writes", apply, result, err, f.seen, changed, wantErr, writes)
				}
			}
			overlap := intent
			overlap.RXSourcePorts = &[]string{"10"}
			update(overlap, true, false, switches.ErrConflict, 0)
			if _, err := conn.MirroringWrite.SetPortMirroring(webmgmt.WithVerifiedOnly(ctx), intent, true); !errors.Is(err, switches.ErrUnsupported) || f.seen != 0 {
				t.Fatalf("verified-only mirror: %v, %d writes", err, f.seen)
			}
			update(intent, false, true, nil, 0)
			update(intent, true, true, nil, 1)
			update(intent, true, false, nil, 1)
			sessions, err := conn.MirroringRead.PortMirroring(ctx)
			want := []switches.MirrorSession{
				{ID: 1, Enabled: true, DestinationPort: "4", DestinationIngress: true, RXSourcePorts: []string{"5", "6"}, TXSourcePorts: []string{"7"}},
				{ID: 2, Enabled: true, DestinationPort: "9", RXSourcePorts: []string{"10"}, TXSourcePorts: []string{}},
			}
			if err != nil || !reflect.DeepEqual(sessions, want) {
				t.Fatalf("native mirror readback = %+v, %v, want %+v", sessions, err, want)
			}
			update(switches.MirrorIntent{ID: 1, Enabled: new(false)}, true, true, nil, 2)
		})
	}
}

func TestPhysicalMirrorVerifiesAllSessions(t *testing.T) {
	d, f := newPhysicalServicesFixture(t, false)
	enabled, ingress := true, false
	destination, rx, tx := "4", []string{"6", "5"}, []string{"5"}
	intent := switches.MirrorIntent{ID: 1, Enabled: &enabled, DestinationPort: &destination,
		DestinationIngress: &ingress, RXSourcePorts: &rx, TXSourcePorts: &tx}
	for _, apply := range []bool{false, true} {
		result, err := d.SetPortMirroring(t.Context(), intent, apply)
		want := switches.MirrorSession{ID: 1, Enabled: true, DestinationPort: "4",
			RXSourcePorts: []string{"5", "6"}, TXSourcePorts: []string{"5"}}
		if err != nil || !result.Changed || !reflect.DeepEqual(result.After, want) {
			t.Fatalf("mirror apply=%t: result=%+v err=%v", apply, result, err)
		}
		if !apply && f.writeCount() != 0 {
			t.Fatal("mirror preview attempted a write")
		}
	}
	if result, err := d.SetPortMirroring(t.Context(), intent, true); err != nil || result.Changed || f.writeCount() != 1 {
		t.Fatalf("mirror no-op: result=%+v err=%v writes=%d", result, err, f.writeCount())
	}
	f.mu.Lock()
	f.diverge = true
	f.mu.Unlock()
	ingress = true
	if _, err := d.SetPortMirroring(t.Context(), intent, true); !errors.Is(err, switches.ErrApplyUncertain) || f.writeCount() != 2 {
		t.Fatalf("mirror sibling changed: err=%v writes=%d", err, f.writeCount())
	}
}

func TestPhysicalMirrorRejectsProtectedSourceAndIncompleteTable(t *testing.T) {
	d, f := newPhysicalServicesFixture(t, false)
	enabled := true
	destination, rx := "4", []string{"8"}
	intent := switches.MirrorIntent{ID: 1, Enabled: &enabled, DestinationPort: &destination, RXSourcePorts: &rx}
	for _, apply := range []bool{false, true} {
		if _, err := d.SetPortMirroring(t.Context(), intent, apply); !errors.Is(err, switches.ErrConflict) || f.writeCount() != 0 {
			t.Fatalf("mirror accepted management uplink: apply=%t err=%v writes=%d", apply, err, f.writeCount())
		}
	}
	rx = []string{"3"}
	if _, err := d.SetPortMirroring(t.Context(), intent, true); !errors.Is(err, switches.ErrConflict) || f.writeCount() != 0 {
		t.Fatalf("mirror accepted LAG member: err=%v writes=%d", err, f.writeCount())
	}
	f.mu.Lock()
	f.mirror = f.mirror[:1]
	f.mu.Unlock()
	if _, err := d.PortMirroring(t.Context()); err == nil {
		t.Fatal("mirror accepted incomplete table")
	}
}

func TestPhysicalMirrorDisablesSessionWithStockResetShape(t *testing.T) {
	d, f := newPhysicalServicesFixture(t, false)
	f.mu.Lock()
	f.mirror[0]["sessionState"], f.mirror[0]["destPort"], f.mirror[0]["srcRxPorts"] = true, 4, "5-6"
	f.mu.Unlock()
	enabled := false
	result, err := d.SetPortMirroring(t.Context(), switches.MirrorIntent{ID: 1, Enabled: &enabled}, true)
	want := switches.MirrorSession{ID: 1, RXSourcePorts: []string{}, TXSourcePorts: []string{}}
	if err != nil || !result.Changed || !reflect.DeepEqual(result.After, want) || f.writeCount() != 1 {
		t.Fatalf("mirror disable: result=%+v err=%v writes=%d", result, err, f.writeCount())
	}
}

func TestPhysicalPoEPreservesLimitsAndSchedules(t *testing.T) {
	d, f := newPhysicalServicesFixture(t, true)
	rows, err := d.PoE(t.Context())
	if err != nil || len(rows) != 8 || !rows[3].Enabled || rows[3].OperationalEnabled ||
		rows[3].PowerLimitWatts != 17 || rows[3].ScheduleProfile != "overnight" {
		t.Fatalf("unexpected PoE configuration: rows=%+v err=%v", rows, err)
	}
	enabled := false
	intent := switches.PoEIntent{Port: "4", Enabled: &enabled}
	for _, apply := range []bool{false, true} {
		result, err := d.SetPoE(t.Context(), intent, apply)
		if err != nil || !result.Changed {
			t.Fatalf("PoE apply=%t: result=%+v err=%v", apply, result, err)
		}
		if !apply && f.writeCount() != 0 {
			t.Fatal("PoE preview attempted a write")
		}
	}
	if result, err := d.SetPoE(t.Context(), intent, true); err != nil || result.Changed || f.writeCount() != 1 {
		t.Fatalf("PoE no-op: result=%+v err=%v writes=%d", result, err, f.writeCount())
	}
	enabled = true
	if _, err := d.SetPoE(t.Context(), intent, true); !errors.Is(err, switches.ErrConflict) || f.writeCount() != 1 {
		t.Fatalf("PoE attempted to enable a scheduled port: err=%v writes=%d", err, f.writeCount())
	}
	f.mu.Lock()
	f.diverge = true
	f.mu.Unlock()
	intent.Port = "5"
	if _, err := d.SetPoE(t.Context(), intent, true); !errors.Is(err, switches.ErrApplyUncertain) || f.writeCount() != 2 {
		t.Fatalf("PoE schedule changed: err=%v writes=%d", err, f.writeCount())
	}
}

func TestPhysicalPoERequiresExactBoardAndProtectsPoweredPorts(t *testing.T) {
	d, f := newPhysicalServicesFixture(t, true)
	enabled := false
	intent := switches.PoEIntent{Port: "6", Enabled: &enabled}
	for _, apply := range []bool{false, true} {
		if _, err := d.SetPoE(t.Context(), intent, apply); !errors.Is(err, switches.ErrConflict) || f.writeCount() != 0 {
			t.Fatalf("PoE accepted a delivering port: apply=%t err=%v writes=%d", apply, err, f.writeCount())
		}
	}
	d.layer2DraftWrites = false
	if _, err := d.SetPoE(t.Context(), intent, false); !errors.Is(err, switches.ErrUnsupported) {
		t.Fatalf("verified-only PoE preview: %v", err)
	}
	destination := "4"
	if _, err := d.SetPortMirroring(t.Context(), switches.MirrorIntent{ID: 1, DestinationPort: &destination}, false); !errors.Is(err, switches.ErrUnsupported) {
		t.Fatalf("verified-only mirror preview: %v", err)
	}
	f.mu.Lock()
	f.poeBoard = false
	f.mu.Unlock()
	if _, err := d.PoE(t.Context()); !errors.Is(err, switches.ErrUnsupported) {
		t.Fatalf("PoE read with incorrect board: %v", err)
	}
	d.profile.model = "TEG-3102WS"
	if _, err := d.PoE(t.Context()); !errors.Is(err, switches.ErrUnsupported) {
		t.Fatalf("non-PoE profile read: %v", err)
	}
}

func TestPhysicalPoERefusesToOvercommitConfiguredBudget(t *testing.T) {
	d, f := newPhysicalServicesFixture(t, true)
	f.mu.Lock()
	f.budget = 75 // 17 W scheduled + 30 W delivering + 30 W requested.
	f.mu.Unlock()
	enable := true
	for _, apply := range []bool{false, true} {
		if _, err := d.SetPoE(t.Context(), switches.PoEIntent{Port: "5", Enabled: &enable}, apply); !errors.Is(err, switches.ErrConflict) || f.writeCount() != 0 {
			t.Fatalf("PoE accepted an overcommitted budget: apply=%t err=%v writes=%d", apply, err, f.writeCount())
		}
	}
}

func TestPhysicalPoEUsesRequestedLimitAndVerifiesPriority(t *testing.T) {
	d, f := newPhysicalServicesFixture(t, true)
	f.mu.Lock()
	f.budget = 60 // 17 W scheduled + 30 W delivering + 10 W requested.
	f.poe[4]["priority"] = 0
	f.extraPoE = map[string]any{
		"portNo": float64(5), "enable": true, "portadminenable": true, "powerLimitType": "manual",
		"userDefinedLimit": float64(10), "priority": float64(0), "scheduleProfileName": "",
	}
	f.mu.Unlock()
	enable, limit := true, 10
	intent := switches.PoEIntent{Port: "5", Enabled: &enable, PowerLimitWatts: &limit}
	for _, apply := range []bool{false, true} {
		result, err := d.SetPoE(t.Context(), intent, apply)
		want := switches.PoEConfig{Port: "5", Enabled: true, PowerLimitMode: "manual", PowerLimitWatts: 10}
		if err != nil || !result.Changed || result.After != want {
			t.Fatalf("PoE manual limit apply=%t: result=%+v err=%v", apply, result, err)
		}
		if !apply && f.writeCount() != 0 {
			t.Fatal("PoE limit preview attempted a write")
		}
	}
	priority := 3
	f.mu.Lock()
	f.extraPoE["priority"] = float64(3)
	f.mu.Unlock()
	intent = switches.PoEIntent{Port: "5", Priority: &priority}
	if result, err := d.SetPoE(t.Context(), intent, true); err != nil || !result.Changed || f.writeCount() != 2 {
		t.Fatalf("PoE priority: result=%+v err=%v writes=%d", result, err, f.writeCount())
	}
	rows, err := d.PoE(t.Context())
	if err != nil || rows[4].Priority != 3 || rows[4].PowerLimitWatts != 10 {
		t.Fatalf("PoE priority did not preserve manual limit: rows=%+v err=%v", rows, err)
	}
	if result, err := d.SetPoE(t.Context(), intent, true); err != nil || result.Changed || f.writeCount() != 2 {
		t.Fatalf("PoE priority no-op: result=%+v err=%v writes=%d", result, err, f.writeCount())
	}
	limit = 14 // 17 + 30 + 14 would exceed the budget.
	if _, err := d.SetPoE(t.Context(), switches.PoEIntent{Port: "5", PowerLimitWatts: &limit}, true); !errors.Is(err, switches.ErrConflict) || f.writeCount() != 2 {
		t.Fatalf("PoE accepted proposed over-budget limit: err=%v writes=%d", err, f.writeCount())
	}
	for _, invalid := range []switches.PoEIntent{
		{Port: "5", PowerLimitWatts: new(0)}, {Port: "5", PowerLimitWatts: new(31)}, {Port: "5", Priority: new(4)},
	} {
		if _, err := d.SetPoE(t.Context(), invalid, true); !errors.Is(err, switches.ErrInvalidRequest) || f.writeCount() != 2 {
			t.Fatalf("PoE accepted an invalid setting: intent=%+v err=%v writes=%d", invalid, err, f.writeCount())
		}
	}
	priority = 2
	f.mu.Lock()
	f.extraPoE["priority"] = float64(2)
	f.ignorePoE = true
	f.mu.Unlock()
	if _, err := d.SetPoE(t.Context(), intent, true); !errors.Is(err, switches.ErrApplyUncertain) || f.writeCount() != 3 {
		t.Fatalf("PoE ignored priority PATCH: err=%v writes=%d", err, f.writeCount())
	}
}

type physicalServicesFixture struct {
	mu        sync.Mutex
	mirror    []map[string]any
	poe       []map[string]any
	poeBoard  bool
	budget    int
	extraPoE  map[string]any
	ignorePoE bool
	diverge   bool
	writes    int
}

func (f *physicalServicesFixture) writeCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.writes
}

func newPhysicalServicesFixture(t *testing.T, poe bool) (*device, *physicalServicesFixture) {
	t.Helper()
	f := &physicalServicesFixture{poeBoard: poe, budget: 240, mirror: []map[string]any{
		{"id": float64(1), "sessionState": false, "destPort": 0, "ingressState": false, "srcRxPorts": "", "srcTxPorts": ""},
		{"id": float64(2), "sessionState": false, "destPort": 0, "ingressState": false, "srcRxPorts": "", "srcTxPorts": ""},
	}}
	for n := 1; n <= 8; n++ {
		f.poe = append(f.poe, map[string]any{"portNo": n, "enable": false, "portadminenable": false,
			"powerLimitType": "auto", "userDefinedLimit": 0, "scheduleProfileName": "",
			"priority": "0", "status": "Disabled", "powerDraw": "0.0"})
	}
	f.poe[3]["portadminenable"], f.poe[3]["powerLimitType"] = true, "manual"
	f.poe[3]["userDefinedLimit"], f.poe[3]["scheduleProfileName"], f.poe[3]["priority"] = 17, "overnight", 2
	f.poe[5]["portadminenable"], f.poe[5]["enable"], f.poe[5]["status"], f.poe[5]["powerDraw"] = true, true, "Delivering", "3.2"
	p := profiles[0]
	if poe {
		p = profileForFixture(t, draftFixtureModels[5])
	}
	var status string
	overrides := map[string]string{
		"/api/customize_vlan": `{"restful_res":{"errCode":0,"vlanConfs":[{"vlanID":1,"vlanName":"Default",` +
			`"tagged_ports":"","untagged_ports":"1-10","forbidden_ports":"","advertise_state":true}]}}`,
		"/api/ports": portReply(t, func(rows []map[string]any) []map[string]any {
			for _, row := range rows {
				row["pvid"], row["tagged_vlans"], row["untagged_vlans"] = 1, "", "1"
			}
			return rows
		}),
		"/api/system/settings/mgmtinterface": strings.Replace(managementReply, `"uplinkPort":"1"`, `"uplinkPort":"8"`, 1),
	}
	static := map[string]string{
		"/api/vlans/advanced":                              `"vlanAdvancedConfs":[{"vlanID":1,"vlanStatus":"Static"}]`,
		"/api/system/settings/network":                     `"networkConfs":[]`,
		"/api/system/settings/network/ipv6":                `"networkIntfIPv6":[]`,
		"/api/system/settings/mgmtinterface/ipv6/advanced": `"mgmtIntfIPv6":{"mgmtIPv6Addr":[{"vlanID":1}]}`,
		"/api/voicevlan":                                   `"voiceVlanConfs":{"voiceVlanState":"Disabled","voiceVlanID":0}`,
		"/api/gvrp":                                        `"gvrpConfs":{"gvrpState":false}`,
	}
	groups := make([]string, 8)
	for i := range groups {
		members := ""
		if i == 0 {
			members = "2-3"
		}
		groups[i] = fmt.Sprintf(`{"lagID":%d,"memberPorts":%q,"activePorts":""}`, i+1, members)
	}
	static["/api/lag"] = `"lagConfs":{"portTrunkings":[` + strings.Join(groups, ",") + `]}`
	target, _ := newFixture(t, overrides, func(w http.ResponseWriter, r *http.Request) bool {
		const boardPath = "/api/system/boardinfo"
		const mirrorPath = "/api/mirroring"
		const poePath = "/api/ports/poe/advanced"
		const schedulePath = "/api/system/settings/poe/schedule"
		const statusPath = "/api/system/status"
		f.mu.Lock()
		defer f.mu.Unlock()
		path := r.URL.Path
		body, matched := static[path]
		if !matched && path != boardPath && path != mirrorPath && path != poePath && path != schedulePath && path != statusPath {
			return false
		}
		if r.Header.Get("Authorization") != "Bearer fixture-token" {
			t.Errorf("missing fixture authorization at %s", path)
			w.WriteHeader(http.StatusUnauthorized)
			return true
		}
		switch r.Method + " " + path {
		case "GET " + statusPath:
			_, _ = fmt.Fprint(w, strings.Replace(status, `"systemInfo":{`, fmt.Sprintf(`"systemInfo":{"budgetUtil":%d,`, f.budget), 1))
			return true
		case "GET " + boardPath:
			poe := `"poeType":"NONE","maxPoePortNo":0`
			if f.poeBoard {
				poe = `"poeType":"BCM5912x_UART","maxPoePortNo":8,"maxPoeAtPortNo":8,"maxPoeBtPortNo":0,"maxPoeBudget":240`
			}
			body = `"boardInfo":{"maxMirrorSessionNo":2,"maxFrontPortNo":10,"maxSfpPortNo":2,` + poe + `}`
		case "GET " + mirrorPath:
			_, _ = fmt.Fprint(w, tableReply(t, "mirrorConfs", f.mirror))
			return true
		case "GET " + poePath:
			_, _ = fmt.Fprint(w, tableReply(t, "portPoeConfs", f.poe))
			return true
		case "GET " + schedulePath:
			period := "00:00,06:00"
			if f.diverge && f.writes > 1 {
				period = "00:00,07:00"
			}
			body = fmt.Sprintf(`"poeScheduleConfs":[{"profileName":"overnight","sequence":1,"weekofday":"Mon,Tue","timeperiod":%q}]`, period)
		case "PATCH " + mirrorPath:
			f.writes++
			var rows []map[string]any
			if err := json.NewDecoder(r.Body).Decode(&rows); err != nil || len(rows) != 2 ||
				!reflect.DeepEqual(rows[1], map[string]any{"id": float64(2), "sessionState": false}) {
				t.Errorf("mirror PATCH did not send complete stock table: %+v (%v)", rows, err)
				w.WriteHeader(http.StatusBadRequest)
				return true
			}
			if rows[0]["sessionState"] == false {
				if !reflect.DeepEqual(rows[0], map[string]any{"id": float64(1), "sessionState": false}) {
					t.Errorf("mirror PATCH did not reset session using the stock shape: %+v", rows[0])
					w.WriteHeader(http.StatusBadRequest)
					return true
				}
				f.mirror[0] = map[string]any{"id": 1, "sessionState": false, "destPort": 0,
					"ingressState": false, "srcRxPorts": "", "srcTxPorts": ""}
			} else {
				f.mirror[0] = rows[0]
			}
			if f.diverge {
				f.mirror[1]["sessionState"], f.mirror[1]["destPort"], f.mirror[1]["srcRxPorts"] = true, 9, "10"
			}
		case "PATCH " + poePath:
			f.writes++
			var rows []map[string]any
			if err := json.NewDecoder(r.Body).Decode(&rows); err != nil || len(rows) != 1 {
				t.Errorf("PoE PATCH did not send one row: %+v (%v)", rows, err)
				w.WriteHeader(http.StatusBadRequest)
				return true
			}
			port, _ := strconv.Atoi(fmt.Sprint(rows[0]["portNo"]))
			if port != 4 && port != 5 {
				t.Errorf("unexpected PoE PATCH port %d", port)
				w.WriteHeader(http.StatusBadRequest)
				return true
			}
			want := map[string]any{"portNo": float64(port), "enable": true, "portadminenable": true,
				"powerLimitType": "auto", "priority": "0", "scheduleProfileName": ""}
			if port == 4 {
				want["enable"], want["portadminenable"] = false, false
				want["powerLimitType"], want["userDefinedLimit"] = "manual", float64(17)
				want["priority"], want["scheduleProfileName"] = float64(2), "overnight"
			}
			if f.extraPoE != nil {
				want = f.extraPoE
			}
			if !reflect.DeepEqual(rows[0], want) {
				t.Errorf("PoE PATCH did not preserve the native limit, priority or schedule: %+v", rows[0])
				w.WriteHeader(http.StatusBadRequest)
				return true
			}
			for key, value := range rows[0] {
				if key != "portNo" && !f.ignorePoE {
					f.poe[port-1][key] = value
				}
			}
		default:
			if r.Method != http.MethodGet {
				t.Errorf("unexpected fixture request %s %s", r.Method, path)
				w.WriteHeader(http.StatusBadRequest)
				return true
			}
		}
		if body == "" {
			_, _ = fmt.Fprint(w, `{"restful_res":{"errCode":0}}`)
		} else {
			_, _ = fmt.Fprint(w, `{"restful_res":{"errCode":0,`+body+`}}`)
		}
		return true
	})
	origin, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(origin.Port())
	if err != nil {
		t.Fatal(err)
	}
	// Different loopback fixtures can run concurrently across test processes.
	mac := fmt.Sprintf("02:50:48:59:%02x:%02x", port>>8, port&0xff)
	f.mu.Lock()
	status = strings.Replace(deviceInfo, `"modelName":`, fmt.Sprintf(`"macAddr":%q,"modelName":`, mac), 1)
	status = strings.Replace(status, "TEG-3102WS", p.model, 1)
	f.mu.Unlock()
	return &device{origin: origin, client: http.DefaultClient, profile: p,
		token: "fixture-token", mac: mac, writeUI: true, layer2DraftWrites: true}, f
}
