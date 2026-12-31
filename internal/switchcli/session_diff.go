package switchcli

import (
	"fmt"
	"strings"

	"github.com/cavanaug/lancontrol/internal/display"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func formatSessionDiff(delta switches.Change) string {
	var before, after []string
	var note string
	switch {
	case delta.AfterSettings != nil:
		before, after = *delta.BeforeSettings, *delta.AfterSettings
	case delta.AfterStormControl != nil:
		before = stormControlLines(*delta.BeforeStormControl)
		after = stormControlLines(*delta.AfterStormControl)
	case delta.AfterPortQoS != nil:
		before = portQoSLines(*delta.BeforePortQoS)
		after = portQoSLines(*delta.AfterPortQoS)
	case delta.AfterLLDP != nil:
		before = lldpConfigLines(*delta.BeforeLLDP)
		after = lldpConfigLines(*delta.AfterLLDP)
	case delta.AfterManagementIPv4 != nil:
		original, proposed := delta.BeforeManagementIPv4, delta.AfterManagementIPv4
		before = managementIPv4Lines(original)
		after = managementIPv4Lines(proposed)
		if original.Mode != proposed.Mode || (proposed.Configured != nil &&
			(original.Configured == nil || *original.Configured != *proposed.Configured)) {
			note = "Address or route changes may interrupt management access."
		}
	case delta.BeforePort != nil:
		before = portConfigLines(delta.BeforePort)
		after = portConfigLines(delta.AfterPort)
	default:
		before = vlanConfigLines(delta.BeforeVLAN)
		after = vlanConfigLines(delta.AfterVLAN)
	}
	var diff strings.Builder
	fmt.Fprintln(&diff, "--- running-config\n+++ session-config")
	for len(before) > 0 && len(after) > 0 && before[0] == after[0] {
		fmt.Fprintln(&diff, " "+before[0])
		before, after = before[1:], after[1:]
	}
	commonSuffix := len(after)
	for len(before) > 0 && commonSuffix > 0 && before[len(before)-1] == after[commonSuffix-1] {
		before = before[:len(before)-1]
		commonSuffix--
	}
	for _, line := range before {
		fmt.Fprintln(&diff, "-"+line)
	}
	for _, line := range after[:commonSuffix] {
		fmt.Fprintln(&diff, "+"+line)
	}
	for _, line := range after[commonSuffix:] {
		fmt.Fprintln(&diff, " "+line)
	}
	if note != "" {
		fmt.Fprintln(&diff, note)
	}
	return strings.TrimSuffix(diff.String(), "\n")
}

func vlanConfigLines(vlan *switches.VLAN) []string {
	if vlan == nil {
		return nil
	}
	lines := []string{fmt.Sprintf("vlan %d", vlan.ID)}
	if vlan.Name != "" {
		lines = append(lines, " name "+sessionDisplayValue(vlan.Name))
	}
	if len(vlan.Tagged) != 0 {
		lines = append(lines, " tagged ports "+sessionDisplayValue(strings.Join(vlan.Tagged, ",")))
	}
	if len(vlan.Untagged) != 0 {
		lines = append(lines, " ! untagged members: "+sessionDisplayValue(strings.Join(vlan.Untagged, ",")))
	}
	return lines
}

func portConfigLines(port *switches.PortVLAN) []string {
	lines := []string{"interface " + sessionDisplayValue(port.Port), fmt.Sprintf(" switchport pvid %d", port.PVID)}
	if port.Admission != "" {
		admission := switches.NormalizeAdmission(port.Admission)
		if admission == "" {
			admission = sessionDisplayValue(port.Admission)
		}
		lines = append(lines, " switchport accept-frame "+admission)
	}
	if port.Isolated != nil {
		isolation := " no switchport isolated"
		if *port.Isolated {
			isolation = " switchport isolated"
		}
		lines = append(lines, isolation)
	}
	return lines
}

func sessionDisplayValue(text string) string {
	return display.Value(text)
}
