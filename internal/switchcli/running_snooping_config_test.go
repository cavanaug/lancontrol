package switchcli

import (
	"bytes"
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestRunningSnoopingConfigRoundTripsThroughEditors(t *testing.T) {
	on, off, suppression := true, false, 5
	igmp := runningSnoopingIGMPFixture{switches.MulticastSnoopingConfig{
		Global: switches.MulticastSnoopingGlobal{
			Enabled: false, ReportSuppression: &suppression, Mode: "ip", ValidateIPv4Headers: &on,
		},
		VLANs: []switches.MulticastSnoopingVLAN{
			{ID: 10, Enabled: true, Version: 2},
			{ID: 20, Enabled: false, Version: 3},
		},
	}}
	dhcp := &snoopingConsoleFixture{config: switches.DHCPSnoopingConfig{
		Global: switches.DHCPSnoopingGlobal{Enabled: true, MACVerify: true},
		VLANs:  []switches.DHCPSnoopingVLAN{{ID: 10, Enabled: false}, {ID: 20, Enabled: true}},
		Ports:  []switches.DHCPSnoopingPort{{Port: "9", Trusted: true}},
	}}
	dai := &advancedDAITestDevice{baseline: switches.DAI{
		VLANs:      []int{20},
		Ports:      []switches.DAIPort{{Port: "1", Trusted: true}, {Port: "2", Trusted: false}},
		Validation: switches.DAIValidation{SourceMAC: true},
	}}
	services := switches.Services{
		IGMPConfigRead: igmp, IGMPConfigWrite: dhcp, IGMPVLANWrite: true,
		DHCPConfigRead: dhcp, DHCPConfigWrite: dhcp,
		DAIRead: dai, DAIWrite: dai,
	}
	got := renderRunningSnoopingFixture(t, services)
	want := `!
no ip igmp snooping
ip igmp snooping vlan 10
no ip igmp snooping vlan 20
ip dhcp snooping
no ip dhcp snooping vlan 10
ip dhcp snooping vlan 20
ip arp inspection vlan 20
!
interface 1
   ip arp inspection trust
!
interface 2
   no ip arp inspection trust
!
end
`
	if got != want {
		t.Fatalf("running snooping config:\n%s\nwant:\n%s", got, want)
	}

	var mutations []switches.Mutation
	var port string
	for _, line := range strings.Split(got, "\n") {
		words := strings.Fields(line)
		if len(words) == 0 || words[0] == "!" || words[0] == "end" {
			continue
		}
		if words[0] == "interface" {
			port = words[1]
			continue
		}
		intent, handled, err := parseSnoopingCommand(port, words)
		if !handled && err == nil {
			intent, handled, err = parseAdvancedCommand(port, words)
		}
		if !handled || err != nil {
			t.Fatalf("editor could not parse %q (interface %q): %v", line, port, err)
		}
		mutations = append(mutations, intent)
	}
	wantMutations := []switches.Mutation{
		{Resource: "igmp_config", Action: "update", IGMPConfig: &switches.MulticastSnoopingIntent{
			Global: &switches.MulticastSnoopingGlobalIntent{Enabled: &off},
		}},
		{Resource: "igmp_config", Action: "update", IGMPConfig: &switches.MulticastSnoopingIntent{
			VLAN: &switches.MulticastSnoopingVLANIntent{ID: 10, Enabled: &on},
		}},
		{Resource: "igmp_config", Action: "update", IGMPConfig: &switches.MulticastSnoopingIntent{
			VLAN: &switches.MulticastSnoopingVLANIntent{ID: 20, Enabled: &off},
		}},
		{Resource: "dhcp_snooping", Action: "update", DHCPSnooping: &switches.DHCPSnoopingIntent{
			Global: &switches.DHCPSnoopingGlobalIntent{Enabled: &on},
		}},
		{Resource: "dhcp_snooping", Action: "update", DHCPSnooping: &switches.DHCPSnoopingIntent{
			VLAN: &switches.DHCPSnoopingVLANIntent{ID: 10, Enabled: &off},
		}},
		{Resource: "dhcp_snooping", Action: "update", DHCPSnooping: &switches.DHCPSnoopingIntent{
			VLAN: &switches.DHCPSnoopingVLANIntent{ID: 20, Enabled: &on},
		}},
		{Resource: "arp_inspection", Action: "update", DAI: &switches.DAIIntent{
			VLAN: &switches.DAIVLANIntent{ID: 20, Enabled: &on},
		}},
		{Resource: "arp_inspection", Action: "update", DAI: &switches.DAIIntent{
			Port: &switches.DAIPortIntent{Port: "1", Trusted: &on},
		}},
		{Resource: "arp_inspection", Action: "update", DAI: &switches.DAIIntent{
			Port: &switches.DAIPortIntent{Port: "2", Trusted: &off},
		}},
	}
	for i, want := range wantMutations {
		if !reflect.DeepEqual(mutations[i], want) {
			t.Errorf("editor parsed the wrong intent for line %d: %#v; want %#v", i, mutations[i], want)
		}
	}
}

func TestRunningSnoopingConfigOmitsUnqualifiedScopes(t *testing.T) {
	igmp := runningSnoopingIGMPFixture{switches.MulticastSnoopingConfig{
		Global: switches.MulticastSnoopingGlobal{Enabled: true},
		VLANs:  []switches.MulticastSnoopingVLAN{{ID: 10, Enabled: true}},
	}}
	dhcp := &snoopingConsoleFixture{}
	dai := &advancedDAITestDevice{}
	for _, tt := range []struct {
		name        string
		writable    bool
		vlanWrite   bool
		unavailable bool
		want        string
	}{
		{name: "read only", want: "!\nend\n"},
		{name: "global only", writable: true, want: "!\nip igmp snooping\n!\nend\n"},
		{name: "VLAN data unavailable", writable: true, vlanWrite: true, unavailable: true, want: "!\nip igmp snooping\n!\nend\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			igmp.config.VLANsUnavailable = tt.unavailable
			services := switches.Services{
				IGMPConfigRead: igmp, IGMPVLANWrite: tt.vlanWrite,
				DHCPConfigRead: dhcp, DAIRead: dai,
			}
			if tt.writable {
				services.IGMPConfigWrite = dhcp
			}
			if got := renderRunningSnoopingFixture(t, services); got != tt.want {
				t.Errorf("running snooping config = %q; want %q", got, tt.want)
			}
		})
	}
}

func renderRunningSnoopingFixture(t *testing.T, s switches.Services) string {
	t.Helper()
	var view configurationView
	for _, read := range runningSnoopingConfigSources(s) {
		if read != nil {
			if err := read(t.Context(), &view); err != nil {
				t.Fatal(err)
			}
		}
	}
	var out bytes.Buffer
	if err := view.show(&out, "", ""); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

type runningSnoopingIGMPFixture struct {
	config switches.MulticastSnoopingConfig
}

func (f runningSnoopingIGMPFixture) IGMPConfig(context.Context) (switches.MulticastSnoopingConfig, error) {
	return f.config, nil
}
