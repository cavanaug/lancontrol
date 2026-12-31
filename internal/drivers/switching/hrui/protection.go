package hrui

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func (d *Device) checkWritePorts(ctx context.Context, affected []string) error {
	trunks, err := d.LinkAggregation(ctx)
	if err != nil {
		return err
	}
	if len(trunks) != 0 {
		return fmt.Errorf("%w: physical port edits require an empty link aggregation table", switches.ErrConflict)
	}

	ports, err := d.PortStatus(ctx)
	if err != nil {
		return err
	}
	known := map[string]bool{}
	for _, port := range ports {
		known[port.Port] = port.LinkUp != nil
	}
	for _, port := range affected {
		if !known[port] {
			return fmt.Errorf("%w: port %s link state is unknown", switches.ErrConflict, port)
		}
	}
	return nil
}

// Affected ports must not carry the management session when the action can
// interfere with traffic and firmware cannot identify its in-band path.
func (d *Device) topologyWritePorts(ctx context.Context, affected []string, requireDown bool) ([]switches.PortStatus, error) {
	trunks, err := d.LinkAggregation(ctx)
	if err != nil {
		return nil, err
	}
	if len(trunks) != 0 {
		return nil, fmt.Errorf("%w: topology changes require an empty link aggregation table", switches.ErrConflict)
	}
	status, err := d.PortStatus(ctx)
	if err != nil {
		return nil, err
	}
	var config []switches.PortStatus
	for _, port := range status {
		if !slices.Contains(affected, port.Port) {
			continue
		}
		if port.LinkUp == nil || port.Enabled == nil || requireDown && *port.LinkUp {
			return nil, fmt.Errorf("%w: cannot protect active or unknown port %s during topology change", switches.ErrConflict, port.Port)
		}
		config = append(config, switches.PortStatus{Port: port.Port, Admin: port.Admin, Speed: port.Speed, FlowControl: port.FlowControl})
	}
	if len(config) != len(affected) {
		return nil, fmt.Errorf("%w: incomplete affected port inventory", switches.ErrConflict)
	}
	slices.SortFunc(config, func(a, b switches.PortStatus) int { return strings.Compare(a.Port, b.Port) })
	return config, nil
}
