package trendnetrpc_test

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switchclient"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestRPC3182SharedUIReadsUseItsOwnLayout(t *testing.T) {
	f := newRSTPFixture(t)
	f.model, f.objectID = "TEG-3182WS", "1.3.6.1.4.1.28866.2.56"
	f.ports, f.copper, f.vlanBitmap = 18, 16, "ff:ff:c0:00:00:00:00:00"
	f.fdbChunk, f.fdbMode = "f5184ee2", "1"
	f.fdbPage = func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Query().Get("From") != "1" || r.URL.Query().Get("To") != "40" {
			http.Error(w, "unsupported FDB request", http.StatusBadRequest)
			return
		}
		fmt.Fprint(w, `{"error":{"code":0},"result":[{"Count":'1',"FdbId":'7',"FdbMacAddr":'02:00:00:00:00:01',"FdbPort":'19',"FdbStatus":'3'}]}`)
	}
	conn := f.open(t, false)
	if !conn.Draft || conn.MAC == nil || conn.RSTPConfigRead == nil || conn.RSTPConfigWrite != nil || conn.BPDUPassthroughWrite != nil || conn.Status == nil {
		t.Fatalf("incorrect 3182 services: %+v, draft=%t", conn.Services, conn.Draft)
	}
	entries, err := conn.MAC.MACTable(t.Context())
	if err != nil || len(entries) != 1 || entries[0].Port != "po1" || entries[0].VLAN != 7 {
		t.Fatalf("3182 FDB = %+v, %v", entries, err)
	}
	ports, err := conn.Status.PortStatus(t.Context())
	if err != nil || len(ports) != 18 || ports[17].Port != "18" || ports[17].LinkUp == nil || *ports[17].LinkUp {
		t.Fatalf("3182 status = %+v, %v", ports, err)
	}
	f.assertWrites(t, 0)
}

func TestRPCDHCPBindingsReportLearnedIPv4(t *testing.T) {
	f := newRSTPFixture(t)
	f.extraManifest = `,"chunk-c1d0d938":"aa73532c"`
	f.readOverrides["dhcpSnpDbBindingEntry"] = []map[string]string{
		{"Count": "4", "dhcpSnpDbType": "3", "dhcpSnpDbRowStatus": "1", "dhcpSnpDbVlanId": "42",
			"dhcpSnpDbIPAddr": "C0:00:02:19", "dhcpSnpDbMacAddr": "02:00:00:00:00:01", "dhcpSnpDbPort": "29"},
		{"dhcpSnpDbType": "2", "dhcpSnpDbRowStatus": "1", "dhcpSnpDbVlanId": "42",
			"dhcpSnpDbIPAddr": "C0:00:02:1A", "dhcpSnpDbMacAddr": "02:00:00:00:00:04", "dhcpSnpDbPort": "2"},
		{"dhcpSnpDbType": "1", "dhcpSnpDbRowStatus": "1", "dhcpSnpDbVlanId": "42",
			"dhcpSnpDbIPAddr": "C0:00:02:21", "dhcpSnpDbMacAddr": "02:00:00:00:00:02", "dhcpSnpDbPort": "3"},
		{"dhcpSnpDbType": "3", "dhcpSnpDbRowStatus": "1", "dhcpSnpDbVlanId": "42",
			"dhcpSnpDbIPAddr": "20:01:0d:b8:00:00:00:00:00:00:00:00:00:00:00:12", "dhcpSnpDbMacAddr": "02:00:00:00:00:03", "dhcpSnpDbPort": "4"},
	}
	conn := f.open(t, true)
	if conn.DHCPBindingsRead == nil || conn.DHCPConfigWrite != nil {
		t.Fatal("incorrect DHCP binding capabilities")
	}
	got, err := conn.DHCPBindingsRead.DHCPSnoopingBindings(t.Context())
	want := []switches.DHCPSnoopingBinding{{VLAN: 42, Port: "po1", MAC: "02:00:00:00:00:01", IP: "192.0.2.25"}}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("DHCP bindings = %+v, %v; want %+v", got, err, want)
	}
	f.mu.Lock()
	f.readOverrides["dhcpSnpDbBindingEntry"].([]map[string]string)[0]["dhcpSnpDbIPAddr"] = "C0:ZZ:02:19"
	f.mu.Unlock()
	if rows, err := conn.DHCPBindingsRead.DHCPSnoopingBindings(t.Context()); err == nil || rows != nil {
		t.Fatal("malformed learned binding was accepted")
	}
}

func TestRPCMSTPReadsRegionAndFourNativeBitmapSegments(t *testing.T) {
	f := newRSTPFixture(t)
	f.extraManifest = `,"chunk-2d0c7e65":"f9d03d89"`
	f.config["stpVersion"] = "3"
	f.readOverrides["mstConfiguration"] = map[string]string{"mstiConfigurationName": "fixture region", "mstiRevisionLevel": "9"}
	rows := []map[string]string{
		{"mstVlanInstanceIndex": "3", "mstMstiBridgePriority": "28672",
			"mstInstanceVlanMapped": "80" + strings.Repeat(":00", 127), "mstInstanceVlanMapped2k": "01" + strings.Repeat(":00", 127),
			"mstInstanceVlanMapped3k": "40" + strings.Repeat(":00", 127), "mstInstanceVlanMapped4k": "00" + strings.Repeat(":00", 127)},
	}
	f.readOverrides["mstVlanMstiMappingEntry"] = rows
	conn := f.open(t, true)
	if conn.MSTPRead == nil || conn.MSTPRegionWrite != nil || conn.MSTPInstanceWrite != nil {
		t.Fatal("unexpected MSTP bindings")
	}
	got, err := conn.MSTPRead.MSTP(t.Context())
	if err != nil || got.Enabled || got.Protocol != "mstp" || got.Region == nil ||
		*got.Region != (switches.MSTPRegion{Name: "fixture region", Revision: 9}) ||
		len(got.Instances) != 1 || got.Instances[0].ID != 3 || got.Instances[0].Priority != 28672 ||
		!slices.Equal(got.Instances[0].VLANs, []int{1, 1032, 2050}) {
		t.Fatalf("MSTP native region and instances = %+v, %v", got, err)
	}
	f.mu.Lock()
	rows[0]["mstInstanceVlanMapped4k"] = "00"
	f.mu.Unlock()
	if _, err := conn.MSTPRead.MSTP(t.Context()); err == nil {
		t.Fatal("incomplete final MSTI bitmap segment was accepted")
	}
}

func TestRPCMulticastGroupsFollowNativePages(t *testing.T) {
	f := newRSTPFixture(t)
	f.extraManifest = `,"chunk-2d229457":"5ca63897","chunk-2d0e2ca3":"594e403c"`
	f.readOverrides["igsSystem"] = map[string]string{"igsStatus": "1"}
	f.readOverrides["mldVlanMcastMacFwdEntry"] = map[string]string{"Count": "0"}
	var badPage bool
	f.readPage = func(template string, first, last int) any {
		if template != "igsVlanMcastMacFwdEntry" {
			return nil
		}
		if first == 1 && last == 20 {
			rows := make([]map[string]string, 20)
			for i := range rows {
				rows[i] = map[string]string{"Count": "21", "vlanMcastMacFwdVlanId": "42",
					"vlanMcastMacFwdGroupAddress": fmt.Sprintf("239.0.0.%d", i+1), "vlanMcastMacFwdPortList": "80:00:00:00:00:00:00:00"}
			}
			return rows
		}
		if first == 21 && last == 40 {
			id := "42"
			if badPage {
				id = "0"
			}
			return []map[string]string{{"Count": "21", "vlanMcastMacFwdVlanId": id,
				"vlanMcastMacFwdGroupAddress": "01:00:5e:01:02:03", "vlanMcastMacFwdPortList": "82:00:00:00:00:00:00:00"}}
		}
		return nil
	}
	conn := f.open(t, true)
	if conn.IGMPGroupsRead == nil || conn.MLDGroupsRead == nil {
		t.Fatal("matched multicast pages did not bind the group readers")
	}
	groups, err := conn.IGMPGroupsRead.IGMPGroups(t.Context())
	if err != nil || len(groups) != 22 || groups[21] != (switches.MulticastGroup{VLAN: 42, Address: "01:00:5e:01:02:03", Port: "7"}) {
		t.Fatalf("paged groups = %+v, %v", groups, err)
	}
	status, err := conn.IGMP.IGMPSnooping(t.Context())
	if err != nil || !status.Enabled || status.GroupsUnavailable || !slices.Equal(status.Groups, groups) {
		t.Fatalf("IGMP diagnostics = %+v, %v", status, err)
	}
	mld, err := conn.MLDGroupsRead.MLDGroups(t.Context())
	if err != nil || mld == nil || len(mld) != 0 {
		t.Fatalf("empty MLD groups = %+v, %v", mld, err)
	}
	f.mu.Lock()
	badPage = true
	f.mu.Unlock()
	if rows, err := conn.IGMPGroupsRead.IGMPGroups(t.Context()); err == nil || rows != nil {
		t.Fatal("invalid second page returned a partial group table")
	}
	f.assertWrites(t, 0)
}

func TestRPCFrameAdmissionWritePreservesPVIDAndIngress(t *testing.T) {
	for _, effect := range []string{"apply", "unmatched chunk", "verified only", "missing ingress", "stale", "lost update"} {
		t.Run(effect, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			f := newRSTPFixture(t)
			if effect != "unmatched chunk" {
				f.extraManifest = `,"chunk-2d0cc674":"5446a042"`
			}
			f.admission, f.ingress = "1", "2"
			if effect == "missing ingress" {
				f.ingress = ""
			}
			f.applyLayer2 = func(fields map[string]string) bool {
				if fields["FuncName"] != "TaggedVLAN_PVID" {
					return false
				}
				if effect != "lost update" {
					f.portAdmission[7] = fields["dot1qPortAcceptableFrameTypes"]
				}
				return true
			}
			conn := f.open(t, effect == "verified only")
			admission := "tagged-only"
			intent := &switches.InterfaceIntent{Port: "7", Admission: &admission}
			if effect == "stale" {
				intent.Expected = &switches.PortVLAN{Port: "7", PVID: 1, Admission: "untagged-only"}
			}
			request := switches.Mutation{Resource: "interface", Action: "update", Interface: intent}
			var failure error
			switch effect {
			case "unmatched chunk", "verified only":
				failure = switches.ErrUnsupported
			case "missing ingress", "stale":
				failure = switches.ErrConflict
			}
			preview, err := conn.InterfaceWrite.Mutate(t.Context(), request, false)
			f.assertWrites(t, 0)
			if failure != nil {
				if !errors.Is(err, failure) {
					t.Fatalf("preview = %+v, %v; want %v", preview, err, failure)
				}
				if _, err := conn.InterfaceWrite.Mutate(t.Context(), request, true); !errors.Is(err, failure) {
					t.Fatalf("apply error = %v; want %v", err, failure)
				}
				f.assertWrites(t, 0)
				return
			}
			if err != nil || !preview.Changed {
				t.Fatalf("preview = %+v, %v", preview, err)
			}
			result, err := conn.InterfaceWrite.Mutate(t.Context(), request, true)
			writes := f.assertWrites(t, 1)
			want := map[string]string{
				"FuncName": "TaggedVLAN_PVID", "dot1qPortIndex": "7", "dot1qPvid": "1",
				"dot1qPortAcceptableFrameTypes": "2", "dot1qPortIngressFiltering": "2",
			}
			if !maps.Equal(writes[0], want) {
				t.Fatalf("unexpected native payload: %v", writes[0])
			}
			if effect == "lost update" {
				if !errors.Is(err, switches.ErrApplyUncertain) {
					t.Fatalf("unchanged native row = %+v, %v", result, err)
				}
				return
			}
			if err != nil || !result.Changed || result.After.(switches.Interface).Admission != "tagged-only" {
				t.Fatalf("apply = %+v, %v", result, err)
			}
		})
	}
}

func TestRPCFrameAdmissionChecksUntaggedPVIDMembership(t *testing.T) {
	for _, tc := range []struct {
		name, current, admission, nativeCode string
		member, conflict                     bool
	}{
		{name: "all with membership", current: "2", admission: "all", nativeCode: "1", member: true},
		{name: "all without membership", current: "2", admission: "all", conflict: true},
		{name: "untagged-only with membership", current: "2", admission: "untagged-only", nativeCode: "3", member: true},
		{name: "untagged-only without membership", current: "2", admission: "untagged-only", conflict: true},
		{name: "tagged-only without membership", current: "1", admission: "tagged-only", nativeCode: "2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			f := newRSTPFixture(t)
			f.extraManifest = `,"chunk-2d0cc674":"5446a042"`
			f.admission, f.ingress = tc.current, "2"
			if !tc.member {
				// Port 7 is tagged in VLAN 1; its current PVID is still 1.
				f.readOverrides["dot1qVlanStaticEntry"] = []map[string]string{{
					"Count": "1", "dot1qVlanStaticVlanId": "1", "dot1qVlanStaticName": "DefaultVLAN",
					"dot1qVlanStaticEgressPorts": "ff:ff:ff:f0:00:00:00:00", "dot1qVlanStaticUntaggedPorts": "fd:ff:ff:f0:00:00:00:00",
				}}
			}
			f.applyLayer2 = func(fields map[string]string) bool {
				if fields["FuncName"] != "TaggedVLAN_PVID" {
					return false
				}
				f.portAdmission[7] = fields["dot1qPortAcceptableFrameTypes"]
				return true
			}
			conn := f.open(t, false)
			request := switches.Mutation{
				Resource: "interface", Action: "update",
				Interface: &switches.InterfaceIntent{Port: "7", Admission: &tc.admission},
			}
			preview, err := conn.InterfaceWrite.Mutate(t.Context(), request, false)
			f.assertWrites(t, 0)
			if tc.conflict {
				if !errors.Is(err, switches.ErrConflict) {
					t.Errorf("preview = %+v, %v; want conflict", preview, err)
				}
				if _, err := conn.InterfaceWrite.Mutate(t.Context(), request, true); !errors.Is(err, switches.ErrConflict) {
					t.Errorf("apply error = %v; want conflict", err)
				}
				f.assertWrites(t, 0)
				return
			}
			if err != nil || !preview.Changed {
				t.Fatalf("preview = %+v, %v", preview, err)
			}
			result, err := conn.InterfaceWrite.Mutate(t.Context(), request, true)
			if err != nil || !result.Changed || result.After.(switches.Interface).Admission != tc.admission {
				t.Fatalf("apply = %+v, %v", result, err)
			}
			writes := f.assertWrites(t, 1)
			if writes[0]["dot1qPortAcceptableFrameTypes"] != tc.nativeCode || writes[0]["dot1qPvid"] != "1" {
				t.Fatalf("unexpected native payload: %v", writes[0])
			}
		})
	}
}

func TestRPCGuardedGlobalLoopWrite(t *testing.T) {
	for _, effect := range []string{
		"enable", "disable", "enable zero", "disable zero", "invalid timer", "live link", "live link excluded", "stale", "unchanged", "changed timer", "verified only", "3182WS shared stock",
	} {
		t.Run(effect, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			f := newRSTPFixture(t)
			f.extraManifest = `,"chunk-2d23773d":"4c4469e0"`
			if effect == "3182WS shared stock" {
				f.model, f.objectID, f.ports, f.copper = "TEG-3182WS", "1.3.6.1.4.1.28866.2.56", 18, 16
				f.vlanBitmap = "ff:ff:c0:00:00:00:00:00"
			}
			if effect == "live link" || effect == "live link excluded" {
				f.link = "1"
			}
			enable := effect != "disable" && effect != "disable zero"
			recovery := "90"
			switch effect {
			case "enable zero", "disable zero":
				recovery = "0"
			case "invalid timer":
				recovery = "59"
			}
			global := map[string]string{"lbdStatus": "2", "lbdInterval": "10", "lbdRecoverTime": recovery}
			if !enable {
				global["lbdStatus"] = "1"
			}
			f.readOverrides["lbdGlobal"] = global
			ports := make([]map[string]string, f.ports)
			for i := range ports {
				ports[i] = map[string]string{"lbdCtrlIndex": strconv.Itoa(i + 1), "lbdPortStatus": "1", "lbdPortLoopStatus": "1"}
			}
			if effect == "live link excluded" {
				ports[6]["lbdPortStatus"] = "2"
			}
			f.readOverrides["lbdCtrlEntry"] = ports
			f.applyLayer2 = func(fields map[string]string) bool {
				if fields["FuncName"] != "LBDGlobal_Set" {
					return false
				}
				if effect != "unchanged" {
					global["lbdStatus"] = fields["lbdStatus"]
				}
				if effect == "changed timer" {
					global["lbdInterval"] = "11"
				}
				return true
			}
			conn := f.open(t, effect == "verified only")
			writer := conn.LoopConfigWrite
			if effect == "verified only" {
				if writer != nil {
					t.Fatal("fixture-qualified writer advertised in verified-only mode")
				}
				return
			}
			if writer == nil {
				t.Fatal("missing qualified loop detection writer")
			}
			intent := switches.LoopDetectionIntent{Enabled: &enable}
			if effect == "stale" {
				intent.Expected = &switches.LoopDetectionConfig{Enabled: true}
			}
			preview, err := writer.MutateLoopDetection(t.Context(), intent, false)
			f.assertWrites(t, 0)
			if effect == "stale" || effect == "live link" || effect == "invalid timer" {
				if !errors.Is(err, switches.ErrConflict) {
					t.Fatalf("unsafe preview = %v, %v", preview, err)
				}
				_, err = writer.MutateLoopDetection(t.Context(), intent, true)
				if !errors.Is(err, switches.ErrConflict) {
					t.Fatalf("unsafe apply = %v", err)
				}
				f.assertWrites(t, 0)
				return
			}
			if err != nil || !preview.Changed {
				t.Fatalf("preview = %v, %v", preview, err)
			}
			result, err := writer.MutateLoopDetection(t.Context(), intent, true)
			writes := f.assertWrites(t, 1)
			want := map[string]string{"FuncName": "LBDGlobal_Set", "lbdStatus": "1", "lbdInterval": "10", "lbdRecoverTime": recovery}
			if !enable {
				want = map[string]string{"FuncName": "LBDGlobal_Set", "lbdStatus": "2"}
			}
			if !maps.Equal(writes[0], want) {
				t.Fatalf("unexpected native payload: %v", writes[0])
			}
			if effect == "unchanged" || effect == "changed timer" {
				if !errors.Is(err, switches.ErrApplyUncertain) {
					t.Fatalf("divergent readback = %v, %v", result, err)
				}
				return
			}
			if err != nil || !result.Changed {
				t.Fatalf("apply = %v, %v", result, err)
			}
			if noOp, err := writer.MutateLoopDetection(t.Context(), intent, true); err != nil || noOp.Changed {
				t.Fatalf("no-op = %v, %v", noOp, err)
			}
			f.assertWrites(t, 1)
		})
	}
}

func TestRPCReadsAdmissionAndLACPMembersConsistently(t *testing.T) {
	f := newRSTPFixture(t)
	f.admission, f.ingress = "3", "1"
	f.lagMode, f.lagMembers, f.lagActive = "2", "06:00:00:00:00:00:00:00", "02:00:00:00:00:00:00:00"
	conn := f.open(t, false)

	ports, err := conn.PortVLAN.PortVLANs(t.Context())
	if err != nil || len(ports) != 28 || ports[6].Admission != "untagged-only" {
		t.Fatalf("port admission = %v, %v", ports, err)
	}
	lags, err := conn.LAG.LinkAggregation(t.Context())
	if err != nil || len(lags) != 8 || lags[0].Mode != "lacp" || lags[0].LACPRole != switches.LACPRolePassive ||
		lags[0].ChannelGroup != 1 ||
		!slices.Equal(lags[0].Members, []string{"6", "7"}) || !slices.Equal(lags[0].ActiveMembers, []string{"7"}) {
		t.Fatalf("aggregates = %v, %v", lags, err)
	}
	inventory, err := conn.Inventory.Inventory(t.Context())
	if err != nil || len(inventory.Interfaces) != 28 || inventory.Interfaces[6].Admission != "untagged-only" ||
		len(inventory.LAGs) != 8 || inventory.LAGs[0].Mode != "lacp" || inventory.LAGs[0].ActiveMembers == nil ||
		!slices.Equal(*inventory.LAGs[0].ActiveMembers, []string{"7"}) {
		t.Fatalf("inventory = %+v, %v", inventory, err)
	}
	f.assertWrites(t, 0)
}

func TestRPCReadsActiveLACPRole(t *testing.T) {
	f := newRSTPFixture(t)
	f.lagMode, f.lagMembers = "1", "06:00:00:00:00:00:00:00"
	conn := f.open(t, false)
	lags, err := conn.LAG.LinkAggregation(t.Context())
	if err != nil || len(lags) != 8 || lags[0].Mode != "lacp" || lags[0].LACPRole != switches.LACPRoleActive ||
		lags[0].ChannelGroup != 1 || lags[1].LACPRole != "" || !slices.Equal(lags[0].Members, []string{"6", "7"}) {
		t.Fatalf("aggregates = %v, %v", lags, err)
	}
	f.assertWrites(t, 0)
}

func TestRPCSnapshotAdvertisesQualifiedServices(t *testing.T) {
	f := newRSTPFixture(t)
	f.extraManifest = `,"chunk-2d23773d":"4c4469e0","chunk-6870a5fc":"b22c0576","chunk-2d229457":"5ca63897","chunk-2d0e2ca3":"594e403c","chunk-c1d0d938":"aa73532c","chunk-2d0c7e65":"f9d03d89"`
	f.admission = "2"
	server := httptest.NewServer(f)
	defer server.Close()
	client, err := switchclient.Connect(t.Context(), switchclient.Config{
		Host: server.URL, Username: "fixture-user", Password: "fixture-password", AllowHTTP: true, VerifiedOnly: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	snapshot, err := client.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"lldp", "lldp_local", "loop_detection", "loop_ports", "igmp_config", "igmp_groups",
		"mld_config", "mld_groups", "dhcp_bindings", "mstp"} {
		if !snapshot.Capabilities[key] {
			t.Errorf("snapshot missing %q", key)
		}
	}
	for _, key := range []string{"loop_detection_write", "igmp_config_write", "mld_config_write", "dhcp_snooping_write",
		"mstp_region_write", "mstp_instances_write", "rstp_ports", "lag_config"} {
		if snapshot.Capabilities[key] {
			t.Errorf("snapshot incorrectly advertises %q", key)
		}
	}
	ports, err := client.Interfaces(t.Context())
	if err != nil || len(ports) != 28 || len(snapshot.Interfaces) != 28 ||
		ports[6].Admission != "tagged-only" || snapshot.Interfaces[6].Admission != ports[6].Admission {
		t.Fatalf("direct vs. snapshot interface read: %+v, %+v, %v", ports, snapshot.Interfaces, err)
	}
	f.assertWrites(t, 0)
}

func TestRPCSpanningTreeReportsRootAndPreservesLogicalPort(t *testing.T) {
	f := newRSTPFixture(t)
	f.config["stpStatus"], f.config["stpRootPort"], f.config["stpRootCost"] = "1", "29", "20000"
	f.config["stpRootBridge"] = "80:00:02:00:00:00:00:03"
	rows := make([]map[string]string, 28)
	for i := range rows {
		rows[i] = map[string]string{"stpPort": strconv.Itoa(i + 1), "stpPortRole": "3", "stpPortState": "5"}
	}
	f.readOverrides["stpPortConfigurationEntry"] = rows
	conn := f.open(t, true)
	got, err := conn.STP.SpanningTree(t.Context())
	if err != nil || got.RootPort != "po1" || got.RootBridgeID != "80:00:02:00:00:00:00:03" ||
		got.RootPathCost == nil || *got.RootPathCost != 20000 || len(got.Ports) != len(rows) {
		t.Fatalf("root fields = %+v, %v", got, err)
	}
	if port := got.Ports[0]; port.RoleKind != switches.STPPortRoleRoot || port.StateKind != switches.STPPortStateForwarding {
		t.Errorf("expected typed root forwarding: %+v", port)
	}
	f.mu.Lock()
	f.config["stpRootPort"] = "37"
	f.mu.Unlock()
	if _, err := conn.STP.SpanningTree(t.Context()); err == nil {
		t.Fatal("native root port outside the physical and aggregate index ranges")
	}
}

func TestRPCStockChunkReadBindings(t *testing.T) {
	for _, qualified := range []bool{false, true} {
		f := newRSTPFixture(t)
		if qualified {
			f.extraManifest = `,"chunk-6870a5fc":"b22c0576","chunk-2d23773d":"4c4469e0","chunk-2d0e2ca3":"594e403c"`
		}
		f.readOverrides["lldpSystem"] = map[string]string{
			"lldpSysStatus": "2", "lldpMsgTxInterval": "30", "lldpMsgTxHoldMultiplier": "4", "lldpReinitDelay": "2", "lldpTxDelay": "2",
		}
		f.readOverrides["lldpLocalData"] = map[string]string{
			"lldpLocChassisId": "02:00:00:00:00:01", "lldpLocSysName": "Fixture", "lldpLocSysDesc": "Test switch",
		}
		f.readOverrides["mldSystem"] = map[string]string{"mldStatus": "1"}
		rows := make([]map[string]string, 28)
		for i := range rows {
			rows[i] = map[string]string{"lbdCtrlIndex": strconv.Itoa(i + 1), "lbdPortStatus": "1", "lbdPortLoopStatus": "1"}
		}
		rows[6]["lbdPortLoopStatus"] = "2"
		f.readOverrides["lbdCtrlEntry"] = rows
		conn := f.open(t, true)
		if (conn.LLDPRead != nil) != qualified || (conn.LLDPLocal != nil) != qualified ||
			(conn.LoopPortsRead != nil) != qualified || (conn.MLDConfigRead != nil) != qualified {
			t.Fatalf("matching chunks = %v, services = %+v", qualified, conn.Services)
		}
		if !qualified {
			continue
		}
		lldp, err := conn.LLDPRead.LLDPConfig(t.Context())
		wantLLDP := switches.LLDPConfig{
			AdvertisementIntervalSeconds: 30, HoldMultiplier: 4, ReinitDelaySeconds: 2, TransmitDelaySeconds: 2,
		}
		if err != nil || lldp != wantLLDP {
			t.Fatalf("LLDP config = %+v, %v", lldp, err)
		}
		local, err := conn.LLDPLocal.LLDPLocal(t.Context())
		if err != nil || local.ChassisID != "02:00:00:00:00:01" || local.SystemName != "Fixture" || local.SystemDescription != "Test switch" {
			t.Fatalf("local LLDP = %+v, %v", local, err)
		}
		mld, err := conn.MLDConfigRead.MLDConfig(t.Context())
		if err != nil || !mld.Global.Enabled || mld.VLANs == nil || !mld.VLANsUnavailable {
			t.Fatalf("MLD config = %+v, %v", mld, err)
		}
		ports, err := conn.LoopPortsRead.LoopDetectionPorts(t.Context())
		if err != nil || len(ports) != 28 || ports[6] != (switches.LoopDetectionPortStatus{Port: "7", Status: "loop"}) {
			t.Fatalf("loop ports = %+v, %v", ports, err)
		}
		f.mu.Lock()
		rows[6]["lbdCtrlIndex"] = "8"
		f.mu.Unlock()
		if _, err := conn.LoopPortsRead.LoopDetectionPorts(t.Context()); err == nil {
			t.Fatal("accepted duplicate loop port")
		}
		f.assertWrites(t, 0)
	}
}

func TestRPCRejectsInvalidLACPMembership(t *testing.T) {
	f := newRSTPFixture(t)
	f.lagMode, f.lagMembers, f.lagActive = "1", "06:00:00:00:00:00:00:00", "10:00:00:00:00:00:00:00"
	conn := f.open(t, false)
	if _, err := conn.LAG.LinkAggregation(t.Context()); err == nil {
		t.Fatal("native active bitmap outside configured members was accepted")
	}
}

func TestRPCExposesEstablishedGlobalDiagnosticStateInTypedConfiguration(t *testing.T) {
	f := newRSTPFixture(t)
	f.readOverrides["igsSystem"] = map[string]string{"igsStatus": "1"}
	f.readOverrides["lbdGlobal"] = map[string]string{"lbdStatus": "2", "lbdInterval": "10", "lbdRecoverTime": "30"}
	conn := f.open(t, true)
	if conn.IGMPConfigRead == nil || conn.LoopConfigRead == nil {
		t.Fatal("global configuration readers are missing")
	}
	igmp, err := conn.IGMPConfigRead.IGMPConfig(t.Context())
	if err != nil || !igmp.Global.Enabled || igmp.VLANs == nil || !igmp.VLANsUnavailable {
		t.Fatalf("IGMP config = %+v, %v", igmp, err)
	}
	loop, err := conn.LoopConfigRead.LoopDetectionConfig(t.Context())
	if err != nil || loop.Enabled {
		t.Fatalf("loop config = %+v, %v", loop, err)
	}
	f.mu.Lock()
	f.readOverrides["igsSystem"] = map[string]string{}
	f.readOverrides["lbdGlobal"] = map[string]string{"lbdStatus": "3"}
	f.mu.Unlock()
	if _, err := conn.IGMPConfigRead.IGMPConfig(t.Context()); err == nil {
		t.Fatal("missing IGMP status was accepted")
	}
	if _, err := conn.LoopConfigRead.LoopDetectionConfig(t.Context()); err == nil {
		t.Fatal("unknown loop status was accepted")
	}
	f.assertWrites(t, 0)
}

func TestRPCRejectsUnsupportedInterfaceField(t *testing.T) {
	f := newRSTPFixture(t)
	conn := f.open(t, false)
	isolate := true
	_, err := conn.InterfaceWrite.Mutate(t.Context(), switches.Mutation{
		Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "7", Isolated: &isolate},
	}, true)
	if err != switches.ErrUnsupported {
		t.Fatalf("unsupported isolation update = %v", err)
	}
	f.assertWrites(t, 0)
}
