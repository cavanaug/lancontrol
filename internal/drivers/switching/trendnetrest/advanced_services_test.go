package trendnetrest

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

type advancedFixtureTransport struct {
	next http.RoundTripper
	mu   sync.Mutex
	get  map[string]string

	wants []advancedFixtureWrite
	seen  int
	t     *testing.T
}

type advancedFixtureWrite struct {
	path, method, body string
	readPath, reply    string
	status             int
}

func (f *advancedFixtureTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := req.URL.Path
	reply, tracked := f.get[path]
	if !tracked && path != "/api/stp/delete_mst" {
		return f.next.RoundTrip(req)
	}
	r := httptest.NewRecorder()
	if req.Header.Get("Authorization") != "Bearer fixture-token" {
		f.t.Error("request did not use the authenticated session")
	}
	if req.Method == http.MethodGet {
		_, _ = r.WriteString(`{"restful_res":{"errCode":0,` + reply + `}}`)
		return r.Result(), nil
	}
	if f.seen >= len(f.wants) {
		f.t.Errorf("unexpected native request: %s %s", req.Method, path)
		r.WriteHeader(http.StatusBadRequest)
		return r.Result(), nil
	}
	want := f.wants[f.seen]
	f.seen++
	var got, expected any
	if err := json.NewDecoder(req.Body).Decode(&got); err != nil {
		f.t.Error(err)
	}
	if err := json.Unmarshal([]byte(want.body), &expected); err != nil {
		f.t.Fatal(err)
	}
	if path != want.path || req.Method != want.method || !reflect.DeepEqual(got, expected) {
		f.t.Errorf("%s %s payload = %v; want %s %s %v", req.Method, path, got, want.method, want.path, expected)
	}
	if want.readPath != "" {
		f.get[want.readPath] = want.reply
	}
	if want.status != 0 {
		r.WriteHeader(want.status)
	}
	_, _ = r.WriteString(`{"restful_res":{"errCode":0}}`)
	return r.Result(), nil
}

func advancedFixture(t *testing.T, conn *switches.Connection, reads map[string]string, writes ...advancedFixtureWrite) (*device, *advancedFixtureTransport) {
	t.Helper()
	d := conn.Session.(*device)
	f := &advancedFixtureTransport{next: d.client.Transport, get: reads, wants: writes, t: t}
	d.client.Transport = f
	t.Cleanup(func() {
		if f.seen != len(f.wants) {
			t.Errorf("sent %d native writes, want %d", f.seen, len(f.wants))
		}
	})
	return d, f
}

func TestAdvancedQoSGlobalNativePayloadAndDraftGate(t *testing.T) {
	conn, _ := newFirmwareFixture(t)
	const path = "/api/system/settings/qos"
	const before = `"qosConfs":{"enable":true,"scheduleMethod":"Strict Priority","trustMode":"802.1p-DSCP"}`
	const after = `{"enable":true,"scheduleMethod":"WRR","trustMode":"DSCP","wrrWeight":[{"queueID":1,"queueWeight":0},{"queueID":2,"queueWeight":2},{"queueID":3,"queueWeight":3},{"queueID":4,"queueWeight":4},{"queueID":5,"queueWeight":5},{"queueID":6,"queueWeight":6},{"queueID":7,"queueWeight":7},{"queueID":8,"queueWeight":128}]}`
	d, f := advancedFixture(t, conn, map[string]string{path: before}, advancedFixtureWrite{path, "PATCH", after, path, `"qosConfs":` + after, 0})
	initial, err := d.QoSGlobal(t.Context())
	if err != nil || initial.TrustMode != switches.QoSTrustCoSDSCP || initial.Scheduler != switches.QoSSchedulerStrict || initial.WRRWeights == nil {
		t.Fatalf("QosGlobal = %+v, %v", initial, err)
	}
	trust, scheduler := switches.QoSTrustDSCP, switches.QoSSchedulerWRR
	intent := switches.QoSGlobalIntent{TrustMode: &trust, Scheduler: &scheduler, WRRWeights: []int{0, 2, 3, 4, 5, 6, 7, 128}}
	if _, err := d.MutateQoSGlobal(webmgmt.WithVerifiedOnly(t.Context()), intent, true); !errors.Is(err, switches.ErrUnsupported) {
		t.Fatalf("verified-only write error = %v", err)
	}
	for idx, apply := range []bool{false, true, true} {
		result, err := d.MutateQoSGlobal(t.Context(), intent, apply)
		if err != nil || result.Changed != (idx < 2) || (idx == 0 && f.seen != 0) {
			t.Fatalf("apply=%t, result = %+v, err = %v", apply, result, err)
		}
	}
	intent.Expected = &initial
	if _, err := d.MutateQoSGlobal(t.Context(), intent, true); !errors.Is(err, switches.ErrConflict) {
		t.Fatalf("stale global QoS error = %v", err)
	}
}

func TestAdvancedQoSGlobalRejectsIncompleteWRR(t *testing.T) {
	conn, _ := newFirmwareFixture(t)
	d, _ := advancedFixture(t, conn, map[string]string{
		"/api/system/settings/qos": `"qosConfs":{"enable":true,"scheduleMethod":"WRR","trustMode":"DSCP","wrrWeight":[{"queueID":1,"queueWeight":0}]}`,
	})
	if _, err := d.QoSGlobal(t.Context()); err == nil {
		t.Fatal("incomplete WRR table accepted")
	}
}

func TestAdvancedDAIProtectedAndUncertain(t *testing.T) {
	m := draftFixtureModels[len(draftFixtureModels)-1]
	overrides := m.overrides(t)
	conn, _ := newFirmwareFixtureFor(t, profileForFixture(t, m), overrides, "4")
	const vlans = "/api/system/settings/dai/vlan"
	const ports = "/api/system/settings/dai/port"
	const validation = "/api/system/settings/dai/validation"
	rows := make([]map[string]any, m.total)
	for i := range rows {
		rows[i] = map[string]any{"portNo": i + 1, "trustEnable": false}
	}
	b, _ := json.Marshal(rows)
	d, _ := advancedFixture(t, conn, map[string]string{
		vlans:      `"daiVlanConfs":[]`,
		ports:      `"daiPortConfs":` + string(b),
		validation: `"daiValidConfs":[{"srcMacState":true,"dstMacState":false,"ipState":false}]`,
	}, advancedFixtureWrite{validation, "PATCH", `[{"srcMacState":true,"dstMacState":false,"ipState":true}]`, "", "", http.StatusGatewayTimeout})
	before, err := d.DAI(t.Context())
	if err != nil || len(before.Ports) != m.total || before.VLANs == nil || !before.Validation.SourceMAC {
		t.Fatalf("DAI: %+v, %v", before, err)
	}
	for _, intent := range []switches.DAIIntent{
		{VLAN: &switches.DAIVLANIntent{ID: 1, Enabled: new(true)}},
		{Port: &switches.DAIPortIntent{Port: "8", Trusted: new(true)}},
	} {
		if _, err := d.MutateDAI(t.Context(), intent, true); !errors.Is(err, switches.ErrConflict) {
			t.Fatalf("protected DAI intent: %v", err)
		}
	}
	intent := switches.DAIIntent{Validation: &switches.DAIValidationIntent{IP: new(true)}}
	if got, err := d.MutateDAI(t.Context(), intent, false); err != nil || !got.Changed {
		t.Fatalf("DAI preview = %+v, %v", got, err)
	}
	if _, err := d.MutateDAI(t.Context(), intent, true); !errors.Is(err, switches.ErrApplyUncertain) {
		t.Fatalf("native failure = %v", err)
	}
}

func TestAdvancedDAINativeVLANAndPortChanges(t *testing.T) {
	m := draftFixtureModels[len(draftFixtureModels)-1]
	conn, fw := newFirmwareFixtureFor(t, profileForFixture(t, m), m.overrides(t), "4")
	fw.mu.Lock()
	fw.vlans[70] = map[string]any{"vlanID": 70, "vlanName": "Inactive", "tagged_ports": "4", "untagged_ports": "", "forbidden_ports": "", "advertise_state": true}
	fw.mu.Unlock()
	const vlans = "/api/system/settings/dai/vlan"
	const ports = "/api/system/settings/dai/port"
	const validation = "/api/system/settings/dai/validation"
	portRows := make([]string, m.total)
	for i := range portRows {
		portRows[i] = `{"portNo":` + strconv.Itoa(i+1) + `,"trustEnable":false}`
	}
	d, f := advancedFixture(t, conn, map[string]string{
		vlans:      `"daiVlanConfs":[]`,
		ports:      `"daiPortConfs":[` + strings.Join(portRows, ",") + `]`,
		validation: `"daiValidConfs":[{"srcMacState":false,"dstMacState":true,"ipState":true}]`,
	},
		advancedFixtureWrite{vlans, "PATCH", `[{"vlanID":70,"vlanState":true}]`, vlans, `"daiVlanConfs":[{"vlanID":70}]`, 0},
		advancedFixtureWrite{vlans, "PATCH", `[{"vlanID":70,"vlanState":false}]`, vlans, `"daiVlanConfs":[]`, 0},
		// The requested port changes, but a second port is modified
		// unexpectedly. A selected-row verifier would report success.
		advancedFixtureWrite{ports, "PATCH", `[{"portNo":4,"trustEnable":true}]`, ports,
			`"daiPortConfs":[` + strings.Replace(strings.Replace(strings.Join(portRows, ","), portRows[3], `{"portNo":4,"trustEnable":true}`, 1), portRows[4], `{"portNo":5,"trustEnable":true}`, 1) + `]`, 0},
	)
	for idx, enable := range []bool{true, false} {
		intent := switches.DAIIntent{VLAN: &switches.DAIVLANIntent{ID: 70, Enabled: &enable}}
		if got, err := d.MutateDAI(t.Context(), intent, true); err != nil || !got.Changed {
			t.Fatalf("DAI VLAN enable=%t result = %+v, %v", enable, got, err)
		}
		if got, err := d.MutateDAI(t.Context(), intent, true); err != nil || got.Changed || f.seen != idx+1 {
			t.Fatalf("DAI VLAN no-op enable=%t result = %+v, %v (writes %d)", enable, got, err, f.seen)
		}
	}
	port := switches.DAIIntent{Port: &switches.DAIPortIntent{Port: "4", Trusted: new(true)}}
	if _, err := d.MutateDAI(t.Context(), port, true); !errors.Is(err, switches.ErrApplyUncertain) {
		t.Fatalf("divergent port table returned %v", err)
	}
}

func TestAdvancedMSTPRegionProtectsTopologyAndVerifiesFullGlobalState(t *testing.T) {
	conn, fw := newFirmwareFixture(t)
	const stp = "/api/stp"
	const mst = "/api/stp/mst"
	const cist = "/api/stp/cist"
	const before = `{"enable":true,"protocol":"mstp","globalStpSettings":{"configurationName":"Lab","configurationRev":7,"priority":32768,"forwardDelay":15,"maximumAge":20,"txHoldCount":6,"helloTime":2}}`
	const after = `{"enable":true,"protocol":"mstp","globalStpSettings":{"configurationName":"Lab","configurationRev":0,"priority":32768,"forwardDelay":15,"maximumAge":20,"txHoldCount":6,"helloTime":2}}`
	const divergent = `{"enable":true,"protocol":"mstp","globalStpSettings":{"configurationName":"Other","configurationRev":0,"priority":32768,"forwardDelay":15,"maximumAge":20,"txHoldCount":6,"helloTime":3}}`
	d, f := advancedFixture(t, conn, map[string]string{
		stp:  `"stpConfs":` + before,
		mst:  `"mstpConfs":{"mstInstance":[],"mstPort":[]}`,
		cist: fixtureCIST(t, 10),
	},
		advancedFixtureWrite{stp, "PATCH", after, stp, `"stpConfs":` + after, 0},
		advancedFixtureWrite{stp, "PATCH", strings.Replace(after, `"Lab"`, `"Other"`, 1), stp, `"stpConfs":` + divergent, 0},
	)
	intent := switches.MSTPRegionIntent{Revision: new(0)}
	fw.mu.Lock()
	fw.lagFixture = true
	fw.mu.Unlock()
	if _, err := d.MutateMSTPRegion(t.Context(), intent, true); !errors.Is(err, switches.ErrConflict) || f.seen != 0 {
		t.Fatalf("expected LAG conflict, got %v (writes %d)", err, f.seen)
	}
	fw.mu.Lock()
	fw.lagFixture = false
	fw.mu.Unlock()
	cistRows := f.get[cist]
	f.get[cist] = strings.Replace(cistRows, `"portID":"2","portRole":"Designated"`, `"portID":"2","portRole":"Root"`, 1)
	if _, err := d.MutateMSTPRegion(t.Context(), intent, false); !errors.Is(err, switches.ErrConflict) || f.seen != 0 {
		t.Fatalf("expected active topology conflict, got %v (writes %d)", err, f.seen)
	}
	f.get[cist] = cistRows
	if result, err := d.MutateMSTPRegion(t.Context(), intent, true); err != nil || !result.Changed {
		t.Fatalf("revision apply = %+v, %v", result, err)
	}
	intent = switches.MSTPRegionIntent{Name: new("Other")}
	if _, err := d.MutateMSTPRegion(t.Context(), intent, true); !errors.Is(err, switches.ErrApplyUncertain) {
		t.Fatalf("unexpected change to hello time returned %v", err)
	}
}

func TestAdvancedMSTPReadsStockDefaultRegionFields(t *testing.T) {
	conn, _ := newFirmwareFixture(t)
	d, f := advancedFixture(t, conn, map[string]string{
		"/api/stp":     `"stpConfs":{"enable":true,"protocol":"mstp","globalStpSettings":{"MSTPDefConfigurationName":"Default","MSTPDefConfigurationRev":7}}`,
		"/api/stp/mst": `"mstpConfs":{"mstInstance":[],"mstPort":[]}`,
	})
	got, err := d.MSTP(t.Context())
	if err != nil || got.Region == nil || got.Region.Name != "Default" || got.Region.Revision != 7 {
		t.Fatalf("stock default region: %+v, %v", got, err)
	}
	f.get["/api/stp"] = `"stpConfs":{"enable":true,"protocol":"mstp","globalStpSettings":{"configurationName":"","configurationRev":0,"MSTPDefConfigurationName":"Default","MSTPDefConfigurationRev":7}}`
	got, err = d.MSTP(t.Context())
	if err != nil || got.Region == nil || got.Region.Name != "" || got.Region.Revision != 0 {
		t.Fatalf("explicit empty name and zero revision: %+v, %v", got, err)
	}
}

func TestAdvancedMSTPInstanceWriteAndProtectedVLAN(t *testing.T) {
	conn, fw := newFirmwareFixture(t)
	fw.mu.Lock()
	for id, vlan := range map[int]string{70: "Testing", 71: "Another"} {
		fw.vlans[id] = map[string]any{"vlanID": id, "vlanName": vlan, "tagged_ports": "4", "untagged_ports": "", "forbidden_ports": "", "advertise_state": true}
	}
	fw.mu.Unlock()
	const stp = "/api/stp"
	const mst = "/api/stp/mst"
	const globals = `"stpConfs":{"enable":true,"protocol":"mstp","globalStpSettings":{"configurationName":"Lab","configurationRev":0,"priority":32768,"forwardDelay":15,"maximumAge":20,"txHoldCount":6,"helloTime":2}}`
	const instances = `"mstpConfs":{"mstInstance":[{"mstID":1,"vlanList":"70","priority":32768}],"mstPort":[]}`
	d, _ := advancedFixture(t, conn, map[string]string{stp: globals, mst: instances, "/api/stp/cist": fixtureCIST(t, 10)},
		advancedFixtureWrite{
			mst, "POST", `[{"mstID":2,"vlanList":"71","priority":32768}]`, mst,
			`"mstpConfs":{"mstInstance":[{"mstID":1,"vlanList":"70","priority":32768},{"mstID":2,"vlanList":"71","priority":32768}],"mstPort":[]}`, 0,
		},
		advancedFixtureWrite{
			mst, "PATCH", `{"mstInstance":[{"mstID":2,"vlanList":"71","priority":4096}]}`, mst,
			`"mstpConfs":{"mstInstance":[{"mstID":1,"vlanList":"70","priority":32768},{"mstID":2,"vlanList":"71","priority":4096}],"mstPort":[]}`, 0,
		},
		advancedFixtureWrite{"/api/stp/delete_mst", "POST", `[{"mstID":2}]`, mst, instances, 0},
	)
	for _, tc := range []struct {
		vlans []int
		err   error
	}{{[]int{1}, switches.ErrConflict}, {[]int{70}, switches.ErrConflict}, {[]int{72}, switches.ErrNotFound}} {
		intent := switches.MSTPInstanceIntent{ID: 2, Action: "create", VLANs: tc.vlans}
		if _, err := d.MutateMSTPInstance(t.Context(), intent, true); !errors.Is(err, tc.err) {
			t.Fatalf("create MST with VLANs %v = %v, want %v", tc.vlans, err, tc.err)
		}
	}
	for _, intent := range []switches.MSTPInstanceIntent{
		{ID: 2, Action: "create", VLANs: []int{71}},
		{ID: 2, Action: "update", Priority: new(4096)},
		{ID: 2, Action: "delete"},
	} {
		plan, err := d.MutateMSTPInstance(t.Context(), intent, false)
		if err != nil || !plan.Changed {
			t.Fatalf("MSTP %s preview = %+v, %v", intent.Action, plan, err)
		}
		if got, err := d.MutateMSTPInstance(t.Context(), intent, true); err != nil || !reflect.DeepEqual(got, plan) {
			t.Fatalf("MSTP %s apply = %+v, %v; plan %+v", intent.Action, got, err, plan)
		}
	}
}

func fixtureCIST(t *testing.T, count int) string {
	t.Helper()
	rows := make([]map[string]any, count)
	for i := range rows {
		rows[i] = map[string]any{
			"portID": strconv.Itoa(i + 1), "priority": 128, "pathCost": 20000, "edgePortConf": "Yes",
			"p2PMacConf": "Auto", "enable": true, "rootGuard": "No", "restrictedTCN": "No",
			"edgePortOper": "Yes", "portRole": "Designated", "portState": "Forwarding",
		}
	}
	data, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	return `"cistPortConfs":` + string(data)
}
