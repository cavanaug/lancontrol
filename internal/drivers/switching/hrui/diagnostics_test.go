package hrui

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestSODOLAProfileReturnsTypedDiagnostics(t *testing.T) {
	var incomplete atomic.Bool
	mux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.RequestURI() {
		case "/login.cgi":
			if r.Method == http.MethodPost {
				io.WriteString(w, "<html>Signed in</html>")
			} else {
				io.WriteString(w, loginForm)
			}
		case "/info.cgi":
			io.WriteString(w, systemPage)
		case "/port.cgi?page=stats":
			io.WriteString(w, `<table><tr><th>Port</th><th>State</th><th>Link Status</th><th>TxGoodPkt</th><th>TxBadPkt</th><th>RxGoodPkt</th><th>RxBadPkt</th></tr>`)
			for port := 1; port <= 9; port++ {
				if incomplete.Load() && port == 9 {
					break
				}
				fmt.Fprintf(w, `<tr><td>Port %d</td><td>Enable</td><td>Link Down</td><td>104</td><td>1</td><td>300</td><td>2</td></tr>`, port)
			}
			io.WriteString(w, "</table>")
		case "/mac.cgi?page=fwd_tbl":
			io.WriteString(w, `<table><tr><th>No.</th><th>MAC Address</th><th>VLAN ID</th><th>Type</th><th>Port</th></tr>
<tr><td>1</td><td>02-11-22-33-44-55</td><td>42</td><td>Dynamic</td><td>Port 7</td></tr></table>`)
		case "/trunk.cgi":
			// The documented Aggregated Port column is a physical port list,
			// and it may be empty for a group with no active links.
			io.WriteString(w, `<table><tr><th>Group ID</th><th>Type</th><th>Member port</th><th>Aggregated Port</th><th>Select</th></tr>
<tr><td>Trunk1</td><td>static</td><td>1-2</td><td>1-2</td><td></td></tr>
<tr><td>Trunk2</td><td>LACP</td><td>5-6</td><td></td><td></td></tr></table>`)
		case "/igmp.cgi?page=dump":
			io.WriteString(w, `<form name="igmp"><input type="checkbox" name="enable_igmp" checked></form>`)
			if !incomplete.Load() {
				io.WriteString(w, `<table><tr><th>IP Address</th><th>Port</th><th>VLAN ID</th></tr>
<tr><td>239.1.2.3</td><td>Port 9</td><td>42</td></tr></table>`)
			}
		default:
			http.NotFound(w, r)
		}
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	ctx := context.Background()
	connection, err := Connect(ctx, server.URL, true, func(bool) (string, string, error) {
		return "lab", "fixture", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	if connection.Counters == nil || connection.MAC == nil {
		t.Fatal("the approved SODOLA profile did not expose its diagnostic interfaces")
	}
	counters, err := connection.Counters.PortCounters(ctx)
	if err != nil || len(counters) != 9 || counters[6].Port != "7" ||
		counters[6].TXGood != 104 || counters[6].RXBad != 2 {
		t.Fatalf("unexpected counters: %+v, %v", counters, err)
	}
	incomplete.Store(true)
	if counters, err := connection.Counters.PortCounters(ctx); err == nil || counters != nil {
		t.Fatalf("expected an error for truncated counters, got %+v, %v", counters, err)
	}
	macs, err := connection.MAC.MACTable(ctx)
	if err != nil || len(macs) != 1 || macs[0].Address != "02:11:22:33:44:55" ||
		macs[0].VLAN != 42 || macs[0].Port != "7" {
		t.Fatalf("unexpected learned MAC: %+v, %v", macs, err)
	}
	groups, err := connection.LAG.LinkAggregation(ctx)
	if err != nil || len(groups) != 2 || groups[0].ID != "Trunk1" ||
		len(groups[0].Members) != 2 || len(groups[0].ActiveMembers) != 2 ||
		groups[1].Mode != "LACP" || len(groups[1].Members) != 2 || len(groups[1].ActiveMembers) != 0 {
		t.Fatalf("unexpected aggregation rows: %+v, %v", groups, err)
	}
	if connection.IGMPConfigRead == nil || connection.IGMPGroupsRead == nil {
		t.Fatal("the SODOLA profile is missing typed IGMP services")
	}
	config, err := connection.IGMPConfigRead.IGMPConfig(ctx)
	if err != nil || !config.Global.Enabled || !config.VLANsUnavailable || config.VLANs == nil {
		t.Fatalf("IGMP config depends on the group table: %+v, %v", config, err)
	}
	incomplete.Store(false)
	members, err := connection.IGMPGroupsRead.IGMPGroups(ctx)
	if err != nil || len(members) != 1 || members[0] != (switches.MulticastGroup{Address: "239.1.2.3", Port: "9", VLAN: 42}) {
		t.Fatalf("IGMP groups = %+v, %v", members, err)
	}
}

func TestSODOLATopologyDiagnostics(t *testing.T) {
	// SODOLA's SL-SWTGW218AS web manual, sections 4.3.1 through 4.3.3,
	// documents the root-election fields and the two separate loop columns.
	var disabled, duplicate atomic.Bool
	var loopReads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.RequestURI() {
		case "/login.cgi":
			if r.Method == http.MethodPost {
				io.WriteString(w, "<html>Signed in</html>")
			} else {
				io.WriteString(w, loginForm)
			}
		case "/info.cgi":
			io.WriteString(w, systemPage)
		case "/loop.cgi?page=stp_global":
			enabled, rootPort, cost := "Enable", "Port 9", "2000"
			if disabled.Load() {
				enabled, rootPort, cost = "Disable", "-", "0"
			}
			fmt.Fprintf(w, `<form name="stp"><table>
<tr><th>Spanning Tree Status</th><td>%s</td></tr>
<tr><th>Force Version</th><td><select name="version"><option selected>RSTP</option></select></td></tr>
<tr><th>Priority</th><td><select name="priority"><option selected>32768</option></select></td></tr>
<tr><th>Maximum Age</th><td><input name="maxage" value="20"></td></tr>
<tr><th>Hello Time</th><td><input name="hello" value="2"></td></tr>
<tr><th>Forward Delay</th><td><input name="delay" value="15"></td></tr>
<tr><th>Root Priority</th><td>4096</td></tr>
<tr><th>Root MAC Address</th><td>02:00:00:00:00:01</td></tr>
<tr><th>Root Path Cost</th><td>%s</td></tr>
<tr><th>Root Port</th><td>%s</td></tr>
</table></form>`, enabled, cost, rootPort)
		case "/loop.cgi?page=stp_port":
			io.WriteString(w, `<table>
<tr><th rowspan="2">Port</th><th rowspan="2">State</th><th rowspan="2">Role</th><th colspan="2">Path Cost</th><th rowspan="2">Priority</th><th colspan="2">P2P</th><th colspan="2">Edge</th></tr>
<tr><th>Config</th><th>Actual</th><th>Config</th><th>Actual</th><th>Config</th><th>Actual</th></tr>`)
			for port := 1; port <= 9; port++ {
				fmt.Fprintf(w, `<tr><td>Port %d</td><td>Forwarding</td><td>Designated</td><td>Auto</td><td>2000</td><td>128</td><td>Auto</td><td>True</td><td>False</td><td>False</td></tr>`, port)
			}
			io.WriteString(w, "</table>")
		case "/loop.cgi":
			loopReads.Add(1)
			if disabled.Load() {
				io.WriteString(w, `<form name="loop"><select name="func_type"><option selected>Off</option></select></form>`)
				return
			}
			io.WriteString(w, `<form name="loop"><select name="func_type"><option selected>Loop Prevention</option></select>
<input name="interval_time" value="2"><input name="recover_time" value="10"></form>
<table><tr><th>Port</th><th>Loop State</th><th>Loop Status</th></tr>`)
			for port := 1; port <= 8; port++ {
				fmt.Fprintf(w, `<tr><td>Port %d</td><td>Disable</td><td>Forwarding</td></tr>`, port)
			}
			lastPort := 9
			if duplicate.Load() {
				lastPort = 8
			}
			fmt.Fprintf(w, `<tr><td>Port %d</td><td>Enable</td><td>Blocked</td></tr></table>`, lastPort)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	ctx := context.Background()
	connection, err := Connect(ctx, server.URL, true, func(bool) (string, string, error) {
		return "lab", "fixture", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(connection.Close)

	stp, err := connection.STP.SpanningTree(ctx)
	if err != nil || !stp.Enabled || stp.RootBridgeID != "1000.020000000001" ||
		stp.RootPort != "9" || stp.RootPathCost == nil || *stp.RootPathCost != 2000 || len(stp.Ports) != 9 {
		t.Fatalf("unexpected spanning-tree root: %+v, %v", stp, err)
	}
	if port := stp.Ports[0]; port.RoleKind != switches.STPPortRoleDesignated || port.StateKind != switches.STPPortStateForwarding {
		t.Errorf("expected typed designated forwarding on port 1: %+v", port)
	}
	loop, err := connection.Loop.LoopProtection(ctx)
	if err != nil || len(loop.Ports) != 9 || loop.Ports[0].State != "Forwarding" ||
		loop.Ports[8].Port != "9" || loop.Ports[8].State != "Blocked" {
		t.Fatalf("unexpected operational loop state: %+v, %v", loop, err)
	}
	if connection.LoopConfigRead == nil || connection.LoopPortsRead == nil {
		t.Fatal("the SODOLA profile is missing typed loop services")
	}
	t.Run("operation shares validated loop config and port views", func(t *testing.T) {
		before := loopReads.Load()
		op := readsnapshot.Scope(ctx)
		cfg, err := connection.LoopConfigRead.LoopDetectionConfig(op)
		if err != nil || cfg.Mode != switches.LoopDetectionPrevent {
			t.Fatalf("loop config = %+v, %v", cfg, err)
		}
		status, err := connection.Loop.LoopProtection(op)
		if err != nil || len(status.Ports) != 9 || status.Ports[8].State != "Blocked" {
			t.Fatalf("loop status = %+v, %v", status, err)
		}
		status.Ports[8].State = "caller-owned"
		ports, err := connection.LoopPortsRead.LoopDetectionPorts(op)
		if err != nil || len(ports) != 9 || ports[8].Status != "Blocked" {
			t.Fatalf("loop ports = %+v, %v", ports, err)
		}
		if got := loopReads.Load() - before; got != 1 {
			t.Fatalf("native loop page reads = %d, want 1", got)
		}
		disabled.Store(true)
		defer disabled.Store(false)
		for name, fresh := range map[string]context.Context{"new operation": readsnapshot.Scope(ctx), "bypass": readsnapshot.Bypass(op)} {
			cfg, err := connection.LoopConfigRead.LoopDetectionConfig(fresh)
			if err != nil || cfg.Enabled {
				t.Errorf("%s returned stale loop mode: %+v, %v", name, cfg, err)
			}
		}
	})
	loopConfig, err := connection.LoopConfigRead.LoopDetectionConfig(ctx)
	if err != nil || !loopConfig.Enabled {
		t.Fatalf("loop detection config = %+v, %v", loopConfig, err)
	}
	loopPorts, err := connection.LoopPortsRead.LoopDetectionPorts(ctx)
	if err != nil || len(loopPorts) != 9 || loopPorts[8].Port != "9" || loopPorts[8].Status != "Blocked" {
		t.Fatalf("loop port observations = %+v, %v", loopPorts, err)
	}
	duplicate.Store(true)
	op := readsnapshot.Scope(ctx)
	if cfg, err := connection.LoopConfigRead.LoopDetectionConfig(op); err != nil || !cfg.Enabled {
		t.Fatalf("global loop settings depend on the port table: %+v, %v", cfg, err)
	}
	if loop, err := connection.Loop.LoopProtection(op); err == nil {
		t.Fatalf("expected duplicate loop port error, got %+v", loop)
	}
	disabled.Store(true)
	stp, err = connection.STP.SpanningTree(ctx)
	if err != nil || stp.Enabled || stp.RootBridgeID != "" || stp.RootPort != "" || stp.RootPathCost != nil {
		t.Fatalf("disabled spanning tree reported a root: %+v, %v", stp, err)
	}
	loop, err = connection.Loop.LoopProtection(ctx)
	if err != nil || loop.Mode != "Off" || loop.Ports != nil {
		t.Fatalf("unexpected loop-off state: %+v, %v", loop, err)
	}
	loopConfig, err = connection.LoopConfigRead.LoopDetectionConfig(ctx)
	if err != nil || loopConfig.Enabled {
		t.Fatalf("loop detection off = %+v, %v", loopConfig, err)
	}
}
