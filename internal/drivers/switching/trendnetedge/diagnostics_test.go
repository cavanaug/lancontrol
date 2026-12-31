package trendnetedge

import (
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestStockDiagnostics(t *testing.T) {
	for _, ports := range []int{5, 8} {
		t.Run(strconv.Itoa(ports), func(t *testing.T) {
			f, target := newFixture(t, ports)
			f.mu.Lock()
			f.diagnostics = map[string]string{
				"/DS/Statistics.js": "var ds_Statistics=[[4294967295,20,3,4]" + strings.Repeat(",[0,0,0,0]", ports-1) + "];",
				"/DS/STP.js":        "var ds_STPEn=1;\nvar ds_RSTPMode=1;\nvar ds_STPTrap=[0,0];\nvar ds_STPInfo=['4096:02-00-00-00-00-01',2000,20,15,4];",
				"/DS/STP_Port.js":   "var ds_STPPtList=[[2,4],[2,2]" + strings.Repeat(",[0,0]", ports-2) + "];",
				"/DS/LBD.js":        "var ds_LBDEn=1;\nvar ds_LBDIntv=2;\nvar ds_LBDRecv=60\nvar ds_LBDList=[[1,1]" + strings.Repeat(",[0,0]", ports-1) + "];",
				"/DS/IGMP.js":       "var ds_IGMPSEn=1;",
				"/DS/IgsGroup.js":   fmt.Sprintf("var ds_staticGrp=[];\nvar ds_igsGroup=[[10,'239.1.2.3',%d]];", 1|(1<<(ports-1))),
				"/DS/Mirror.js":     "var ds_MirrorEn=3;\nvar ds_MirrTag=5;\nvar ds_MirrSrc='10100" + strings.Repeat("0", ports-5) + "';",
			}
			f.mu.Unlock()

			c := openFixture(t, target)
			if !c.Draft || c.Counters == nil || c.STP == nil || c.Loop == nil || c.LoopConfigRead == nil ||
				c.LoopPortsRead == nil || c.IGMP == nil || c.IGMPConfigRead == nil || c.IGMPGroupsRead == nil || c.MirroringRead == nil {
				t.Fatalf("matched draft is missing diagnostics: %+v", c.Services)
			}
			ctx := t.Context()
			counters, err := c.Counters.PortCounters(ctx)
			if err != nil || len(counters) != ports || counters[0].Port != "1" || counters[0].TXGood != 4294967295 ||
				counters[0].TXBad != 3 || counters[0].RXGood != 20 || counters[0].RXBad != 4 {
				t.Fatalf("counters = %+v, %v", counters, err)
			}
			stp, err := c.STP.SpanningTree(ctx)
			if err != nil || len(stp.Ports) != ports || !stp.Enabled || stp.Version != "RSTP" ||
				stp.RootBridgeID != "1000.020000000001" || stp.RootPort != "4" || stp.RootPathCost == nil ||
				*stp.RootPathCost != 2000 || stp.Ports[0].State != "Forwarding" || stp.Ports[0].Role != "" {
				t.Fatalf("STP = %+v, %v", stp, err)
			}
			if stp.Ports[0].RoleKind != "" || stp.Ports[0].StateKind != switches.STPPortStateForwarding ||
				stp.Ports[1].State != "Blocking" || stp.Ports[1].StateKind != switches.STPPortStateDiscarding {
				t.Fatalf("unexpected typed STP states: %+v", stp.Ports[:2])
			}
			loop, err := c.Loop.LoopProtection(ctx)
			if err != nil || loop.Interval != "2" || loop.Recovery != "60" || len(loop.Ports) != ports || loop.Ports[0].State != "Loop" {
				t.Fatalf("loop protection = %+v, %v", loop, err)
			}
			loopConfig, err := c.LoopConfigRead.LoopDetectionConfig(ctx)
			if err != nil || !loopConfig.Enabled {
				t.Fatalf("loop config = %+v, %v", loopConfig, err)
			}
			loopPorts, err := c.LoopPortsRead.LoopDetectionPorts(ctx)
			if err != nil || len(loopPorts) != ports || loopPorts[1].Status != "Normal" {
				t.Fatalf("loop ports = %+v, %v", loopPorts, err)
			}
			igmp, err := c.IGMPConfigRead.IGMPConfig(ctx)
			if err != nil || !igmp.Global.Enabled || !igmp.VLANsUnavailable || igmp.VLANs == nil {
				t.Fatalf("IGMP config = %+v, %v", igmp, err)
			}
			groups, err := c.IGMPGroupsRead.IGMPGroups(ctx)
			want := []switches.MulticastGroup{
				{Address: "239.1.2.3", Port: "1", VLAN: 10},
				{Address: "239.1.2.3", Port: strconv.Itoa(ports), VLAN: 10},
			}
			if err != nil || !reflect.DeepEqual(groups, want) {
				t.Fatalf("IGMP groups = %+v, %v; want %+v", groups, err, want)
			}
			snooping, err := c.IGMP.IGMPSnooping(ctx)
			if err != nil || !snooping.Enabled || !reflect.DeepEqual(snooping.Groups, want) {
				t.Fatalf("IGMP snooping = %+v, %v", snooping, err)
			}
			mirror, err := c.MirroringRead.PortMirroring(ctx)
			if err != nil || len(mirror) != 1 || !mirror[0].Enabled || mirror[0].ID != 1 || mirror[0].DestinationPort != "5" ||
				!reflect.DeepEqual(mirror[0].RXSourcePorts, []string{"1", "3"}) ||
				!reflect.DeepEqual(mirror[0].TXSourcePorts, []string{"1", "3"}) {
				t.Fatalf("mirror = %+v, %v", mirror, err)
			}
		})
	}
}

func TestMalformedStockDiagnosticsRejected(t *testing.T) {
	f, target := newFixture(t, 5)
	f.mu.Lock()
	f.diagnostics = map[string]string{
		"/DS/Statistics.js": "var ds_Statistics=[[1,2,3,4]];",
		"/DS/STP.js":        "var ds_STPEn=1; var ds_RSTPMode=1; var ds_STPInfo=['oops',0,20,15,1];",
		"/DS/STP_Port.js":   "var ds_STPPtList=[[0,0],[0,0],[0,0],[0,0],[0,0]];",
		"/DS/LBD.js":        "var ds_LBDEn=1; var ds_LBDIntv=2; var ds_LBDRecv=60\nvar ds_LBDList=[[1,2],[0,0],[0,0],[0,0],[0,0]];",
		"/DS/IgsGroup.js":   "var ds_igsGroup=[[10,'239.1.2.3',32]];",
		"/DS/Mirror.js":     "var ds_MirrorEn=1; var ds_MirrTag=5; var ds_MirrSrc='10001';",
	}
	f.mu.Unlock()
	c := openFixture(t, target)
	if c.Counters == nil || c.STP == nil || c.LoopPortsRead == nil || c.IGMPGroupsRead == nil || c.MirroringRead == nil {
		t.Fatal("matched drafts did not expose the diagnostic services")
	}
	ctx := t.Context()
	if _, err := c.Counters.PortCounters(ctx); err == nil {
		t.Error("counter read accepted a truncated port table")
	}
	if _, err := c.STP.SpanningTree(ctx); err == nil {
		t.Error("spanning tree read accepted a malformed root ID")
	}
	if _, err := c.LoopPortsRead.LoopDetectionPorts(ctx); err == nil {
		t.Error("loop state read accepted an unknown operational state")
	}
	if _, err := c.IGMPGroupsRead.IGMPGroups(ctx); err == nil {
		t.Error("multicast group read accepted a bit outside the physical layout")
	}
	if _, err := c.MirroringRead.PortMirroring(ctx); err == nil {
		t.Error("mirror read accepted the destination port as a source")
	}
}
