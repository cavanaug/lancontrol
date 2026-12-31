package openwrt

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestIsolationReadUsesReportedBridgePortFlag(t *testing.T) {
	for _, tc := range []struct {
		name, lan1, port2 string
		lan1Known, want   bool
	}{
		{name: "enabled", lan1: " 1 -", port2: " 0 -", lan1Known: true, want: true},
		{name: "disabled", lan1: " 0 -", port2: " 1 -", lan1Known: true},
		{name: "missing attribute", lan1: " - -", port2: " 0 -"},
		{name: "unqualified read", lan1: "", port2: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const topology = "lan1 br-lan 1 1000 full"
			text := topology + tc.lan1 + "\nport2 br-lan 0 - -" + tc.port2 + "\nlan3 br-other 0 - -\n"
			bridge, ports, err := selectBridge(text, "br-lan")
			if err != nil {
				t.Fatal(err)
			}
			state, err := decodeInventory(bridge, ports, fixtureUCI, fixtureKernel)
			if err != nil {
				t.Fatal(err)
			}
			if len(state.Interfaces) != 2 || state.Interfaces[0].Port != "lan1" || state.Interfaces[1].Port != "port2" {
				t.Fatalf("unexpected interface inventory: %+v", state.Interfaces)
			}
			got := state.Interfaces[0].Isolated
			if (got != nil) != tc.lan1Known || (got != nil && *got != tc.want) {
				t.Fatalf("lan1 isolation = %v, want known=%t, value=%t", got, tc.lan1Known, tc.want)
			}
			got = state.Interfaces[1].Isolated
			if tc.port2 == "" && got != nil || tc.port2 != "" && (got == nil || *got != (tc.port2 == " 1 -")) {
				t.Fatalf("port2 isolation = %v for topology value %q", got, tc.port2)
			}
		})
	}
}

func TestIsolationReadRejectsInvalidTopologyValue(t *testing.T) {
	const text = "lan1 br-lan 1 1000 full 2 -\n"
	if _, _, err := selectBridge(text, "br-lan"); err == nil {
		t.Fatal("accepted a non-binary bridge port isolation value")
	}
}

func TestBridgeReadUsesExactStockIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, model, board, firmware string
		qualified                    bool
	}{
		{"stock build", "GL.iNet GL-MT6000", "glinet,gl-mt6000", "25.12.6 r33311-981c978eff", true},
		{"other build", "GL.iNet GL-MT6000", "glinet,gl-mt6000", "25.12.6 r33311-other", false},
		{"other model", "Other", "glinet,gl-mt6000", "25.12.6 r33311-981c978eff", false},
		{"other board", "GL.iNet GL-MT6000", "other,board", "25.12.6 r33311-981c978eff", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := switches.Identity{Brand: "OpenWrt", Model: tc.model, Hardware: tc.board, Firmware: tc.firmware}
			d := device{identity: id, verifiedOnly: true}
			if got := d.supportsGLMT6000(); got != tc.qualified {
				t.Fatalf("bridge read qualification = %t, want %t", got, tc.qualified)
			}
		})
	}
}

func TestStockTopologyReadsOnlyQualifiedDSABridgePorts(t *testing.T) {
	root := t.TempDir()
	write := func(name, value string) {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(value+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("br-lan/bridge/vlan_filtering", "1")
	write("br-no-vlans/bridge/vlan_filtering", "0")
	for _, port := range []struct {
		name, bridge, isolated string
		dsa                    bool
	}{
		{"lan1", "br-lan", "1", true},
		{"lan2", "br-lan", "0", true},
		{"lan3", "br-lan", "", true},
		{"lan4", "br-no-vlans", "1", true},
		{"lan6", "br-lan", "1", true},
		{"wlan0", "br-lan", "1", false},
	} {
		write(port.name+"/carrier", "0")
		write(port.name+"/flags", "0x1003")
		if port.dsa {
			write(port.name+"/lower_eth0/dsa/tagging", "mtk")
		}
		if port.isolated != "" {
			write(port.name+"/brport/isolated", port.isolated)
		}
		if err := os.Symlink(filepath.Join(root, port.bridge), filepath.Join(root, port.name, "master")); err != nil {
			t.Fatal(err)
		}
	}
	command := strings.ReplaceAll(stockTopologyCommand, "/sys/class/net", root)
	output, err := exec.Command("sh", "-c", command).CombinedOutput()
	if err != nil {
		t.Fatalf("topology command: %v: %s", err, output)
	}
	const want = `lan1 br-lan 0 - - 1 0x1003
lan2 br-lan 0 - - 0 0x1003
lan3 br-lan 0 - - - 0x1003
lan4 - 0 - - - -
lan6 br-lan 0 - - - -
`
	if string(output) != want {
		t.Fatalf("topology rows:\n%s\nwant:\n%s", output, want)
	}
}
