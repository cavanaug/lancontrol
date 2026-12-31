package switchcli

import (
	"context"
	"errors"
	"io"
	"slices"

	"github.com/cavanaug/lancontrol/internal/switches"
)

// lagPortStatusReader returns membership and physical status from the same live snapshot.
type lagPortStatusReader interface {
	LinkAggregationWithPortStatus(context.Context) ([]switches.LAG, []switches.PortStatus, error)
}

func (c *console) frontPanelLAGCommand() liveCommand {
	const name = visualCommand + " lagg"
	s := c.device.Services
	return bindRead(c, name, s.LAG, func(reader switches.LAGReader, ctx context.Context) (panelRead, error) {
		groups, ports, err := c.readPanelLAG(ctx, reader)
		if err != nil {
			return panelRead{}, err
		}

		// Descriptions enrich membership; a failed optional read must not hide it.
		var descriptions []switches.PortStatus
		if s.InterfaceDescRead != nil {
			rows, err := s.InterfaceDescRead.InterfaceDescriptions(ctx)
			if errors.Is(err, switches.ErrSessionExpired) {
				return panelRead{}, err
			}
			if err == nil {
				descriptions = rows
			}
		}

		view := c.frontPanelDirections(ctx, ports)
		_ = c.readFrontPanelPoE(ctx, &view)
		view.setLAGs(groups, descriptions)
		return panelRead{ports: ports, view: view}, ctx.Err()
	}, func(out io.Writer, data panelRead) error {
		return c.showFrontPanel(out, data.ports, data.view)
	})
}

func (c *console) readPanelLAG(ctx context.Context, reader switches.LAGReader) ([]switches.LAG, []switches.PortStatus, error) {
	if combined, ok := reader.(lagPortStatusReader); ok && c.device.Services.Status != nil {
		return combined.LinkAggregationWithPortStatus(ctx)
	}
	groups, err := reader.LinkAggregation(ctx)
	if err != nil {
		return nil, nil, err
	}
	if readPorts := c.frontPanelPortReader(); readPorts != nil {
		ports, err := readPorts(ctx)
		if errors.Is(err, switches.ErrSessionExpired) {
			return nil, nil, err
		}
		if err == nil {
			return groups, ports, nil
		}
	}
	return groups, nil, nil
}

func (view *panelView) setLAGs(groups []switches.LAG, descriptions []switches.PortStatus) {
	byPort := make(map[string]string, len(descriptions))
	for _, row := range descriptions {
		if row.Description != nil {
			byPort[row.Port] = panelLegendText(*row.Description)
		}
	}
	view.lagMembers = make(map[string]string)
	view.lagDescriptions = make(map[string]string, len(groups))
	for _, group := range groups {
		if group.ID == "" || panelText(group.ID) != group.ID || len(group.Members) == 0 {
			continue
		}
		logicalPort := group.LogicalPort
		if logicalPort == "" {
			logicalPort = group.ID
		}
		view.lagDescriptions[group.ID] = byPort[logicalPort]
		for _, member := range group.Members {
			if member == "" {
				continue
			}
			if assigned, ok := view.lagMembers[member]; ok && assigned != group.ID {
				view.lagMembers[member] = "" // Conflicting membership cannot label a jack.
			} else {
				view.lagMembers[member] = group.ID
			}
		}
	}
}

func panelLAGLegend(descriptions map[string]string) []string {
	ids := make([]string, 0, len(descriptions))
	for id := range descriptions {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, comparePanelIDs)
	legend := make([]string, 0, len(ids))
	for _, id := range ids {
		entry := id
		if description := descriptions[id]; description != "" {
			entry += ": " + description
		}
		legend = append(legend, entry)
	}
	return legend
}
