package switchcli

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func runningSnoopingConfigSources(s switches.Services) []runningConfigRead {
	var reads []runningConfigRead
	if s.IGMPConfigWrite != nil {
		reads = append(reads, runningConfigSource("IGMP snooping configuration", s.IGMPConfigRead,
			switches.IGMPConfigReader.IGMPConfig, func(view *configurationView, cfg switches.MulticastSnoopingConfig) {
				view.addIGMPSnooping(cfg, s.IGMPVLANWrite)
			}))
	}
	if s.DHCPConfigWrite != nil {
		reads = append(reads, runningConfigSource("DHCP snooping configuration", s.DHCPConfigRead,
			switches.DHCPSnoopingConfigReader.DHCPSnoopingConfig, (*configurationView).addDHCPSnooping))
	}
	if s.DAIWrite != nil {
		reads = append(reads, runningConfigSource("ARP inspection configuration", s.DAIRead,
			switches.DAIReader.DAI, (*configurationView).addARPInspection))
	}
	return reads
}

func (c *configurationView) addIGMPSnooping(cfg switches.MulticastSnoopingConfig, vlanWritable bool) {
	c.globals = append(c.globals, snoopingToggle(igmpSnoopingCommand, cfg.Global.Enabled))
	if !vlanWritable || cfg.VLANsUnavailable {
		return
	}
	for _, vlan := range slices.SortedFunc(slices.Values(cfg.VLANs), func(a, b switches.MulticastSnoopingVLAN) int {
		return cmp.Compare(a.ID, b.ID)
	}) {
		c.addSnoopingVLAN(igmpSnoopingCommand, vlan.ID, vlan.Enabled)
	}
}

func (c *configurationView) addDHCPSnooping(cfg switches.DHCPSnoopingConfig) {
	c.globals = append(c.globals, snoopingToggle(dhcpSnoopingCommand, cfg.Global.Enabled))
	for _, vlan := range slices.SortedFunc(slices.Values(cfg.VLANs), func(a, b switches.DHCPSnoopingVLAN) int {
		return cmp.Compare(a.ID, b.ID)
	}) {
		c.addSnoopingVLAN(dhcpSnoopingCommand, vlan.ID, vlan.Enabled)
	}
}

func (c *configurationView) addARPInspection(cfg switches.DAI) {
	const command = "ip arp inspection"
	// The native reader returns the enabled VLAN IDs, not a row per VLAN.
	for _, id := range slices.Sorted(slices.Values(cfg.VLANs)) {
		c.addSnoopingVLAN(command, id, true)
	}
	for _, row := range cfg.Ports {
		if eosNameToken(row.Port) {
			c.addInterfaceCommands(row.Port, snoopingToggle(command+" trust", row.Trusted))
		}
	}
}

func (c *configurationView) addSnoopingVLAN(command string, id int, enabled bool) {
	if id >= 1 && id <= 4094 {
		c.globals = append(c.globals, snoopingToggle(fmt.Sprintf("%s vlan %d", command, id), enabled))
	}
}
