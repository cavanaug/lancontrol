package hrui

import (
	"context"
	"fmt"

	"github.com/cavanaug/switchctl/internal/switches"
)

func (d *Device) checkInactivePorts(ctx context.Context, affected []string) error {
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
	links := map[string]string{}
	for _, port := range ports {
		links[port.Port] = port.Negotiated
	}
	for _, port := range affected {
		if links[port] != "Link Down" {
			return fmt.Errorf("%w: port %s is active or its link is not confirmed down", switches.ErrConflict, port)
		}
	}
	return nil
}
