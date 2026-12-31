package trendnetrest

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestTopologyRSTPScopedWrite(t *testing.T) {
	d, f := newTopologyFixture(t)
	before, err := d.RSTPPorts(t.Context())
	if err != nil || len(before) != 18 || before[3].Port != "4" || before[10].Port != "t1" {
		t.Fatalf("RSTP port inventory: %+v, %v", before, err)
	}
	enable := false
	intent := switches.RSTPPortIntent{Port: "4", Enabled: &enable, Expected: &before[3]}
	if result, err := d.MutateRSTPPort(t.Context(), intent, false); err != nil || !result.Changed || len(f.patches) != 0 {
		t.Fatalf("preview: %+v, %v; patches=%v", result, err, f.patches)
	}
	if result, err := d.MutateRSTPPort(t.Context(), intent, true); err != nil || !result.Changed {
		t.Fatalf("apply: %+v, %v", result, err)
	}
	if got := f.patches[0]; got != `/api/stp/rstp [{"portID":"4","priority":128,"pathCost":20000,"edgePortConf":"No","p2PMacConf":"Auto","migrationStart":false,"enable":false}]` {
		t.Fatalf("PATCH %s", got)
	}
	if _, err := d.MutateRSTPPort(t.Context(), intent, true); !errors.Is(err, switches.ErrConflict) || len(f.patches) != 1 {
		t.Fatalf("stale baseline: %v; patches=%v", err, f.patches)
	}
	intent.Expected = nil
	if result, err := d.MutateRSTPPort(t.Context(), intent, true); err != nil || result.Changed || len(f.patches) != 1 {
		t.Fatalf("unchanged admin value: %+v, %v; patches=%v", result, err, f.patches)
	}
	intent.Port, intent.Expected = "8", nil
	if _, err := d.MutateRSTPPort(t.Context(), intent, false); !errors.Is(err, switches.ErrConflict) {
		t.Fatalf("management uplink preview: %v", err)
	}
}

func TestTopologyRSTPReadsOmittedAdminButRejectsWrites(t *testing.T) {
	d, f := newTopologyFixture(t)
	delete(f.rstp[3], "enable")
	f.rstp[3]["pathCost"] = 0
	f.rstp[4]["enable"] = false
	rows, err := d.RSTPPorts(t.Context())
	if err != nil || len(rows) != 18 || rows[3].Port != "4" || rows[3].Priority != 128 {
		t.Fatalf("RSTP port inventory: %+v, %v", rows, err)
	}
	if rows[3].Enabled != nil || rows[3].PathCost != 0 {
		t.Fatalf("missing RSTP admin setting or automatic cost was changed: %+v", rows[3])
	}
	if rows[4].Enabled == nil || *rows[4].Enabled {
		t.Fatalf("reported disabled RSTP admin setting was lost: %+v", rows[4])
	}
	intent := switches.RSTPPortIntent{Port: "4", Enabled: new(true), Expected: &rows[3]}
	for _, apply := range []bool{false, true} {
		if _, err := d.MutateRSTPPort(t.Context(), intent, apply); err == nil || !strings.Contains(err.Error(), "did not report its admin setting") || len(f.patches) != 0 {
			t.Fatalf("apply=%t: expected incomplete native baseline before any write; error=%v, patches=%v", apply, err, f.patches)
		}
	}
}

func TestTopologyLoopDetectionApplyRequiresQuiescenceAndReadback(t *testing.T) {
	d, f := newTopologyFixture(t)
	enable := true
	intent := switches.LoopDetectionIntent{Enabled: &enable}
	f.active = true
	if _, err := d.MutateLoopDetection(t.Context(), intent, true); !errors.Is(err, switches.ErrConflict) || len(f.patches) != 0 {
		t.Fatalf("active link: %v; patches=%v", err, f.patches)
	}
	f.active = false
	f.discard = true
	if _, err := d.MutateLoopDetection(t.Context(), intent, true); !errors.Is(err, switches.ErrApplyUncertain) || len(f.patches) != 1 {
		t.Fatalf("ignored change: %v; patches=%v", err, f.patches)
	}
	f.discard = false
	if result, err := d.MutateLoopDetection(t.Context(), intent, true); err != nil || !result.Changed || f.patches[1] != `/api/lbd {"enable":true}` {
		t.Fatalf("apply: %+v, %v; patches=%v", result, err, f.patches)
	}
}

func TestTopologyRSTPGlobalPreservesPortConfiguration(t *testing.T) {
	d, f := newTopologyFixture(t)
	priority := 4096
	intent := switches.RSTPIntent{Priority: &priority}
	f.stp["protocol"] = "mstp"
	if _, err := d.MutateRSTP(t.Context(), intent, false); !errors.Is(err, switches.ErrConflict) {
		t.Fatalf("MSTP configuration offered as writable RSTP: %v", err)
	}
	f.stp["protocol"] = "rstp"
	if result, err := d.MutateRSTP(t.Context(), intent, true); err != nil || !result.Changed {
		t.Fatalf("apply: %+v, %v", result, err)
	}
	if got := f.patches[0]; got != `/api/stp {"enable":true,"protocol":"rstp","globalStpSettings":{"priority":4096,"forwardDelay":15,"maximumAge":20,"txHoldCount":6,"helloTime":2}}` {
		t.Fatalf("PATCH %s", got)
	}
}

func TestTopologySwitchesFromDisabledRSTPToMSTP(t *testing.T) {
	d, f := newTopologyFixture(t)
	f.stp["enable"], f.stp["protocol"] = false, "rstp"
	settings := f.stp["globalStpSettings"].(map[string]any)
	settings["MSTPDefConfigurationName"], settings["MSTPDefConfigurationRev"] = "default", 0
	intent := switches.RSTPIntent{Protocol: new("mstp"), Enabled: new(true)}
	f.stp["enable"] = true
	if _, err := d.MutateRSTP(t.Context(), intent, true); !errors.Is(err, switches.ErrConflict) || len(f.patches) != 0 {
		t.Fatalf("transition with active RSTP: %v; patches = %v", err, f.patches)
	}
	f.stp["enable"] = false
	settings["configurationName"] = "custom"
	if _, err := d.MutateRSTP(t.Context(), intent, true); !errors.Is(err, switches.ErrConflict) || len(f.patches) != 0 {
		t.Fatalf("transition with a custom region: %v; patches = %v", err, f.patches)
	}
	delete(settings, "configurationName")
	result, err := d.MutateRSTP(t.Context(), intent, false)
	if err != nil || !result.Changed || len(f.patches) != 0 {
		t.Fatalf("preview = %+v, %v; patches = %v", result, err, f.patches)
	}
	result, err = d.MutateRSTP(t.Context(), intent, true)
	if err != nil || !result.Changed || len(f.patches) != 1 {
		t.Fatalf("apply = %+v, %v; patches = %v", result, err, f.patches)
	}
	const wantPatch = `/api/stp {"enable":true,"protocol":"mstp","globalStpSettings":{"priority":32768,"forwardDelay":15,"maximumAge":20,"txHoldCount":6,"helloTime":2,"configurationName":"default","configurationRev":0}}`
	if f.patches[0] != wantPatch {
		t.Fatalf("PATCH %s", f.patches[0])
	}
	result, err = d.MutateRSTP(t.Context(), switches.RSTPIntent{Enabled: new(false)}, true)
	if err != nil || !result.Changed || len(f.patches) != 2 {
		t.Fatalf("disable MSTP = %+v, %v; patches = %v", result, err, f.patches)
	}
	result, err = d.MutateRSTP(t.Context(), switches.RSTPIntent{Protocol: new("rstp"), Enabled: new(true)}, true)
	if err != nil || !result.Changed || len(f.patches) != 3 {
		t.Fatalf("return to RSTP = %+v, %v; patches = %v", result, err, f.patches)
	}
}

func TestTopologyRSTPTransitionFromDisabledMSTP(t *testing.T) {
	for _, tc := range []struct {
		name                                       string
		mstpEnabled, active, discard               bool
		instance, hidesEnable, collateral          bool
		omitsReadbackEnable, customRegion, sibling bool
		bridgeMACRegion                            bool
		want                                       error
	}{
		{name: "transition"},
		{name: "inactive RSTP omits port enable", hidesEnable: true},
		{name: "stock region reported as bridge MAC", bridgeMACRegion: true},
		{name: "active MSTP", mstpEnabled: true, want: switches.ErrConflict},
		{name: "active link", active: true, want: switches.ErrConflict},
		{name: "existing MST instance", instance: true, want: switches.ErrConflict},
		{name: "custom MSTP region", customRegion: true, want: switches.ErrConflict},
		{name: "TPE sibling", sibling: true, want: switches.ErrUnsupported},
		{name: "ignored write", discard: true, want: switches.ErrApplyUncertain},
		{name: "stock omits admin bits in both modes", hidesEnable: true, omitsReadbackEnable: true},
		{name: "previously reported admin bits missing from readback", omitsReadbackEnable: true, want: switches.ErrApplyUncertain},
		{name: "changed RSTP port during mode switch", collateral: true, want: switches.ErrApplyUncertain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, f := newTopologyFixture(t)
			f.stp["protocol"], f.stp["enable"] = "mstp", tc.mstpEnabled
			f.stp["globalStpSettings"].(map[string]any)["MSTPDefConfigurationName"] = "default"
			f.stp["globalStpSettings"].(map[string]any)["MSTPDefConfigurationRev"] = 0
			if tc.bridgeMACRegion {
				settings := f.stp["globalStpSettings"].(map[string]any)
				delete(settings, "MSTPDefConfigurationName")
				delete(settings, "MSTPDefConfigurationRev")
				settings["configurationName"], settings["configurationRev"] = d.mac, 0
			}
			if tc.customRegion {
				f.stp["globalStpSettings"].(map[string]any)["configurationName"] = "custom"
			}
			if tc.sibling {
				d.profile.model = "TPE-3102WS"
			}
			if tc.instance {
				f.instances = append(f.instances, map[string]any{"mstID": 1, "vlanList": "42", "priority": 32768})
			}
			f.active, f.discard, f.collateral = tc.active, tc.discard, tc.collateral
			f.inactiveRSTPHidesEnable = tc.hidesEnable
			f.activeRSTPHidesEnable = tc.omitsReadbackEnable
			intent := switches.RSTPIntent{Enabled: new(true), Protocol: new("rstp")}
			result, err := d.MutateRSTP(t.Context(), intent, false)
			if errors.Is(tc.want, switches.ErrConflict) || errors.Is(tc.want, switches.ErrUnsupported) {
				if !errors.Is(err, tc.want) || len(f.patches) != 0 {
					t.Fatalf("guard returned %+v, %v; writes=%v", result, err, f.patches)
				}
				return
			}
			if err != nil || !result.Changed || len(f.patches) != 0 {
				t.Fatalf("preview: %+v, %v; writes=%v", result, err, f.patches)
			}
			result, err = d.MutateRSTP(t.Context(), intent, true)
			const wantPatch = `/api/stp {"enable":true,"protocol":"rstp","globalStpSettings":{"priority":32768,"forwardDelay":15,"maximumAge":20,"txHoldCount":6,"helloTime":2}}`
			if !errors.Is(err, tc.want) || len(f.patches) != 1 || f.patches[0] != wantPatch {
				t.Fatalf("apply: %+v, %v; writes=%v", result, err, f.patches)
			}
			if tc.want == nil {
				after := result.After.(switches.RSTPConfig)
				if !after.Enabled || after.Protocol != "rstp" {
					t.Fatalf("readback: %+v", after)
				}
			}
		})
	}
}

func TestTopologyRSTPExpectedLivePorts(t *testing.T) {
	ctx := t.Context()
	d, f := newTopologyFixture(t)
	f.stp["enable"], f.stp["protocol"], f.active = false, "mstp", true
	settings := f.stp["globalStpSettings"].(map[string]any)
	settings["MSTPDefConfigurationName"], settings["MSTPDefConfigurationRev"] = "default", 0
	intent := switches.RSTPIntent{Enabled: new(true), Protocol: new("rstp"), ExpectedLivePorts: &[]string{"4"}}
	if _, err := d.MutateRSTP(ctx, intent, true); !errors.Is(err, switches.ErrConflict) || len(f.patches) != 0 {
		t.Fatalf("mismatched live ports: %v; writes=%v", err, f.patches)
	}
	intent.ExpectedLivePorts = &[]string{"8"}
	if result, err := d.MutateRSTP(ctx, intent, false); err != nil || !result.Changed || len(f.patches) != 0 {
		t.Fatalf("live preview: %+v, %v; writes=%v", result, err, f.patches)
	}
	if result, err := d.MutateRSTP(ctx, intent, true); err != nil || !result.Changed || len(f.patches) != 1 {
		t.Fatalf("live apply: %+v, %v; writes=%v", result, err, f.patches)
	}
	f.active = false
	if _, err := d.MutateRSTP(ctx, intent, false); !errors.Is(err, switches.ErrConflict) || len(f.patches) != 1 {
		t.Fatalf("no-op with changed links: %v; writes=%v", err, f.patches)
	}
}

func TestTopologyRSTPLostExpectedLinkAfterApply(t *testing.T) {
	d, f := newTopologyFixture(t)
	f.stp["enable"], f.active, f.dropLinkOnRSTPApply = false, true, true
	intent := switches.RSTPIntent{Enabled: new(true), ExpectedLivePorts: &[]string{"8"}}
	if _, err := d.MutateRSTP(t.Context(), intent, true); !errors.Is(err, switches.ErrApplyUncertain) || len(f.patches) != 1 {
		t.Fatalf("link lost after apply: %v; writes=%v", err, f.patches)
	}
}

func TestStockRSTPOperationalPortTable(t *testing.T) {
	d, f := newTopologyFixture(t)
	f.activeRSTPHidesEnable = true
	f.stp["rootBridge"] = map[string]any{
		"rootAddr": "02:00:00:00:00:10", "priority": 24576, "portNo": "8", "cost": 20000,
	}
	for _, row := range f.rstp {
		row["portRole"], row["portState"] = "Designated", "Forwarding"
		row["edgePortOper"], row["p2PMacOper"] = "No", "Yes"
	}
	got, err := d.SpanningTree(t.Context())
	if err != nil || !got.Enabled || got.Version != "rstp" || len(got.Ports) != len(f.rstp) {
		t.Fatalf("operational spanning tree = %+v, %v", got, err)
	}
	if got.RootBridgeID != "6000.020000000010" || got.RootPort != "8" || got.RootPathCost == nil || *got.RootPathCost != 20000 {
		t.Fatalf("spanning tree root = %q via %q, cost %v", got.RootBridgeID, got.RootPort, got.RootPathCost)
	}
	if port := got.Ports[0]; port.State != "Forwarding" || port.PathCost != "20000" ||
		port.RoleKind != switches.STPPortRoleDesignated || port.StateKind != switches.STPPortStateForwarding {
		t.Fatalf("RSTP port state = %+v", port)
	}
}

func TestTopologyLAGWritesAllNativeSlotsAndDetectsCollateralChanges(t *testing.T) {
	d, f := newTopologyFixture(t)
	mode := switches.LAGModeLACP
	members := []string{"5", "4"}
	intent := switches.LAGIntent{ID: "t1", Mode: &mode, Members: &members}
	if result, err := d.MutateLAG(t.Context(), intent, false); err != nil || !result.Changed || len(f.patches) != 0 {
		t.Fatalf("preview: %+v, %v; patches=%v", result, err, f.patches)
	}
	if result, err := d.MutateLAG(t.Context(), intent, true); err != nil || !result.Changed {
		t.Fatalf("apply: %+v, %v", result, err)
	}
	if len(f.groups) != 8 || f.groups[0]["mode"] != float64(2) || f.groups[0]["memberPorts"] != "4-5" || f.groups[7]["mode"] != float64(0) {
		t.Fatalf("LAG PATCH did not preserve all slots: %+v", f.groups)
	}
	if result, err := d.MutateLAG(t.Context(), intent, true); err != nil || result.Changed || len(f.patches) != 1 {
		t.Fatalf("no-op: %+v, %v; patches=%v", result, err, f.patches)
	}
	f.collateral = true
	mode = switches.LAGModeStatic
	if _, err := d.MutateLAG(t.Context(), intent, true); !errors.Is(err, switches.ErrApplyUncertain) {
		t.Fatalf("changed unrelated slot: %v", err)
	}
}

func TestTopologyLAGRefusesToResendAnUnrelatedActiveSlot(t *testing.T) {
	d, f := newTopologyFixture(t)
	f.groups[7]["mode"], f.groups[7]["memberPorts"], f.groups[7]["activePorts"] = float64(1), "6-7", "7"
	mode := switches.LAGModeLACP
	members := []string{"4", "5"}
	intent := switches.LAGIntent{ID: "t1", Mode: &mode, Members: &members}
	if _, err := d.MutateLAG(t.Context(), intent, false); !errors.Is(err, switches.ErrConflict) || len(f.patches) != 0 {
		t.Fatalf("active unrelated LAG: %v; patches=%v", err, f.patches)
	}
}

func TestTopologyLAGDisablesSlotWithExplicitEmptyMembership(t *testing.T) {
	d, f := newTopologyFixture(t)
	f.groups[0]["mode"], f.groups[0]["memberPorts"] = float64(1), "4-5"
	mode := switches.LAGModeDisabled
	intent := switches.LAGIntent{ID: "t1", Mode: &mode}
	if _, err := d.MutateLAG(t.Context(), intent, false); !errors.Is(err, switches.ErrInvalidRequest) {
		t.Fatalf("omitted members should retain the prior membership: %v", err)
	}
	members := []string{}
	intent.Members = &members
	if result, err := d.MutateLAG(t.Context(), intent, true); err != nil || !result.Changed {
		t.Fatalf("disable: %+v, %v", result, err)
	}
	if f.groups[0]["mode"] != float64(0) || f.groups[0]["memberPorts"] != "" {
		t.Fatalf("expected disabled slot with no configured members: %+v", f.groups[0])
	}
}

func TestTopologyLACPSettingsAndPortTimeoutWriteOnlyTheirNativeFields(t *testing.T) {
	d, f := newTopologyFixture(t)
	priority := 0
	if result, err := d.MutateLACP(t.Context(), switches.LACPIntent{SystemPriority: &priority}, true); err != nil || !result.Changed {
		t.Fatalf("LACP global apply: %+v, %v", result, err)
	}
	timeout := switches.LACPTimeoutShort
	intent := switches.LACPPortIntent{Port: "4", Timeout: &timeout}
	if result, err := d.MutateLACPPort(t.Context(), intent, true); err != nil || !result.Changed {
		t.Fatalf("LACP port apply: %+v, %v", result, err)
	}
	want := []string{
		`/api/lag {"systemPriority":0,"loadBalanceAlgorithm":"src-dest-mac"}`,
		`/api/lag {"portTimeout":[{"portNo":4,"timeout":"short"}]}`,
	}
	if len(f.patches) != len(want) || f.patches[0] != want[0] || f.patches[1] != want[1] {
		t.Fatalf("PATCHes: %+v", f.patches)
	}
}

func TestTopologyRejectsMissingFieldsAndUnqualifiedWrites(t *testing.T) {
	d, f := newTopologyFixture(t)
	delete(f.rstp[3], "priority")
	if _, err := d.RSTPPorts(t.Context()); err == nil {
		t.Fatal("accepted RSTP port with no configured priority")
	}
	f.groups[1]["lagID"] = 1
	if _, err := d.LinkAggregationConfig(t.Context()); err == nil {
		t.Fatal("accepted duplicate native LAG slot")
	}
	d.layer2DraftWrites = false
	enable := true
	if _, err := d.MutateLoopDetection(t.Context(), switches.LoopDetectionIntent{Enabled: &enable}, false); !errors.Is(err, switches.ErrUnsupported) {
		t.Fatalf("preview with draft writes disabled: %v", err)
	}
}

type topologyFixture struct {
	mu                      sync.Mutex
	stp                     map[string]any
	rstp                    []map[string]any
	instances               []map[string]any
	groups                  []map[string]any
	timeouts                []map[string]any
	lacp                    map[string]any
	lbd                     bool
	loopPortFault           bool
	loopSTPAfterWrite       bool
	loopUplink              string
	active                  bool
	dropLinkOnRSTPApply     bool
	discard                 bool
	collateral              bool
	inactiveRSTPHidesEnable bool
	activeRSTPHidesEnable   bool
	patches                 []string
	reads                   map[string]int
}

func newTopologyFixture(t *testing.T) (*device, *topologyFixture) {
	t.Helper()
	conn, f := newTopologyFixtureFor(t, draftFixtureModel{"TEG-3102WS", "v1.0R", "v1.00.16", 8, 10, "v3.01.347"})
	return conn.Session.(*device), f
}

func newTopologyFixtureFor(t *testing.T, model draftFixtureModel) (*switches.Connection, *topologyFixture) {
	t.Helper()
	f := &topologyFixture{
		stp: map[string]any{
			"enable": true, "protocol": "rstp",
			"globalStpSettings": map[string]any{"priority": 32768, "forwardDelay": 15, "maximumAge": 20, "txHoldCount": 6, "helloTime": 2},
		},
		lacp:       map[string]any{"systemPriority": 32768, "loadBalanceAlgorithm": "src-dest-mac"},
		instances:  []map[string]any{},
		loopUplink: "8",
		reads:      make(map[string]int),
	}
	for i := 1; i <= model.total+8; i++ {
		id := strconv.Itoa(i)
		if i > model.total {
			id = "t" + strconv.Itoa(i-model.total)
		}
		f.rstp = append(f.rstp, map[string]any{
			"portID": id, "priority": 128, "pathCost": 20000, "edgePortConf": "No", "p2PMacConf": "Auto", "enable": true,
		})
		if i <= 8 {
			f.groups = append(f.groups, map[string]any{"lagID": i, "mode": float64(0), "memberPorts": "", "activePorts": ""})
		}
		if i <= model.total {
			f.timeouts = append(f.timeouts, map[string]any{"portNo": i, "timeout": "long"})
		}
	}
	p := withFixtureWriteDigest(profileForFixture(t, model))
	overrides := model.overrides(t)
	overrides["/"] = loginPage + fmt.Sprintf(`<script src="%s"></script>`, p.writeBundle.path)
	target, _ := newFixture(t, overrides, func(w http.ResponseWriter, r *http.Request) bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.reads[r.Method+" "+r.URL.Path]++
		if r.Method == http.MethodGet && r.URL.Path == p.writeBundle.path {
			fmt.Fprint(w, fixtureBundle)
			return true
		}
		reply := map[string]any{"errCode": 0}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/gvrp":
			reply["gvrpConfs"] = map[string]any{"gvrpState": false}
		case "GET /api/vlans/vtp":
			reply["vtpConfs"] = map[string]any{"vtpState": false}
		case "GET /api/stp":
			reply["stpConfs"] = f.stp
		case "GET /api/stp/rstp":
			if f.inactiveRSTPHidesEnable && f.stp["protocol"] == "mstp" ||
				f.activeRSTPHidesEnable && f.stp["protocol"] == "rstp" {
				rows := make([]map[string]any, len(f.rstp))
				for i, row := range f.rstp {
					rows[i] = maps.Clone(row)
					delete(rows[i], "enable")
				}
				reply["rstpPortConfs"] = rows
			} else {
				reply["rstpPortConfs"] = f.rstp
			}
		case "GET /api/stp/mst":
			reply["mstpConfs"] = map[string]any{"mstInstance": f.instances, "mstPort": []any{}}
		case "GET /api/lbd":
			status := make([]map[string]any, model.total)
			for i := range status {
				status[i] = map[string]any{"portNo": i + 1, "portStatus": "Normal"}
			}
			if f.loopPortFault {
				status[model.total-1]["portStatus"] = "Loop"
			}
			reply["lbdConfs"] = map[string]any{"enable": f.lbd, "status": status}
		case "GET /api/lag":
			reply["lagConfs"] = map[string]any{
				"portTrunkings": f.groups, "portTimeout": f.timeouts,
				"systemPriority": f.lacp["systemPriority"], "loadBalanceAlgorithm": f.lacp["loadBalanceAlgorithm"],
			}
		case "GET /api/mirroring":
			reply["mirrorConfs"] = []any{
				map[string]any{"id": 1, "sessionState": false, "destPort": 0, "srcRxPorts": "", "srcTxPorts": ""},
				map[string]any{"id": 2, "sessionState": false, "destPort": 0, "srcRxPorts": "", "srcTxPorts": ""},
				map[string]any{"id": 3, "sessionState": false, "destPort": 0, "srcRxPorts": "", "srcTxPorts": ""},
			}
		case "GET /api/system/settings/mgmtinterface":
			reply["mgmtInterface"] = map[string]any{"vlanID": 1, "uplinkPort": f.loopUplink}
		case "GET /api/system/settings/network":
			reply["networkConfs"] = []any{}
		case "GET /api/system/settings/network/ipv6":
			reply["networkIntfIPv6"] = []any{}
		case "GET /api/system/settings/mgmtinterface/ipv6/advanced":
			reply["mgmtIntfIPv6"] = map[string]any{"mgmtIPv6Addr": []any{}}
		case "GET /api/voicevlan":
			reply["voiceVlanConfs"] = map[string]any{"voiceVlanState": "Disabled", "voiceVlanID": 0}
		case "GET /api/customize_vlan":
			reply["vlanConfs"] = []any{map[string]any{"vlanID": 1, "vlanName": "Default", "tagged_ports": "", "untagged_ports": fmt.Sprintf("1-%d", model.total), "forbidden_ports": "", "advertise_state": true}}
		case "GET /api/vlans/advanced":
			reply["vlanAdvancedConfs"] = []any{map[string]any{"vlanID": 1, "vlanStatus": "Static"}}
		case "GET /api/ports":
			fmt.Fprint(w, portReplyWithCount(t, model.total, func(rows []map[string]any) []map[string]any {
				for _, row := range rows {
					row["pvid"], row["tagged_vlans"], row["untagged_vlans"] = 1, "", "1"
					if strings.HasPrefix(row["portID"].(string), "t") {
						row["untagged_vlans"] = ""
					}
					row["linkSpeed"] = "Disconnected"
					if f.active && row["portID"] == "8" {
						row["linkSpeed"] = "1G"
					}
				}
				return rows
			}))
			return true
		case "PATCH /api/stp", "PATCH /api/stp/rstp", "PATCH /api/lbd", "PATCH /api/lag":
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
			}
			f.patches = append(f.patches, r.URL.Path+" "+string(body))
			if !f.discard {
				f.apply(t, r.URL.Path, body)
			}
		default:
			return false
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"restful_res": reply}); err != nil {
			t.Error(err)
		}
		return true
	})
	conn, err := connect(t.Context(), target, true, credentials(t), []profile{p})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	return conn, f
}

func (f *topologyFixture) apply(t *testing.T, path string, body []byte) {
	t.Helper()
	var object map[string]any
	switch path {
	case "/api/stp/rstp":
		var rows []map[string]any
		if err := json.Unmarshal(body, &rows); err != nil || len(rows) != 1 || rows[0]["portID"] != "4" {
			t.Errorf("invalid RSTP port PATCH: %s", body)
			return
		}
		f.rstp[3] = rows[0]
		return
	default:
		if err := json.Unmarshal(body, &object); err != nil {
			t.Error(err)
			return
		}
	}
	switch path {
	case "/api/stp":
		before := f.stp["globalStpSettings"].(map[string]any)
		after := object["globalStpSettings"].(map[string]any)
		for _, field := range []string{"MSTPDefConfigurationName", "MSTPDefConfigurationRev"} {
			if value, ok := before[field]; ok {
				after[field] = value
			}
		}
		f.stp = object
		if f.dropLinkOnRSTPApply {
			f.active = false
		}
		if f.collateral {
			f.rstp[0]["priority"] = 64
		}
	case "/api/lbd":
		f.lbd = object["enable"] == true
		if f.loopSTPAfterWrite {
			f.stp["enable"] = false
		}
	case "/api/lag":
		switch {
		case object["portTrunkings"] != nil:
			for i, row := range object["portTrunkings"].([]any) {
				f.groups[i] = row.(map[string]any)
				f.groups[i]["activePorts"] = ""
			}
			if f.collateral {
				f.groups[7]["mode"], f.groups[7]["memberPorts"] = float64(1), "6-7"
			}
		case object["portTimeout"] != nil:
			row := object["portTimeout"].([]any)[0].(map[string]any)
			f.timeouts[int(row["portNo"].(float64))-1] = row
		default:
			f.lacp = object
		}
	}
}
