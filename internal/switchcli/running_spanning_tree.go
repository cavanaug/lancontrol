package switchcli

import (
	"context"
	"errors"
	"fmt"

	"github.com/cavanaug/switchctl/internal/switches"
)

func runningSpanningTreeConfigSources(s switches.Services) []runningConfigRead {
	if s.RSTPConfigRead == nil {
		return nil
	}
	var ports runningConfigRead
	if s.RSTPPortWrite != nil {
		ports = runningConfigSource("spanning tree interface configuration", s.RSTPPortRead,
			switches.RSTPPortReader.RSTPPorts, (*configurationView).addRunningSpanningTreePorts)
	}
	bridgeWritable := s.RSTPConfigWrite != nil && s.RSTPBridgeWrite
	return []runningConfigRead{func(ctx context.Context, view *configurationView) error {
		cfg, err := s.RSTPConfigRead.RSTPConfig(ctx)
		if errors.Is(err, switches.ErrUnsupported) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("spanning tree configuration: %w", err)
		}
		view.addRunningSpanningTreeBridge(cfg, bridgeWritable)
		// Some profiles expose stored RSTP port settings even in MSTP mode.
		if ports != nil && cfg.Enabled && cfg.Protocol == "rstp" {
			return ports(ctx, view)
		}
		return nil
	}}
}

func (c *configurationView) addRunningSpanningTreeBridge(cfg switches.RSTPConfig, bridgeWritable bool) {
	switch {
	case !cfg.Enabled:
		c.globals = append(c.globals, "spanning-tree mode none")
	case cfg.Protocol == "rstp" || cfg.Protocol == "mstp":
		c.globals = append(c.globals, "spanning-tree mode "+cfg.Protocol)
	}
	// Keep the RSTP bridge settings separate from MST instance configuration.
	if !bridgeWritable || cfg.Protocol != "rstp" {
		return
	}
	if cfg.Priority >= 0 {
		c.globals = append(c.globals, fmt.Sprintf("spanning-tree priority %d", cfg.Priority))
	}
	if cfg.MaxAgeSeconds > 0 {
		c.globals = append(c.globals, fmt.Sprintf("spanning-tree max-age %d", cfg.MaxAgeSeconds))
	}
	if cfg.ForwardDelaySeconds > 0 {
		c.globals = append(c.globals, fmt.Sprintf("spanning-tree forward-time %d", cfg.ForwardDelaySeconds))
	}
	if cfg.TransmitHoldCount > 0 {
		c.globals = append(c.globals, fmt.Sprintf("spanning-tree bpdu tx hold-count %d", cfg.TransmitHoldCount))
	}
	if cfg.HelloTimeSeconds > 0 {
		c.globals = append(c.globals, "! Spanning-tree hello time is omitted (switchctl takes seconds; EOS takes milliseconds); see show spanning-tree configuration.")
	}
}

func (c *configurationView) addRunningSpanningTreePorts(rows []switches.RSTPPortConfig) {
	for _, row := range rows {
		// The interface editor requires a known administrative baseline.
		if row.Enabled == nil || !eosNameToken(row.Port) {
			continue
		}
		var lines []string
		if row.PathCost > 0 {
			lines = append(lines, fmt.Sprintf("spanning-tree cost %d", row.PathCost))
		}
		if row.Priority >= 0 {
			lines = append(lines, fmt.Sprintf("spanning-tree port-priority %d", row.Priority))
		}
		edge := "no spanning-tree portfast"
		if row.Edge {
			edge = "spanning-tree portfast edge"
		}
		lines = append(lines, edge)
		switch row.PointToPoint {
		case switches.RSTPPointToPointYes:
			lines = append(lines, "spanning-tree link-type point-to-point")
		case switches.RSTPPointToPointNo:
			lines = append(lines, "spanning-tree link-type shared")
		case switches.RSTPPointToPointAuto:
			lines = append(lines, "no spanning-tree link-type")
		}
		c.addInterfaceCommands(row.Port, lines...)
	}
}
