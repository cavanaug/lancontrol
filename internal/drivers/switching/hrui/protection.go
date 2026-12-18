package hrui

import (
	"context"
	"fmt"

	"github.com/cavanaug/switchctl/internal/switches"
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
