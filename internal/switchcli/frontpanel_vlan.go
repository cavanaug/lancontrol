package switchcli

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode"

	"github.com/cavanaug/switchctl/internal/switches"
)

const panelMultipleUntagged = "++++"

func (c *console) frontPanelVLANCommand() liveCommand {
	const name = visualCommand + " vlan"
	s := c.device.Services
	show := func(out io.Writer, inventory switches.Inventory) error {
		ports := panelInventoryPorts(inventory.Interfaces)
		labels := make(map[string]string, len(ports))
		names := make(map[int]string, len(inventory.VLANs))
		for _, port := range ports {
			labels[port.Port] = "—"
		}
		for _, vlan := range inventory.VLANs {
			if vlan.ID < 1 || vlan.ID > 4094 {
				return fmt.Errorf("cannot display invalid VLAN ID %d", vlan.ID)
			}
			name := strings.TrimSpace(strings.Map(func(r rune) rune {
				if !unicode.IsPrint(r) {
					return -1
				}
				return r
			}, vlan.Name))
			if name == "" {
				name = "(unnamed)"
			}
			names[vlan.ID] = name
			id := strconv.Itoa(vlan.ID)
			for _, port := range vlan.Untagged {
				switch labels[port] {
				case "", "—", id:
					labels[port] = id
				default:
					labels[port] = panelMultipleUntagged
				}
			}
		}
		return c.showFrontPanel(out, ports, panelView{untagged: labels, vlanNames: names})
	}
	if s.Inventory != nil {
		return bindRead(c, name, s.Inventory, switches.InventoryReader.Inventory, show)
	}
	if s.PortVLAN == nil {
		return liveCommand{name: name}
	}
	return bindRead(c, name, s.VLAN, func(reader switches.VLANReader, ctx context.Context) (switches.Inventory, error) {
		vlans, err := reader.VLANs(ctx)
		if err != nil {
			return switches.Inventory{}, err
		}
		ports, err := s.PortVLAN.PortVLANs(ctx)
		if err != nil {
			return switches.Inventory{}, err
		}
		status := make(map[string]switches.PortStatus)
		if s.Status != nil {
			// Link colors are optional; keep the VLAN view if status cannot be read.
			rows, err := s.Status.PortStatus(ctx)
			if err == nil {
				for _, row := range rows {
					status[row.Port] = row
				}
			} else if ctx.Err() != nil {
				return switches.Inventory{}, ctx.Err()
			}
		}
		interfaces := make([]switches.Interface, 0, len(ports))
		for _, port := range ports {
			interfaces = append(interfaces, switches.InterfaceFromPort(port, status[port.Port]))
		}
		return switches.Inventory{VLANs: vlans, Interfaces: interfaces}, nil
	}, show)
}
