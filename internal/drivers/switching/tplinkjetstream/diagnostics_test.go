package tplinkjetstream

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const enabledSTPSummary = `{"success":true,"errorcode":-1,"timeout":false,"data":{"spanningTree":"Enable","spanningTreeMode":"RSTP","localBridge":"32768---02-00-00-00-00-01","rootBridge":"32768---02-00-00-00-00-01","externPathCost":0,"rootPort":"---"}}`

func TestOpenFixtureReadsOptionalDiagnostics(t *testing.T) {
	dir, _ := copySampleFixture(t)
	for name, body := range map[string]string{
		"swtPortCfgModel.json": `{"success":true,"errorcode":-1,"timeout":false,"data":{"jumbo":1518}}`,
		"stpCfg.json":          `{"success":true,"errorcode":0,"timeout":false,"data":{"enable":1,"mode":2}}`,
		"stpCfgPara.json":      `{"success":true,"errorcode":0,"timeout":false,"data":{"citsPriority":32768,"helloTime":2,"maxAge":20,"forwordDelay":15,"txholdCount":5,"maxHops":20}}`,
		"stpSummary.json":      enabledSTPSummary,
		"igmpGlobalCfg.json":   `{"success":true,"errorcode":0,"timeout":false,"data":{"igmp_snooping":0,"igmp_version":2,"header_validation":0,"unknow_multicast":0}}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0400); err != nil {
			t.Fatal(err)
		}
	}
	ctx := t.Context()
	conn, err := OpenFixture(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if conn.JumboFrames == nil || conn.STP == nil || conn.RSTPConfigRead == nil ||
		conn.IGMP == nil || conn.IGMPConfigRead == nil || conn.RSTPConfigWrite != nil || conn.IGMPConfigWrite != nil {
		t.Fatalf("wrong replay diagnostic capabilities: %+v", conn.Services)
	}
	jumbo, err := conn.JumboFrames.JumboFrames(ctx)
	if err != nil || jumbo.FrameSizeBytes != 1518 {
		t.Fatalf("jumbo configuration = %+v, %v", jumbo, err)
	}
	rstp, err := conn.RSTPConfigRead.RSTPConfig(ctx)
	if err != nil || !rstp.Enabled || rstp.Protocol != "rstp" || rstp.Priority != 32768 ||
		rstp.ForwardDelaySeconds != 15 || rstp.HelloTimeSeconds != 2 || rstp.MaxAgeSeconds != 20 || rstp.TransmitHoldCount != 5 {
		t.Fatalf("RSTP configuration = %+v, %v", rstp, err)
	}
	tree, err := conn.STP.SpanningTree(ctx)
	if err != nil || !tree.Enabled || tree.Version != "rstp" || tree.BridgeID != "32768---02-00-00-00-00-01" ||
		tree.RootBridgeID != tree.BridgeID || tree.RootPort != "" || tree.RootPathCost == nil || *tree.RootPathCost != 0 ||
		tree.Ports == nil || len(tree.Ports) != 0 {
		t.Fatalf("spanning tree = %+v, %v", tree, err)
	}
	igmp, err := conn.IGMPConfigRead.IGMPConfig(ctx)
	if err != nil || igmp.Global.Enabled || igmp.Global.ValidateIPv4Headers == nil || *igmp.Global.ValidateIPv4Headers ||
		igmp.VLANs == nil || !igmp.VLANsUnavailable {
		t.Fatalf("IGMP configuration = %+v, %v", igmp, err)
	}
	status, err := conn.IGMP.IGMPSnooping(ctx)
	if err != nil || status.Enabled || status.Groups == nil || !status.GroupsUnavailable {
		t.Fatalf("IGMP status = %+v, %v", status, err)
	}
}

func TestOpenFixtureRejectsContradictorySpanningTreeStores(t *testing.T) {
	for _, test := range []struct {
		name   string
		config string
	}{
		{"disabled configuration", `{"enable":0,"mode":2}`},
		{"different protocol", `{"enable":1,"mode":3}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir, _ := copySampleFixture(t)
			for name, body := range map[string]string{
				"stpCfg.json":     `{"success":true,"errorcode":0,"timeout":false,"data":` + test.config + `}`,
				"stpSummary.json": enabledSTPSummary,
			} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0400); err != nil {
					t.Fatal(err)
				}
			}
			conn, err := OpenFixture(t.Context(), dir)
			if conn != nil {
				conn.Close()
			}
			if err == nil || !strings.Contains(err.Error(), "spanning tree configuration and summary disagree") {
				t.Fatalf("opening contradictory fixtures: %v", err)
			}
		})
	}
}

func TestOpenFixtureWithholdsPlaceholderSummaryWhenSpanningTreeIsEnabled(t *testing.T) {
	dir, _ := copySampleFixture(t)
	for name, body := range map[string]string{
		"stpCfg.json":     `{"success":true,"errorcode":0,"timeout":false,"data":{"enable":1,"mode":2}}`,
		"stpCfgPara.json": `{"success":true,"errorcode":0,"timeout":false,"data":{"citsPriority":32768,"helloTime":2,"maxAge":20,"forwordDelay":15,"txholdCount":5,"maxHops":20}}`,
		"stpSummary.json": `{"success":true,"errorcode":-1,"timeout":false,"data":{"spanningTree":"---","spanningTreeMode":"---","localBridge":"---","rootBridge":"---","externPathCost":"---","rootPort":"---"}}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0400); err != nil {
			t.Fatal(err)
		}
	}
	ctx := t.Context()
	conn, err := OpenFixture(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if conn.STP != nil || conn.RSTPConfigRead == nil {
		t.Fatalf("placeholder data changed configured bridge coverage: %+v", conn.Services)
	}
	config, err := conn.RSTPConfigRead.RSTPConfig(ctx)
	if err != nil || !config.Enabled || config.Protocol != "rstp" {
		t.Fatalf("RSTP configuration = %+v, %v", config, err)
	}
}

func TestOpenFixtureRejectsInvalidOptionalDiagnostics(t *testing.T) {
	dir, _ := copySampleFixture(t)
	if err := os.WriteFile(filepath.Join(dir, "swtPortCfgModel.json"), []byte(
		`{"success":true,"errorcode":0,"timeout":false,"data":{"jumbo":1500}}`), 0400); err != nil {
		t.Fatal(err)
	}
	conn, err := OpenFixture(t.Context(), dir)
	if err == nil {
		conn.Close()
		t.Fatal("accepted an invalid frame limit")
	}
}
