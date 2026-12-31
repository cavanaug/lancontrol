package trendnetrest

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestMatchedStockLayer2Reads(t *testing.T) {
	for _, model := range draftFixtureModels {
		if model.protocol == "" {
			continue
		}
		t.Run(model.model, func(t *testing.T) {
			overrides := model.overrides(t)
			last := strconv.Itoa(model.total)
			var lags, timeouts, rstp, loops, storm, qos []map[string]any
			for port := model.total; port > 0; port-- {
				timeouts = append(timeouts, map[string]any{"portNo": port, "timeout": "long"})
				rstp = append(rstp, rstpFixturePort(strconv.Itoa(port)))
				loops = append(loops, map[string]any{"portNo": port, "portStatus": "Normal"})
				storm = append(storm, map[string]any{"portNo": port, "broadcast": 0, "unknownMulticast": 16, "unknownUnicast": 0})
				qos = append(qos, map[string]any{"portID": port, "cosValue": 0, "trustEnable": false})
			}
			for id := 8; id > 0; id-- {
				rstp = append(rstp, rstpFixturePort(fmt.Sprintf("t%d", id)))
				row := map[string]any{"lagID": id, "mode": 0, "memberPorts": "", "activePorts": ""}
				if id == 8 {
					row["mode"], row["memberPorts"], row["activePorts"] = 2, fmt.Sprintf("%d-%d", model.total-1, model.total), last
				}
				lags = append(lags, row)
			}
			conn := connectStockReadFixture(t, model, overrides, map[string]map[string]any{
				"/api/lag": map[string]any{"lagConfs": map[string]any{
					"systemPriority": 32768, "loadBalanceAlgorithm": "src-dest-mac",
					"portTrunkings": lags, "portTimeout": timeouts,
				}},
				"/api/system/settings/jumboframe": map[string]any{"jumboFrameConfs": map[string]any{"frameSize": 9216}},
				"/api/lldp": map[string]any{"lldpGlobalConfs": map[string]any{
					"enable": true, "transmitInterval": 30, "holdtime": 4, "reinitDelay": 2, "transmitDelay": 2,
				}},
				"/api/lldp/local": map[string]any{"lldpLocalInfo": map[string]any{"chassisID": "02:00:00:00:00:25", "sysName": "fixture"}},
				"/api/stp": map[string]any{"stpConfs": map[string]any{
					"enable": true, "protocol": "rstp",
					"globalStpSettings": map[string]any{"priority": 32768, "forwardDelay": 15, "maximumAge": 20, "helloTime": 2, "txHoldCount": 6},
					"rootBridge":        map[string]any{"rootAddr": "02:00:00:00:00:10", "priority": 24576, "portNo": model.total, "cost": 20000},
				}},
				"/api/stp/rstp":                  map[string]any{"rstpPortConfs": rstp},
				"/api/lbd":                       map[string]any{"lbdConfs": map[string]any{"enable": true, "status": loops}},
				"/api/ports/stormcontrol":        map[string]any{"stormCtrlConfs": storm},
				"/api/system/settings/qos/ports": map[string]any{"qosPortConfs": qos},
			})

			if conn.LAG == nil || conn.LAGConfigRead == nil || conn.JumboFrames == nil || conn.LLDPRead == nil || conn.LLDPLocal == nil ||
				conn.RSTPConfigRead == nil || conn.RSTPPortRead == nil || conn.LoopConfigRead == nil || conn.LoopPortsRead == nil ||
				conn.StormControlRead == nil || conn.PortQoSRead == nil || conn.ManagementUplink == nil {
				t.Fatal("missing an evidenced stock read")
			}
			groups, err := conn.LAG.LinkAggregation(t.Context())
			if err != nil || len(groups) != 1 || groups[0].ID != "t8" || groups[0].ChannelGroup != 8 ||
				groups[0].LACPRole != switches.LACPRoleActive || !reflect.DeepEqual(groups[0].ActiveMembers, []string{last}) {
				t.Fatalf("LAG inventory %v, error %v", groups, err)
			}
			inventory, err := conn.Inventory.Inventory(t.Context())
			if err != nil || len(inventory.LAGs) != 1 || !reflect.DeepEqual(inventory.LAGs[0], switches.AggregateFromLAG(groups[0])) {
				t.Fatalf("aggregate inventory %v, error %v", inventory.LAGs, err)
			}
			if config, err := conn.LAGConfigRead.LinkAggregationConfig(t.Context()); err != nil || len(config.Slots) != 8 ||
				len(config.PortLACP) != model.total || config.PortLACP[model.total-1].Port != last {
				t.Fatalf("LAG configuration %v, error %v", config, err)
			}
			if config, err := conn.JumboFrames.JumboFrames(t.Context()); err != nil || config.FrameSizeBytes != 9216 {
				t.Fatalf("jumbo frames %v, error %v", config, err)
			}
			if config, err := conn.LLDPRead.LLDPConfig(t.Context()); err != nil || config.AdvertisementIntervalSeconds != 30 {
				t.Fatalf("LLDP configuration %v, error %v", config, err)
			}
			if local, err := conn.LLDPLocal.LLDPLocal(t.Context()); err != nil || local.SystemName != "fixture" {
				t.Fatalf("local LLDP %v, error %v", local, err)
			}
			if ports, err := conn.RSTPPortRead.RSTPPorts(t.Context()); err != nil || len(ports) != model.total+8 || ports[model.total-1].Port != last {
				t.Fatalf("RSTP ports %v, error %v", ports, err)
			}
			if state, err := conn.STP.SpanningTree(t.Context()); err != nil || state.Version != "rstp" ||
				state.RootBridgeID != "6000.020000000010" || state.RootPort != last || state.RootPathCost == nil || *state.RootPathCost != 20000 {
				t.Fatalf("operational spanning tree %v, error %v", state, err)
			}
			if config, err := conn.LoopConfigRead.LoopDetectionConfig(t.Context()); err != nil || !config.Enabled {
				t.Fatalf("loop configuration %v, error %v", config, err)
			}
			if ports, err := conn.LoopPortsRead.LoopDetectionPorts(t.Context()); err != nil || len(ports) != model.total || ports[model.total-1].Status != "Normal" {
				t.Fatalf("loop ports %v, error %v", ports, err)
			}
			if rows, err := conn.StormControlRead.StormControl(t.Context()); err != nil || len(rows) != model.total || rows[model.total-1].UnknownMulticastKbps != 16 {
				t.Fatalf("storm control %v, error %v", rows, err)
			}
			if rows, err := conn.PortQoSRead.PortQoS(t.Context()); err != nil || len(rows) != model.total || rows[model.total-1].Trust {
				t.Fatalf("port QoS %v, error %v", rows, err)
			}
			if port, err := conn.ManagementUplink.ManagementUplink(t.Context()); err != nil || port != "1" {
				t.Fatalf("management uplink %q, error %v", port, err)
			}
			if conn.LoopConfigWrite == nil {
				t.Fatal("exact stock loop form did not qualify a writer")
			}
			if model.model != "TPE-3102WS" && (conn.LAGConfigWrite != nil || conn.RSTPConfigWrite != nil ||
				conn.StormControlWrite != nil || conn.PortQoSWrite != nil) {
				t.Fatal("additional reads broadened existing write qualification")
			}
		})
	}
}

func TestStockSiblingLLDPWritesUseMatchedFormAndReadback(t *testing.T) {
	for _, model := range draftFixtureModels {
		if model.protocol != "v3.01.326" && model.protocol != "v3.01.372" {
			continue
		}
		t.Run(model.model, func(t *testing.T) {
			conn, fixture := newFirmwareFixtureFor(t, profileForFixture(t, model), model.overrides(t), "4")
			if conn.LLDPWrite == nil {
				t.Fatal("missing LLDP writer for matched stock form")
			}
			interval := 40
			req := switches.Mutation{Resource: "lldp", Action: "update", LLDP: &switches.LLDPIntent{
				AdvertisementIntervalSeconds: &interval,
			}}
			want := switches.LLDPConfig{Enabled: true, AdvertisementIntervalSeconds: 40, HoldMultiplier: 4, ReinitDelaySeconds: 2, TransmitDelaySeconds: 2}
			for i, apply := range []bool{false, true} {
				result, err := conn.LLDPWrite.Mutate(t.Context(), req, apply)
				if err != nil || !result.Changed || result.After != want || fixture.count() != i {
					t.Fatalf("apply=%t: LLDP result=%+v, error=%v, writes=%d", apply, result, err, fixture.count())
				}
			}
			if got, err := conn.LLDPRead.LLDPConfig(t.Context()); err != nil || got != want {
				t.Fatalf("running LLDP = %+v, %v", got, err)
			}
		})
	}
}

func rstpFixturePort(id string) map[string]any {
	return map[string]any{
		"portID": id, "enable": true, "priority": 128, "pathCost": 20000,
		"edgePortConf": "No", "edgePortOper": "No", "p2PMacConf": "Auto", "p2PMacOper": "Yes",
		"portRole": "Designated", "portState": "Forwarding",
	}
}

func TestStockRSTPPortConfigWhileMSTPSelected(t *testing.T) {
	portIDs := []string{"1", "2", "3", "4", "5", "6", "7", "8", "9", "10", "t1", "t2", "t3", "t4", "t5", "t6", "t7", "t8"}
	ports := make([]map[string]any, 0, len(portIDs))
	for _, id := range portIDs {
		port := rstpFixturePort(id)
		delete(port, "enable")
		ports = append(ports, port)
	}
	for _, modelName := range []string{"TEG-3102WS", "TPE-3102WS"} {
		t.Run(modelName, func(t *testing.T) {
			model := draftFixtureModel{modelName, "v1.0R", "v1.00.16", 8, 10, "v3.01.347"}
			conn := connectStockReadFixture(t, model, model.overrides(t), map[string]map[string]any{
				"/api/stp": {"stpConfs": map[string]any{
					"enable": false, "protocol": "mstp",
					"globalStpSettings": map[string]any{"priority": 32768, "forwardDelay": 15, "maximumAge": 20, "helloTime": 2, "txHoldCount": 6},
				}},
				"/api/stp/rstp": {"rstpPortConfs": ports},
			})
			if conn.RSTPPortRead == nil {
				t.Fatal("missing configured RSTP port reader")
			}
			rows, err := conn.RSTPPortRead.RSTPPorts(t.Context())
			if modelName == "TPE-3102WS" {
				if !errors.Is(err, switches.ErrUnsupported) {
					t.Fatalf("unqualified sibling returned RSTP port configuration: %v", err)
				}
				return
			}
			if err != nil || len(rows) != len(portIDs) {
				t.Fatalf("configured RSTP ports with MSTP selected: got %d rows, error %v", len(rows), err)
			}
			for i, row := range rows {
				want := switches.RSTPPortConfig{
					Port: portIDs[i], Priority: 128, PathCost: 20000, PointToPoint: switches.RSTPPointToPointAuto,
				}
				if row != want {
					t.Errorf("RSTP port %s: got %+v, want %+v", want.Port, row, want)
				}
			}
		})
	}
}

func TestStock7124BPDUPassthrough(t *testing.T) {
	model := draftFixtureModels[6]
	for _, missing := range []bool{false, true} {
		t.Run(fmt.Sprint("missing=", missing), func(t *testing.T) {
			overrides := model.overrides(t)
			overrides["/api/ports"] = portReplyWithCount(t, model.total, func(rows []map[string]any) []map[string]any {
				for _, row := range rows {
					id := row["portID"].(string)
					if id[0] != 't' && !(missing && id == "12") {
						row["bpduForward"] = id == "12"
					}
				}
				return rows
			})
			conn := connectStockReadFixture(t, model, overrides, nil)
			if conn.BPDUPassthroughRead == nil || conn.BPDUPassthroughWrite != nil {
				t.Fatal("stock 7124WS must expose only BPDU passthrough reads")
			}
			ports, err := conn.BPDUPassthroughRead.BPDUPassthrough(t.Context())
			if missing {
				if err == nil || ports != nil {
					t.Fatalf("missing physical-port value returned %v, error %v", ports, err)
				}
				return
			}
			if err != nil || len(ports) != 12 || ports[0] != (switches.BPDUPassthroughPort{Port: "1"}) ||
				ports[11] != (switches.BPDUPassthroughPort{Port: "12", Enabled: true}) {
				t.Fatalf("BPDU passthrough ports %v, error %v", ports, err)
			}
		})
	}
}

func TestStock3524PoEReadsQualifiedHardware(t *testing.T) {
	for _, tc := range []struct {
		model  draftFixtureModel
		budget int
	}{
		{draftFixtureModels[0], 0},
		{draftFixtureModels[1], 410},
		{draftFixtureModels[2], 740},
	} {
		t.Run(tc.model.model, func(t *testing.T) {
			overrides := tc.model.overrides(t)
			var rows []map[string]any
			for port := 48; port > 0; port-- {
				rows = append(rows, map[string]any{
					"portNo": port, "enable": false, "portadminenable": true, "powerLimitType": "manual",
					"userDefinedLimit": 24, "priority": "0", "scheduleProfileName": "fixture", "status": "Searching", "powerDraw": "0.0",
				})
			}
			overrides["/api/system/status"] = strings.Replace(overrides["/api/system/status"],
				`"firmwareVersion":`, fmt.Sprintf(`"budgetUtil":%d,"firmwareVersion":`, tc.budget), 1)
			conn := connectStockReadFixture(t, tc.model, overrides, map[string]map[string]any{
				"/api/system/boardinfo": map[string]any{"boardInfo": map[string]any{
					"maxFrontPortNo": 52, "maxSfpPortNo": 4, "maxPoePortNo": 48, "maxPoeAtPortNo": 48,
					"maxPoeBtPortNo": 0, "poeType": "BCM5912x_UART", "maxPoeBudget": tc.budget,
				}},
				"/api/ports/poe/advanced": map[string]any{"portPoeConfs": rows},
			})
			if tc.budget == 0 {
				if conn.PoERead != nil || conn.PoEWrite != nil {
					t.Fatal("non-PoE model exposes power services")
				}
				return
			}
			if conn.PoERead == nil || conn.PoEWrite != nil {
				t.Fatal("stock 3524 PoE board must expose only PoE reads")
			}
			ports, err := conn.PoERead.PoE(t.Context())
			if err != nil || len(ports) != 48 || ports[47].Port != "48" || !ports[47].Enabled ||
				ports[47].OperationalEnabled || ports[47].PowerLimitWatts != 24 {
				t.Fatalf("PoE ports %v, error %v", ports, err)
			}
			for _, port := range ports {
				if port.Standard != switches.PoE8023at {
					t.Errorf("PoE port %s standard = %q, want 802.3at", port.Port, port.Standard)
				}
			}
		})
	}
}

func TestStockSiblingAdvancedReads(t *testing.T) {
	for _, model := range draftFixtureModels {
		if model.protocol != "v3.01.326" && model.protocol != "v3.01.372" {
			continue
		}
		t.Run(model.model, func(t *testing.T) {
			var ports, trusts []map[string]any
			for i := model.total; i > 0; i-- {
				ports = append(ports, map[string]any{"portID": i, "fastLeave": i == model.total})
				trusts = append(trusts, map[string]any{"portID": strconv.Itoa(i), "State": "untrusted"})
			}
			for i := range 8 {
				trusts = append(trusts, map[string]any{"portID": fmt.Sprintf("t%d", i+1), "State": "trusted"})
			}
			last := strconv.Itoa(model.total)
			igmp := map[string]any{"mode": "IP", "port": ports, "vlan": []map[string]any{{
				"vlanID": 1, "groupList": []map[string]any{{"groupIpAddr": "239.0.0.4", "groupMember": last}},
			}}}
			mld := map[string]any{"mode": "IP", "port": ports, "vlan": []map[string]any{{
				"vlanID": 1, "groupList": []map[string]any{{"groupIPAddr": "ff02::4", "groupMember": last}},
			}}}
			replies := map[string]map[string]any{
				"/api/igmp": {"igmpConfs": igmp},
				"/api/mld":  {"mldConfs": mld},
				"/api/system/settings/qos": {"qosConfs": map[string]any{
					"enable": true, "scheduleMethod": "Strict Priority", "trustMode": "802.1p-DSCP",
				}},
				"/api/stp": {"stpConfs": map[string]any{
					"enable": true, "protocol": "mstp",
					"globalStpSettings": map[string]any{"configurationName": "fixture", "configurationRev": 12},
				}},
				"/api/stp/mst": {"mstpConfs": map[string]any{
					"mstInstance": []map[string]any{{"mstID": 1, "vlanList": "50", "priority": 32768}},
					"mstPort": []map[string]any{{
						"mstID": 1, "portID": last, "priority": 128, "interPathCostConf": 20000, "enable": true,
					}},
				}},
				"/api/system/boardinfo": {"boardInfo": map[string]any{
					"maxFrontPortNo": model.total, "maxSfpPortNo": model.total - model.copper, "maxMirrorSessionNo": 1,
				}},
				"/api/mirroring": {"mirrorConfs": []map[string]any{{
					"id": 1, "sessionState": true, "destPort": model.total, "ingressState": false, "srcRxPorts": "1", "srcTxPorts": "2",
				}}},
				"/api/system/settings/dhcpsnp": {"dhcpsnpConfs": map[string]any{
					"enable": true, "macVerify": true, "vlan": []map[string]any{{"vlanID": 1, "enable": true}},
				}},
				"/api/system/settings/dhcpsnp/trustports": {"portStatus": trusts},
			}
			if model.protocol == "v3.01.372" {
				replies["/api/system/settings/dhcpsnp/staticBindList"] = map[string]any{"dhcpbindingList": []map[string]any{
					{"vlanID": 1, "portId": model.total, "macAddr": "02:00:00:00:00:20", "ipAddr": "192.0.2.20", "bindingType": "DHCP", "leaseTime": "169125"},
					{"vlanID": 1, "portId": 2, "macAddr": "02:00:00:00:00:21", "ipAddr": "192.0.2.21", "bindingType": "STATIC", "leaseTime": "infinite"},
				}}
			} else {
				replies["/api/system/settings/dhcpsnp/bindingList"] = map[string]any{"dhcpsnpBindingList": []map[string]any{
					{"vlanID": 1, "portNo": model.total, "macAddr": "02:00:00:00:00:20", "ipAddr": "192.0.2.20"},
				}}
			}
			conn := connectStockReadFixture(t, model, model.overrides(t), replies)
			if conn.MSTPRead == nil || conn.QoSGlobalRead == nil || conn.MirroringRead == nil || conn.MirroringWrite == nil ||
				conn.IGMPGroupsRead == nil || conn.MLDGroupsRead == nil || conn.IGMPFastLeaveRead == nil || conn.MLDFastLeaveRead == nil ||
				conn.DHCPConfigRead == nil || conn.DHCPBindingsRead == nil {
				t.Fatal("missing qualified stock advanced capabilities")
			}
			if state, err := conn.MSTPRead.MSTP(t.Context()); err != nil || state.Region == nil || state.Region.Revision != 12 || len(state.Instances) != 1 {
				t.Fatalf("MSTP = %#v, %v", state, err)
			}
			if state, err := conn.QoSGlobalRead.QoSGlobal(t.Context()); err != nil || !state.Enabled || state.WRRWeights == nil || len(state.WRRWeights) != 0 {
				t.Fatalf("global QoS = %#v, %v", state, err)
			}
			if sessions, err := conn.MirroringRead.PortMirroring(t.Context()); err != nil || len(sessions) != 1 ||
				sessions[0].DestinationPort != last || !reflect.DeepEqual(sessions[0].TXSourcePorts, []string{"2"}) {
				t.Fatalf("mirroring = %#v, %v", sessions, err)
			}
			if groups, err := conn.IGMPGroupsRead.IGMPGroups(t.Context()); err != nil || len(groups) != 1 || groups[0].Port != last || groups[0].Address != "239.0.0.4" {
				t.Fatalf("IGMP groups = %#v, %v", groups, err)
			}
			if groups, err := conn.MLDGroupsRead.MLDGroups(t.Context()); err != nil || len(groups) != 1 || groups[0].Port != last || groups[0].Address != "ff02::4" {
				t.Fatalf("MLD groups = %#v, %v", groups, err)
			}
			if rows, err := conn.IGMPFastLeaveRead.IGMPFastLeave(t.Context()); err != nil || len(rows) != model.total || !rows[model.total-1].Enabled {
				t.Fatalf("IGMP fast leave = %#v, %v", rows, err)
			}
			if rows, err := conn.MLDFastLeaveRead.MLDFastLeave(t.Context()); err != nil || len(rows) != model.total || !rows[model.total-1].Enabled {
				t.Fatalf("MLD fast leave = %#v, %v", rows, err)
			}
			if cfg, err := conn.DHCPConfigRead.DHCPSnoopingConfig(t.Context()); err != nil || !cfg.Global.MACVerify || len(cfg.Ports) != model.total+8 || !cfg.Ports[model.total].Trusted {
				t.Fatalf("DHCP snooping = %#v, %v", cfg, err)
			}
			if rows, err := conn.DHCPBindingsRead.DHCPSnoopingBindings(t.Context()); err != nil || len(rows) != 1 || rows[0].Port != last || rows[0].IP != "192.0.2.20" {
				t.Fatalf("DHCP learned bindings = %#v, %v", rows, err)
			}
			if conn.MSTPRegionWrite != nil || conn.MSTPInstanceWrite != nil || conn.QoSGlobalWrite != nil ||
				conn.IGMPFastLeaveWrite != nil || conn.MLDFastLeaveWrite != nil || conn.DHCPConfigWrite != nil {
				t.Fatal("additional reads broadened advanced write qualification")
			}
		})
	}
}

func TestStockSiblingMulticastConfigDoesNotGuessVLANVersion(t *testing.T) {
	for _, model := range []draftFixtureModel{draftFixtureModels[0], draftFixtureModels[6]} {
		t.Run(model.model, func(t *testing.T) {
			conn := connectStockReadFixture(t, model, model.overrides(t), map[string]map[string]any{
				"/api/igmp": {"igmpConfs": map[string]any{
					"enable": true, "mode": "MAC", "reportSuppression": 5,
					"vlan": []map[string]any{{"vlanID": 1, "enable": true, "querierVer": 3}},
				}},
				"/api/mld": {"mldConfs": map[string]any{
					"enable": false, "mode": "IP", "reportSuppression": 0,
					"vlan": []map[string]any{{"vlanID": 1, "enable": false, "versionID": 2}},
				}},
			})
			if conn.IGMPConfigRead == nil || conn.MLDConfigRead == nil || conn.IGMPConfigWrite != nil || conn.MLDConfigWrite != nil {
				t.Fatal("multicast configuration read gates do not match stock support")
			}
			got, err := conn.IGMPConfigRead.IGMPConfig(t.Context())
			if err != nil || !got.Global.Enabled || got.Global.Mode != "mac" || !got.VLANsUnavailable || got.VLANs == nil || len(got.VLANs) != 0 {
				t.Fatalf("IGMP configuration missing a native VLAN version: %+v, %v", got, err)
			}
			got, err = conn.MLDConfigRead.MLDConfig(t.Context())
			want := []switches.MulticastSnoopingVLAN{{ID: 1, Enabled: false, Version: 2}}
			if err != nil || got.VLANsUnavailable || !reflect.DeepEqual(got.VLANs, want) {
				t.Fatalf("MLD configuration with native VLAN version: %+v, %v", got, err)
			}
		})
	}
}

func connectStockReadFixture(t *testing.T, model draftFixtureModel, overrides map[string]string, replies map[string]map[string]any) *switches.Connection {
	t.Helper()
	p := withFixtureWriteDigest(profileForFixture(t, model))
	overrides["/"] = loginPage + fmt.Sprintf(`<script src="%s"></script>`, p.writeBundle.path)
	target, _ := newFixture(t, overrides, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == p.writeBundle.path {
			_, _ = w.Write([]byte(fixtureBundle))
			return true
		}
		reply, ok := replies[r.URL.Path]
		if !ok {
			return false
		}
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer fixture-token" {
			t.Errorf("stock read %s did not use an authenticated GET", r.URL.Path)
		}
		response := make(map[string]any, len(reply)+1)
		response["errCode"] = 0
		for name, value := range reply {
			response[name] = value
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"restful_res": response}); err != nil {
			t.Error(err)
		}
		return true
	})
	conn, err := connect(t.Context(), target, true, credentials(t), []profile{p})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	return conn
}
