package main

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/cavanaug/switchctl/internal/switches"
)

type liveCommand struct {
	name, alias string
	run         func(context.Context) error
}

func bindRead[S, T any](c *console, name string, service S,
	read func(S, context.Context) (T, error), show func(io.Writer, T) error,
) liveCommand {
	entry := liveCommand{name: name}
	if any(service) != nil {
		entry.run = func(ctx context.Context) error {
			var data T
			err := c.retryExpiredRead(ctx, func() error {
				var err error
				data, err = read(service, ctx)
				return err
			})
			if err != nil {
				return err
			}
			return show(c.out, data)
		}
	}
	return entry
}

func (c *console) liveCommands() []liveCommand {
	s := c.device.Services
	version := liveCommand{name: "show version", run: func(context.Context) error {
		id := c.device.Identity()
		_, err := fmt.Fprintf(c.out, "Model: %s\nHardware: %s\nFirmware: %s\nDriver: %s\n",
			id.Model, id.Hardware, id.Firmware, c.device.Family)
		if err == nil && id.Boot != "" {
			_, err = fmt.Fprintf(c.out, "Bootloader: %s\n", id.Boot)
		}
		if err == nil && c.device.Draft {
			_, err = fmt.Fprintln(c.out, "Qualification: draft")
		}
		return err
	}}
	vlan := bindRead(c, "show vlan", s.VLAN, switches.VLANReader.VLANs, showVLANs)
	vlan.alias = "show vlan brief"
	lldp := bindRead(c, "show lldp neighbors", s.LLDP, switches.LLDPReader.LLDPNeighbors, showNeighbors)
	lldp.alias = "show lldp"
	return []liveCommand{
		version, vlan, c.frontPanelCommand(), c.frontPanelVLANCommand(),
		bindRead(c, "show interfaces switchport", s.PortVLAN, switches.PortVLANReader.PortVLANs, showPortVLANs),
		bindRead(c, "show interfaces status", s.Status, switches.StatusReader.PortStatus, showPortStatus),
		bindRead(c, "show interfaces counters", s.Counters, switches.CounterReader.PortCounters, showPortCounters),
		bindRead(c, "show mac address-table", s.MAC, switches.MACReader.MACTable, showMAC),
		bindRead(c, "show spanning-tree", s.STP, switches.STPReader.SpanningTree, showSTP),
		bindRead(c, "show etherchannel summary", s.LAG, switches.LAGReader.LinkAggregation, showLAG),
		bindRead(c, "show ip igmp snooping", s.IGMP, switches.IGMPReader.IGMPSnooping, showIGMP),
		bindRead(c, "show ip interface", s.ManagementIPv4Read, switches.ManagementIPv4Reader.ManagementIPv4, showManagementIPv4),
		bindRead(c, "show loop-protection", s.Loop, switches.LoopReader.LoopProtection, showLoop),
		lldp,
		{name: "write memory"},
	}
}

func showNeighbors(out io.Writer, neighbors []switches.Neighbor) error {
	table := newTable(out, "Local port\tRemote system\tRemote port\tChassis ID")
	for _, neighbor := range neighbors {
		fmt.Fprintf(table, "%q\t%q\t%q\t%q\n",
			neighbor.LocalPort, neighbor.SystemName, neighbor.RemotePort, neighbor.ChassisID)
	}
	return table.Flush()
}

func (c *console) unsupported(command string) error {
	id := c.device.Identity()
	return fmt.Errorf("%s is not implemented for %s %s / %s", command, id.Model, id.Hardware, id.Firmware)
}

func (c *console) showCapabilities(includeProfile bool) error {
	if includeProfile {
		id := c.device.Identity()
		fmt.Fprintf(c.out, "%s %s — hardware %s / firmware %s — %s\n",
			id.Brand, id.Model, id.Hardware, id.Firmware, c.device.Family)
	}
	table := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(table, "Command\tAvailability")
	display := func(name string, available bool) {
		status := "not implemented"
		if available {
			status = "available"
		}
		fmt.Fprintf(table, "%s\t%s\n", name, status)
	}
	display("show capabilities", true)
	for _, entry := range c.liveCommands() {
		name := entry.name
		if entry.alias == "show vlan brief" {
			name += " [brief]"
		}
		display(name, entry.run != nil)
	}
	display("export config PATH", c.device.Backup != nil)
	display("configure session [NAME]", c.canConfigure())
	display("VLAN edits", c.device.VLANEdit != nil)
	display("Physical port VLAN/PVID edits", c.device.PortEdit != nil)
	display("Management IPv4 dry-run", c.device.ManagementIPv4Plan != nil)
	display("show session-config diffs", true)
	if c.configuring {
		for _, command := range c.configurationCommands() {
			display(command, true)
		}
	}
	return table.Flush()
}

func newTable(out io.Writer, header string) *tabwriter.Writer {
	table := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(table, header)
	return table
}

func showVLANs(out io.Writer, vlans []switches.VLAN) error {
	table := newTable(out, "VLAN\tName\tTagged\tUntagged")
	for _, vlan := range vlans {
		fmt.Fprintf(table, "%d\t%q\t%s\t%s\n", vlan.ID, vlan.Name,
			strings.Join(vlan.Tagged, ","), strings.Join(vlan.Untagged, ","))
	}
	return table.Flush()
}

func showPortVLANs(out io.Writer, ports []switches.PortVLAN) error {
	table := newTable(out, "Port\tPVID\tAccepted frames")
	for _, port := range ports {
		pvid := "-"
		if port.PVID != 0 {
			pvid = strconv.Itoa(port.PVID)
		}
		fmt.Fprintf(table, "%s\t%s\t%q\n", port.Port, pvid, port.Admission)
	}
	return table.Flush()
}

func showPortStatus(out io.Writer, ports []switches.PortStatus) error {
	table := newTable(out, "Port\tAdmin\tLink\tSpeed/Duplex\tNegotiated\tFlow control\tActive flow control")
	for _, port := range ports {
		link := ""
		if port.LinkUp != nil {
			link = "down"
			if *port.LinkUp {
				link = "up"
			}
		}
		fmt.Fprintf(table, "%s\t%q\t%q\t%q\t%q\t%q\t%q\n",
			port.Port, port.Admin, link, port.Speed, port.Negotiated, port.FlowControl, port.ActiveFlow)
	}
	return table.Flush()
}

func showPortCounters(out io.Writer, ports []switches.PortCounters) error {
	table := newTable(out, "Port\tLink\tTX good packets\tTX bad packets\tRX good packets\tRX bad packets")
	for _, port := range ports {
		fmt.Fprintf(table, "%s\t%q\t%d\t%d\t%d\t%d\n", port.Port, port.Link,
			port.TXGood, port.TXBad, port.RXGood, port.RXBad)
	}
	return table.Flush()
}

func showMAC(out io.Writer, entries []switches.MACEntry) error {
	table := newTable(out, "VLAN\tMAC address\tType\tPort")
	for _, entry := range entries {
		fmt.Fprintf(table, "%d\t%s\t%q\t%q\n", entry.VLAN, entry.Address, entry.Type, entry.Port)
	}
	return table.Flush()
}

func showSTP(out io.Writer, status switches.STPStatus) error {
	fmt.Fprintf(out, "Spanning tree: %s; version %q, priority %q\n", stateLabel(status.Enabled), status.Version, status.Priority)
	fmt.Fprintf(out, "Timers (seconds): hello %q, max age %q, forward delay %q\n", status.Hello, status.MaxAge, status.Forward)
	table := newTable(out, "Port\tState\tRole\tPath cost\tPriority\tP2P\tEdge")
	for _, port := range status.Ports {
		fmt.Fprintf(table, "%s\t%q\t%q\t%q\t%q\t%q\t%q\n",
			port.Port, port.State, port.Role, port.PathCost, port.Priority, port.P2P, port.Edge)
	}
	return table.Flush()
}

func showLAG(out io.Writer, groups []switches.LAG) error {
	if len(groups) == 0 {
		_, err := fmt.Fprintln(out, "No link aggregation groups configured.")
		return err
	}
	table := newTable(out, "Group\tMode\tMembers\tAggregated ports")
	for _, group := range groups {
		fmt.Fprintf(table, "%s\t%q\t%s\t%s\n", group.ID, group.Mode,
			strings.Join(group.Members, ","), strings.Join(group.ActiveMembers, ","))
	}
	return table.Flush()
}

func showIGMP(out io.Writer, status switches.IGMPStatus) error {
	fmt.Fprintf(out, "IGMP snooping: %s\n", stateLabel(status.Enabled))
	if status.GroupsUnavailable {
		_, err := fmt.Fprintln(out, "Multicast group membership is unavailable.")
		return err
	}
	table := newTable(out, "VLAN\tMulticast group\tPort")
	for _, group := range status.Groups {
		fmt.Fprintf(table, "%d\t%s\t%q\n", group.VLAN, group.Address, group.Port)
	}
	return table.Flush()
}

func showLoop(out io.Writer, status switches.LoopStatus) error {
	_, err := fmt.Fprintf(out, "Loop protection: %q\nDetection interval: %q\nRecovery time: %q\n",
		status.Mode, status.Interval, status.Recovery)
	return err
}

func stateLabel(enabled bool) string {
	if enabled {
		return "enabled"
	}
	return "disabled"
}
