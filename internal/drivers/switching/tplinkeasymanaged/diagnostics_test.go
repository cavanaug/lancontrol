package tplinkeasymanaged

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestStockDiagnosticReads(t *testing.T) {
	fixture := newLoopback(t)
	fixture.pages["cfg_LoopPreventionRpm.html"] = &fstest.MapFile{Data: []byte(`<script>
var portNum=8; var lpEn=[1]; var recTime=["00:05"]; var portState=[0,1,2,0,0,0,0,0];</script>`)}
	fixture.pages["cfg_IgmpSnoopingRpm.html"] = &fstest.MapFile{Data: []byte(`<script>
var igmp_ds={state:1,fastleaveState:0,suppressionState:1,rstic:0,rdyna:0,vlanState:2,count:128};</script>`)}
	fixture.pages["l2mcentry.xml"] = &fstest.MapFile{}
	pageNumber := 0
	fixture.intercept = func(r *http.Request) bool {
		switch r.URL.Path {
		case "/cfg_IgmpSnoopingRpm.html":
			pageNumber = 0
		case "/l2mcentry.xml":
			// Return the empty block first, then one learned group and end-of-table.
			page := fixture.pages["l2mcentry.xml"]
			if pageNumber == 0 {
				page.Data = []byte("0;16;;0;0")
			} else {
				page.Data = []byte("16;112;0xef010203,42,0x102&;1;1")
			}
			pageNumber++
		}
		return false
	}
	fixture.pages["cfg_PortMirrorRpm.html"] = &fstest.MapFile{Data: []byte(`<script>
var max_mirror_num=2; var mirr_info={mirrEn:[1,0],mirrPort:[5,0],ingress:[1,0,0,0,0,0,0,0],egress:[0,1,0,0,0,0,0,0]}; var max_port_num=8;</script>`)}
	srv := httptest.NewServer(fixture)
	defer srv.Close()
	ctx := t.Context()
	conn, err := Connect(ctx, srv.URL, true, credentials)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if conn.Loop == nil || conn.LoopConfigRead == nil || conn.LoopPortsRead == nil ||
		conn.IGMP == nil || conn.IGMPConfigRead == nil || conn.IGMPGroupsRead == nil || conn.MirroringRead == nil {
		t.Fatalf("missing stock diagnostics: %+v", conn.Services)
	}
	if conn.IGMPFastLeaveRead != nil {
		t.Fatal("legacy TL-SG208E has global fast leave only")
	}
	config, err := conn.LoopConfigRead.LoopDetectionConfig(ctx)
	if err != nil || !config.Enabled {
		t.Fatalf("loop configuration = %+v, %v", config, err)
	}
	loop, err := conn.Loop.LoopProtection(ctx)
	if err != nil || loop.Mode != "enabled" || len(loop.Ports) != 8 || loop.Ports[1].State != "blocked" {
		t.Fatalf("loop protection = %+v, %v", loop, err)
	}
	ports, err := conn.LoopPortsRead.LoopDetectionPorts(ctx)
	if err != nil || len(ports) != 8 || ports[2] != (switches.LoopDetectionPortStatus{Port: "3", Status: "loop-detected"}) {
		t.Fatalf("loop ports = %+v, %v", ports, err)
	}
	igmp, err := conn.IGMPConfigRead.IGMPConfig(ctx)
	if err != nil || !igmp.Global.Enabled || igmp.Global.ReportSuppression == nil ||
		*igmp.Global.ReportSuppression != 1 || !igmp.VLANsUnavailable {
		t.Fatalf("IGMP configuration = %+v, %v", igmp, err)
	}
	wantGroups := []switches.MulticastGroup{{Address: "239.1.2.3", VLAN: 42, Port: "1"}, {Address: "239.1.2.3", VLAN: 42, Port: "8"}}
	status, err := conn.IGMP.IGMPSnooping(ctx)
	if err != nil || !status.Enabled || status.GroupsUnavailable || !reflect.DeepEqual(status.Groups, wantGroups) {
		t.Fatalf("IGMP status = %+v, %v", status, err)
	}
	groups, err := conn.IGMPGroupsRead.IGMPGroups(ctx)
	if err != nil || !reflect.DeepEqual(groups, wantGroups) {
		t.Fatalf("IGMP groups = %+v, %v", groups, err)
	}
	sessions, err := conn.MirroringRead.PortMirroring(ctx)
	wantSessions := []switches.MirrorSession{
		{ID: 1, Enabled: true, DestinationPort: "5", RXSourcePorts: []string{"1"}, TXSourcePorts: []string{"2"}},
		{ID: 2, RXSourcePorts: []string{}, TXSourcePorts: []string{}},
	}
	if err != nil || !reflect.DeepEqual(sessions, wantSessions) {
		t.Fatalf("mirror sessions = %+v, %v", sessions, err)
	}
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if len(fixture.writes) != 0 {
		t.Fatal("diagnostic reads performed a write")
	}
}

func TestStockIGMPGroupsPreservePhysicalAndLogicalPortIDs(t *testing.T) {
	fixture := newLoopback(t)
	fixture.replace(portPage, "trunk_info:[0,0,0,0,0,0,0,0,", "trunk_info:[0,0,0,0,0,2,2,0,")
	fixture.pages[igmpPage] = &fstest.MapFile{Data: []byte(`<script>
var igmp_ds={state:1,fastleaveState:0,suppressionState:0,rstic:0,rdyna:0,vlanState:2,count:128};</script>`)}
	fixture.pages[groupsPage] = &fstest.MapFile{Data: []byte("0;16;0xef010203,42,0x1c4&;1;1")}
	server := httptest.NewServer(fixture)
	defer server.Close()
	ctx := t.Context()
	conn, err := Connect(ctx, server.URL, true, credentials)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	groups, err := conn.IGMPGroupsRead.IGMPGroups(ctx)
	want := []switches.MulticastGroup{
		{Address: "239.1.2.3", VLAN: 42, Port: "2"},
		{Address: "239.1.2.3", VLAN: 42, Port: "8"},
		{Address: "239.1.2.3", VLAN: 42, Port: "LAG2"},
	}
	if err != nil || !reflect.DeepEqual(groups, want) {
		t.Fatalf("IGMP groups = %+v, %v; want %+v", groups, err, want)
	}
	fixture.replace(groupsPage, "0x1c4", "0x1c5")
	if rows, err := conn.IGMPGroupsRead.IGMPGroups(ctx); err == nil {
		t.Fatalf("reserved port bit accepted: %+v", rows)
	}
}

func TestNativeIGMPGlobalWriteRequiresReadback(t *testing.T) {
	for _, test := range []struct {
		name  string
		apply bool
		busy  bool
	}{
		{name: "unchanged acknowledgement"},
		{name: "verified", apply: true},
		{name: "multiple live ports", busy: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newLoopback(t)
			if test.busy {
				fixture.replace(portData, "0,0,0,0,0,0,0,1,&1,", "1,0,0,0,0,0,0,1,&1,")
				fixture.replace(portData, "0,0,0,0,0,0,0,1,&0,", "1,0,0,0,0,0,0,1,&0,")
			}
			fixture.pages["cfg_IgmpSnoopingRpm.html"] = &fstest.MapFile{Data: []byte(`<script>
var igmp_ds={state:0,fastleaveState:0,suppressionState:1,rstic:0,rdyna:0,vlanState:2,count:0};</script>`)}
			fixture.apply = func(path string, values url.Values) {
				if path != "/igmpSnooping.cgi" || !reflect.DeepEqual(values, url.Values{"igmp_mode": {"1"}}) {
					t.Errorf("unexpected native IGMP mutation %q %v", path, values)
				}
				if test.apply {
					page := fixture.pages["cfg_IgmpSnoopingRpm.html"]
					page.Data = []byte(strings.Replace(string(page.Data), "state:0", "state:1", 1))
				}
			}
			srv := httptest.NewServer(fixture)
			defer srv.Close()
			ctx := t.Context()
			conn, err := Connect(ctx, srv.URL, true, credentials)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if conn.IGMPConfigWrite == nil || conn.IGMPVLANWrite {
				t.Fatal("global IGMP mutation was not independently bound")
			}
			enabled := true
			intent := switches.MulticastSnoopingIntent{Global: &switches.MulticastSnoopingGlobalIntent{Enabled: &enabled}}
			preview, err := conn.IGMPConfigWrite.UpdateIGMP(ctx, intent, false)
			if test.busy {
				result, applyErr := conn.IGMPConfigWrite.UpdateIGMP(ctx, intent, true)
				if !errors.Is(err, switches.ErrConflict) || !errors.Is(applyErr, switches.ErrConflict) || fixtureIGMPWrites(fixture) != 0 {
					t.Fatalf("busy-port preview = %+v, %v; apply = %+v, %v", preview, err, result, applyErr)
				}
				return
			}
			if err != nil || !preview.Changed || !preview.After.(switches.MulticastSnoopingGlobal).Enabled ||
				fixtureIGMPWrites(fixture) != 0 {
				t.Fatalf("IGMP preview = %+v, %v", preview, err)
			}
			result, err := conn.IGMPConfigWrite.UpdateIGMP(ctx, intent, true)
			if fixtureIGMPWrites(fixture) != 1 {
				t.Fatal("expected one request to change global IGMP")
			}
			if !test.apply {
				if !errors.Is(err, switches.ErrApplyUncertain) {
					t.Fatalf("unverified apply = %+v, %v", result, err)
				}
				return
			}
			if err != nil || !result.Changed || !result.After.(switches.MulticastSnoopingGlobal).Enabled {
				t.Fatalf("verified apply = %+v, %v", result, err)
			}
			again, err := conn.IGMPConfigWrite.UpdateIGMP(ctx, intent, true)
			if err != nil || again.Changed || fixtureIGMPWrites(fixture) != 1 {
				t.Fatalf("no-op apply = %+v, %v", again, err)
			}
		})
	}
}

func TestNativeIGMPApplyRechecksProtectedState(t *testing.T) {
	for _, test := range []struct {
		name          string
		beforeSend    bool
		lateRead      bool
		lostReadback  bool
		mutateRuntime func(*loopback)
	}{
		{name: "second link before send", beforeSend: true, mutateRuntime: raiseSecondLink},
		{name: "loop before send", beforeSend: true, mutateRuntime: markLoop},
		{name: "link changes while rereading management before send", beforeSend: true, lateRead: true, mutateRuntime: raiseSecondLink},
		{name: "second link after send", mutateRuntime: raiseSecondLink},
		{name: "loop after send", mutateRuntime: markLoop},
		{name: "port readback fails after send", lostReadback: true},
		{name: "management address after send", mutateRuntime: func(f *loopback) {
			page := f.pages[ipPage]
			page.Data = []byte(strings.Replace(string(page.Data), "192.0.2.30", "192.0.2.31", 1))
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newLoopback(t)
			fixture.pages[igmpPage] = &fstest.MapFile{Data: []byte(`<script>
var igmp_ds={state:0,fastleaveState:0,suppressionState:1,rstic:0,rdyna:0,vlanState:2,count:0};</script>`)}
			igmpReads := 0
			fixture.intercept = func(r *http.Request) bool {
				switch r.URL.Path {
				case "/" + igmpPage:
					igmpReads++
					if igmpReads == 2 && test.beforeSend && !test.lateRead {
						test.mutateRuntime(fixture)
					}
				case "/" + ipPage:
					if igmpReads == 2 && test.lateRead {
						test.mutateRuntime(fixture)
					}
				case "/" + portData:
					return test.lostReadback && len(fixture.writes) != 0
				}
				return false
			}
			fixture.apply = func(path string, values url.Values) {
				if path != "/igmpSnooping.cgi" || !reflect.DeepEqual(values, url.Values{"igmp_mode": {"1"}}) {
					t.Errorf("unexpected native IGMP mutation %q %v", path, values)
				}
				page := fixture.pages[igmpPage]
				page.Data = []byte(strings.Replace(string(page.Data), "state:0", "state:1", 1))
				if !test.beforeSend && test.mutateRuntime != nil {
					test.mutateRuntime(fixture)
				}
			}
			server := httptest.NewServer(fixture)
			defer server.Close()
			ctx := t.Context()
			conn, err := Connect(ctx, server.URL, true, credentials)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			enable := true
			intent := switches.MulticastSnoopingIntent{Global: &switches.MulticastSnoopingGlobalIntent{Enabled: &enable}}
			_, err = conn.IGMPConfigWrite.UpdateIGMP(ctx, intent, true)
			wantErr, wantWrites := switches.ErrApplyUncertain, 1
			if test.beforeSend {
				wantErr, wantWrites = switches.ErrConflict, 0
			}
			if writes := fixtureIGMPWrites(fixture); !errors.Is(err, wantErr) || writes != wantWrites {
				t.Fatalf("apply = %v with %d writes; want %v with %d writes", err, writes, wantErr, wantWrites)
			}
		})
	}
}

func raiseSecondLink(f *loopback) {
	page := f.pages[portData]
	page.Data = []byte(strings.NewReplacer(
		"0,0,0,0,0,0,0,1,&1,", "1,0,0,0,0,0,0,1,&1,",
		"0,0,0,0,0,0,0,1,&0,", "1,0,0,0,0,0,0,1,&0,",
	).Replace(string(page.Data)))
}

func markLoop(f *loopback) {
	page := f.pages[portPage]
	page.Data = []byte(strings.Replace(string(page.Data), "portState = [0,0,", "portState = [0,2,", 1))
}

func fixtureIGMPWrites(fixture *loopback) int {
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	return len(fixture.writes)
}
