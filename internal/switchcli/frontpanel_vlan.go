package switchcli

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const (
	panelNoUntagged       = "none"
	panelMultipleUntagged = "++++"
)

func (c *console) frontPanelVLANCommand(all bool) liveCommand {
	name := visualCommand + " vlan"
	if all {
		name += " all"
	}
	s := c.device.Services
	var readInventory func(context.Context) (switches.Inventory, error)
	switch {
	case s.VLAN != nil && s.PortVLAN != nil:
		// The physical VLAN view does not need aggregate diagnostics.
		readInventory = func(ctx context.Context) (switches.Inventory, error) {
			vlans, err := s.VLAN.VLANs(ctx)
			if err != nil {
				return switches.Inventory{}, err
			}
			ports, err := s.PortVLAN.PortVLANs(ctx)
			if err != nil {
				return switches.Inventory{}, err
			}
			interfaces := make([]switches.Interface, 0, len(ports))
			for _, port := range ports {
				interfaces = append(interfaces, switches.InterfaceFromPort(port, switches.PortStatus{}))
			}
			return switches.Inventory{VLANs: vlans, Interfaces: interfaces}, nil
		}
	case s.Inventory != nil:
		readInventory = s.Inventory.Inventory
	default:
		return liveCommand{name: name}
	}
	type vlanPanel struct {
		ports []switches.PortStatus
		view  panelView
	}
	return bindRead(c, name, readInventory, func(read func(context.Context) (switches.Inventory, error), ctx context.Context) (vlanPanel, error) {
		inventory, err := read(ctx)
		if err != nil {
			return vlanPanel{}, err
		}
		ports := panelInventoryPorts(inventory.Interfaces)
		if s.Status != nil {
			// Speed and module data live in the status service. If that
			// fails, the inventory still supplies the VLAN view.
			rows, err := s.Status.PortStatus(ctx)
			if err == nil {
				status := make(map[string]switches.PortStatus, len(rows))
				for _, row := range rows {
					status[row.Port] = row
				}
				for i, port := range ports {
					if row, ok := status[port.Port]; ok {
						if row.Description == nil {
							row.Description = port.Description
						}
						ports[i] = row
					}
				}
			}
		}
		view := c.frontPanelDirections(ctx, ports)
		_ = c.readFrontPanelPoE(ctx, &view)
		if err := ctx.Err(); err != nil {
			return vlanPanel{}, err
		}
		err = view.setVLANs(inventory, all)
		return vlanPanel{ports: ports, view: view}, err
	}, func(out io.Writer, data vlanPanel) error {
		return c.showFrontPanel(out, data.ports, data.view)
	})
}

func (view *panelView) setVLANs(inventory switches.Inventory, all bool) error {
	view.untagged = make(map[string]string, len(inventory.Interfaces))
	view.vlanNames = make(map[int]string, len(inventory.VLANs))
	if all {
		view.tagged = make(map[string][]int)
	}
	for _, port := range inventory.Interfaces {
		view.untagged[port.Port] = panelNoUntagged
	}
	for _, vlan := range inventory.VLANs {
		if vlan.ID < 1 || vlan.ID > 4094 {
			return fmt.Errorf("cannot display invalid VLAN ID %d", vlan.ID)
		}
		name := panelLegendText(vlan.Name)
		if name == "" {
			name = "(unnamed)"
		}
		view.vlanNames[vlan.ID] = name
		id := strconv.Itoa(vlan.ID)
		for _, port := range vlan.Untagged {
			switch view.untagged[port] {
			case "", panelNoUntagged, id:
				view.untagged[port] = id
			default:
				view.untagged[port] = panelMultipleUntagged
			}
		}
		if all {
			for _, port := range vlan.Tagged {
				view.tagged[port] = append(view.tagged[port], vlan.ID)
			}
		}
	}
	for port, tags := range view.tagged {
		slices.Sort(tags)
		view.tagged[port] = slices.Compact(tags)
	}
	return nil
}

func drawPanelTaggedRow(columns []panelColumn, row int, upward, color bool) []string {
	count := 0
	for _, column := range columns {
		jack := column.jacks[row]
		if jack.latchDown == upward {
			count = max(count, len(jack.tagged))
		}
	}
	if count == 0 {
		return nil
	}
	lines := make([]strings.Builder, count+1)
	edge := panelPaint("│", panelRim, panelMutedFill, color)
	capGlyph := "╰────╯"
	if upward {
		capGlyph = "╭────╮"
	}
	endCap := panelPaint(capGlyph, panelRim, panelMutedFill, color)
	for i, column := range columns {
		width := column.width()
		left, right := panelJackMargins(width, panelJackWidth, color)
		gutter := panelPaint(strings.Repeat(" ", column.gutter(i)), "", panelChassis, color)
		blank := panelPaint(strings.Repeat(" ", width), "", panelChassis, color)
		var tags []int
		if jack := column.jacks[row]; jack.latchDown == upward {
			tags = jack.tagged
		}
		for j := range lines {
			lines[j].WriteString(gutter)
			switch {
			case j < len(tags):
				index := j
				if upward {
					// Rows are reversed below; keep IDs ascending on screen.
					index = len(tags) - 1 - j
				}
				text := panelCenter(strconv.Itoa(tags[index]), panelJackWidth-2)
				lines[j].WriteString(left + edge + panelPaint(text, "", panelMutedFill, color) + edge + right)
			case j == len(tags) && len(tags) != 0:
				lines[j].WriteString(left + endCap + right)
			default:
				lines[j].WriteString(blank)
			}
		}
	}
	result := make([]string, len(lines))
	for i := range lines {
		result[i] = lines[i].String()
	}
	if upward {
		slices.Reverse(result)
	}
	return result
}
