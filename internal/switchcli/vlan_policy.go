package switchcli

import (
	"fmt"
	"io"

	"github.com/cavanaug/lancontrol/internal/shellio"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func showVLANPolicy(out io.Writer, policy switches.VLANPolicy) error {
	table := shellio.NewTable(out, "Port", "PVID", "Accepted frames", "Profile policy")
	table.Column(1, shellio.Number)
	for _, port := range policy.Ports {
		profile := fmt.Sprintf("%s; %s: %s, VLAN %s", port.Source, port.Profile, port.Mode, port.Native)
		if port.Mode == "trunk" {
			profile += ", allowed " + port.Allowed
		}
		table.Row(port.Port, "-", "-", profile)
	}
	if err := table.Flush(); err != nil {
		return err
	}
	managementVLAN := func(n int) string {
		if n == 0 {
			return "untagged"
		}
		return fmt.Sprintf("tagged VLAN %d", n)
	}
	provisioned := "not set"
	if policy.ProvisionedManagementVLAN != nil {
		provisioned = managementVLAN(*policy.ProvisionedManagementVLAN)
	}
	source := "default"
	if policy.DefaultUplinkVLANIsSet {
		source = "configured"
	}
	_, err := fmt.Fprintf(out, "\nEthernet VLAN setting (enet-vlan): %d (%s)\nManagement uplink VLAN - Current: %s; Provisioned: %s\n",
		policy.DefaultUplinkVLAN, source, managementVLAN(policy.CurrentManagementVLAN), provisioned)
	return err
}
