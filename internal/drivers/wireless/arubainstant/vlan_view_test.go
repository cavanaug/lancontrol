package arubainstant

import (
	"bytes"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switchcli"
)

const vlanProfilesFixture = `Wired Port Profiles
-------------------
Name         VLAN Mode  Allowed VLANs  Native VLAN  Admin Status  Role    Speed  Duplex  POE  In Use  Authentication Method  STP  Trusted
----         ---------  -------------  -----------  ------------  ----    -----  ------  ---  ------  ---------------------  ---  -------
uplink       Trunk      all            1            Down          uplink  auto   full    No   Yes     None                   No   No
camera       Access     all            42           Up            camera  auto   auto    No   Yes     None                   No   No
guest        Access     all            guest        Up            guest   auto   auto    No   Yes     None                   No   No
Port Profile Assignments
------------------------
Port  Profile Name
----  ------------
0     uplink
1     camera
2     guest
3     guest
4     guest
USB   guest`

const vlanConfigFixture = "version 8.13.2.0-8.13.2\nenet0-port-profile uplink\nenet1-port-profile camera"

const instantWiredProfilesFixture = `version 8.13.2.0-8.13.2
wired-port-profile uplink
 switchport-mode trunk
 allowed-vlan all
 native-vlan 1
wired-port-profile camera
 switchport-mode access
 allowed-vlan all
 native-vlan 42
wired-port-profile guest
 switchport-mode access
 allowed-vlan all
 native-vlan guest`

func TestStandaloneShowSwitchportReportsPortPolicy(t *testing.T) {
	for _, tt := range []struct {
		name, uplink, config, management, eth0, eth1 string
	}{
		{"redundant uplink defaults", instantUplinkFixture, vlanConfigFixture, "Uplink Vlan Current     :0\nUplink Vlan Provisioned :", "default uplink", "default uplink"},
		{"downlink access and tagged management", strings.Replace(instantUplinkFixture, "eth1  DOWN   WAN   Yes/Yes/No", "eth1  UP     LAN   No/No/No", 1), vlanConfigFixture, "Uplink Vlan Current     :20\nUplink Vlan Provisioned :20", "default uplink", "downlink profile"},
		{"explicit uplink profile", instantUplinkFixture, vlanConfigFixture + "\nuplink-enforce-wired-port-vlan-setting", "Uplink Vlan Current     :0\nUplink Vlan Provisioned :", "uplink profile configured", "uplink profile configured"},
		{"native VLAN overrides uplink enforcement", instantUplinkFixture, vlanConfigFixture + "\nenet-vlan 30\nuplink-enforce-wired-port-vlan-setting", "Uplink Vlan Current     :0\nUplink Vlan Provisioned :20", "uplink profile blocked by override", "uplink profile blocked by override"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := stock("Standalone")
			f.extra = map[string]string{"show wired-port-settings": vlanProfilesFixture, "show uplink status": tt.uplink, vlanPolicyConfigRead: tt.config, "show uplink-vlan": tt.management, instantWiredProfiles: instantWiredProfilesFixture}
			ap, err := qualify(t.Context(), f, true)
			if err != nil {
				t.Fatal(err)
			}
			defer ap.Close()
			conn := ap.WiredConnection()
			var out bytes.Buffer
			console := switchcli.NewLanConsole(conn, "fixture", nil, &out, nil)
			defer console.Close()
			if err := console.Execute(t.Context(), []string{"show", "interfaces", "switchport"}); err != nil {
				t.Fatal(err)
			}
			text := out.String()
			row := func(port string) string {
				for line := range strings.SplitSeq(text, "\n") {
					if strings.HasPrefix(line, port+" ") {
						return line
					}
				}
				return ""
			}
			header, _, _ := strings.Cut(text, "\n")
			if strings.Join(strings.Fields(header), " ") != "Port PVID Accepted frames Profile policy" ||
				!strings.Contains(row("eth0"), tt.eth0) || !strings.Contains(row("eth1"), tt.eth1) || !strings.Contains(row("eth1"), "42") || strings.Contains(text, "eth2") || strings.Contains(text, "USB") {
				t.Fatalf("unexpected physical VLAN policy:\n%s", text)
			}
			if strings.Contains(tt.management, "Current     :20") != strings.Contains(text, "Current: tagged VLAN 20") ||
				strings.Contains(tt.management, "Provisioned :20") != strings.Contains(text, "Provisioned: tagged VLAN 20") ||
				strings.Contains(tt.config, "enet-vlan 30") != strings.Contains(text, "30 (configured)") || conn.VLAN != nil || conn.PortVLAN != nil || conn.VLANWrite != nil {
				t.Fatalf("unexpected management VLAN or switch-membership capability:\n%s", text)
			}
			f.extra[vlanPolicyConfigRead] = strings.Replace(tt.config, "enet1-port-profile camera", "enet1-port-profile uplink", 1)
			out.Reset()
			if err := console.Execute(t.Context(), []string{"show", "interfaces", "switchport"}); err == nil || out.Len() != 0 {
				t.Fatal("inconsistent profile assignment was not rejected")
			}
			f.extra[vlanPolicyConfigRead] = tt.config
			f.extra[instantWiredProfiles] = strings.Replace(instantWiredProfilesFixture, "native-vlan 42", "native-vlan 43", 1)
			if err := console.Execute(t.Context(), []string{"show", "interfaces", "switchport"}); err == nil || out.Len() != 0 {
				t.Fatal("native configured profile and detail-table drift was not rejected")
			}
		})
	}
}
