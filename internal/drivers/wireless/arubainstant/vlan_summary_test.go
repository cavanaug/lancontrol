package arubainstant

import (
	"bytes"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switchcli"
	"github.com/cavanaug/lancontrol/internal/switchclient"
)

const instantDatapathPortsFixture = `8    bond0  2     1     0/0 106  1500  100  100  FTQBW
11   eth1   1     42    0/0 106  1500  100  100  B`

const instantDatapathVLANsFixture = `Datapath VLAN Table Entries
---------------------------
Flags: N - Nat Inside, M - Route Multicast, R - Routing
S - Snoop MLD, G - Snoop IGMP, P - Proxy IGMP
O - Nat Outside, I - Internet SNAT, T - Tunnel SNAT, L - Split Tunnel
VLAN  Flags   Ports
----  ------  -----
1     TR       dev8
1     TR       dev24
42    TR       dev8
42    R        dev11
3333  IR       dev23`

const instantNamedVLANsFixture = `Vlan Mapping Table
------------------
VLAN Name  VLAN ID
---------  -------
Cameras    42
Parking    80`

const instantNamedVLANConfigFixture = "version 8.13.2.0-8.13.2\nvlan-name Cameras\nvlan-name Parking\nvlan Cameras 42\nvlan Parking 80"

func TestInstantRunningVLANNamesFollowNativeConfig(t *testing.T) {
	f := stock("Standalone")
	f.version += "\nAP uptime is 17 seconds"
	f.extra = map[string]string{
		instantSystemName:       "name fixture-ap",
		instantNTPPeers:         "",
		instantNTPStatus:        instantNTPStatusFixture,
		instantSyslogCollectors: instantSyslogVersion,
		instantRunningVLANs:     instantNamedVLANConfigFixture,
	}
	ap, err := qualify(t.Context(), f, true)
	if err != nil {
		t.Fatal(err)
	}
	defer ap.Close()
	var out bytes.Buffer
	conn := ap.WiredConnection()
	client := switchclient.BindConnection(conn)
	console := switchcli.NewLanConsole(conn, "fixture", nil, &out, nil)
	defer console.Close()
	for _, name := range []string{"Cameras", "Sensors"} {
		f.extra[instantRunningVLANs] = instantSyslogVersion + "\nvlan-name " + name + "\nvlan-name Parking\nvlan " + name + " 42\nvlan Parking 80"
		f.extra[instantRunningWired] = f.extra[instantRunningVLANs]
		out.Reset()
		if err := console.Execute(t.Context(), []string{"show", "running-config"}); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), "vlan 42\n   name "+name+"\n") || !strings.Contains(out.String(), "vlan 80\n   name Parking\n") || strings.Contains(out.String(), "vlan 1\n") || strings.Contains(out.String(), "switchport") {
			t.Fatalf("incorrect VLAN configuration:\n%s", &out)
		}
		rows, err := client.VLANDefinitions(t.Context())
		if err != nil || len(rows) != 2 || rows[0].ID != 42 || rows[0].Name != name || rows[1].ID != 80 || rows[1].Name != "Parking" {
			t.Fatalf("incorrect API VLAN definitions: %+v, %v", rows, err)
		}
	}
}

func TestStandaloneShowVLANUsesEOSColumnsAndNativeMembers(t *testing.T) {
	f := stock("Standalone")
	f.extra = map[string]string{
		instantWiredDatapath:    instantDatapathPortsFixture,
		"show datapath vlan":    instantDatapathVLANsFixture,
		"show vlan":             instantNamedVLANsFixture,
		instantRunningVLANs:     instantNamedVLANConfigFixture,
		"show uplink status":    instantUplinkFixture,
		"show uplink-vlan":      "Uplink Vlan Current :0\nUplink Vlan Provisioned :",
		instantUplinkVLANConfig: "version 8.13.2.0-8.13.2",
		showNetwork:             exampleNetworks,
		instantMPSKInventory: `wlan access-rule private-iot
 vlan 40
wlan access-rule private-guest
 vlan 50
wlan access-rule private-work
 vlan 70
wlan ssid-profile secure
 essid Test Lab
 opmode mpsk-local
 mpsk-local private
wlan mpsk-local private
 mpsk-local-passphrase k1 0123456789abcdef0123456789abcdef0123456789abcdef private-iot
 mpsk-local-passphrase k2 0123456789abcdef0123456789abcdef0123456789abcdef private-guest
 mpsk-local-passphrase k3 0123456789abcdef0123456789abcdef0123456789abcdef private-work`,
	}
	ap, err := qualify(t.Context(), f, true)
	if err != nil {
		t.Fatal(err)
	}
	defer ap.Close()
	var out bytes.Buffer
	conn := ap.WiredConnection()
	console := switchcli.NewLanConsole(conn, "fixture", nil, &out, nil)
	defer console.Close()
	if err := console.Execute(t.Context(), []string{"show", "vlan"}); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	want := []string{"VLAN Name Status Ports Tagging", "1 active eth0 eth0 untagged", "40 - eth0 eth0 tagged (configured)", "42 Cameras active eth0, eth1 eth0 tagged", "50 - eth0 eth0 tagged (configured)", "70 - eth0 eth0 tagged (configured)", "80 Parking -"}
	if len(lines) != len(want) || conn.VLAN != nil || conn.PortVLAN != nil || conn.VLANWrite != nil {
		t.Fatalf("unexpected summary or membership capability:\n%s", &out)
	}
	for i, line := range lines {
		if strings.Join(strings.Fields(line), " ") != want[i] {
			t.Fatalf("line %d: got %q, want %q", i, line, want[i])
		}
	}
	f.extra["show vlan"] = strings.Replace(instantNamedVLANsFixture, "Cameras", "Different", 1)
	out.Reset()
	if err := console.Execute(t.Context(), []string{"show", "vlan"}); err == nil || out.Len() != 0 {
		t.Fatal("VLAN table and running name drift was silently accepted")
	}
	f.extra["show vlan"] = instantNamedVLANsFixture
	for _, tc := range []struct {
		name, uplink, overrides, port string
	}{
		{"enforced wired profile", instantUplinkFixture, "\nuplink-enforce-wired-port-vlan-setting", "eth0"},
		{"Ethernet VLAN override", instantUplinkFixture, "\nenet-vlan 1", "eth0"},
		{"ambiguous physical member", strings.Replace(instantUplinkFixture, "eth1  DOWN   WAN   Yes/Yes/No", "eth1  UP   WAN   Yes/Yes/Yes", 1), "", "uplink bond"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out.Reset()
			f.extra["show uplink status"] = tc.uplink
			f.extra[instantUplinkVLANConfig] = "version 8.13.2.0-8.13.2" + tc.overrides
			if err := console.Execute(t.Context(), []string{"show", "vlan"}); err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSpace(out.String()), "\n")
			if len(lines) != 4 || strings.Join(strings.Fields(lines[1]), " ") != "1 active "+tc.port || strings.Contains(out.String(), "Tagging") || strings.Contains(out.String(), "bond0") {
				t.Fatalf("unverified uplink details were displayed:\n%s", &out)
			}
		})
	}
	f.extra["show datapath vlan"] = strings.Replace(instantDatapathVLANsFixture, "42    TR       dev8", "42    TR       dev9", 1)
	out.Reset()
	if err := console.Execute(t.Context(), []string{"show", "vlan"}); err == nil || out.Len() != 0 {
		t.Fatal("incomplete wired datapath returned a partial summary")
	}
}
