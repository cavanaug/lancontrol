package switchcli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/cavanaug/switchctl/internal/shellio"
	"github.com/cavanaug/switchctl/internal/switches"
)

var stormClasses = [...]string{"broadcast", "unknown-multicast", "unknown-unicast"}

func parsePortPolicy(port string, words []string) (switches.Mutation, bool, error) {
	var request switches.Mutation
	disable := len(words) > 0 && strings.EqualFold(words[0], "no")
	if disable {
		words = words[1:]
	}
	if len(words) == 0 {
		return request, false, nil
	}
	switch strings.ToLower(words[0]) {
	case "storm-control":
		usage := errors.New("use storm-control CLASS level kbps RATE or no storm-control CLASS")
		if disable && len(words) != 2 || !disable && (len(words) != 5 ||
			!strings.EqualFold(words[2], "level") || !strings.EqualFold(words[3], "kbps")) {
			return request, true, usage
		}
		var rate int
		if !disable {
			var err error
			rate, err = strconv.Atoi(words[4])
			if err != nil || rate < 0 {
				return request, true, usage
			}
		}
		setting := &switches.StormControlIntent{Port: port}
		switch strings.ToLower(words[1]) {
		case "broadcast":
			setting.BroadcastKbps = &rate
		case "unknown-multicast":
			setting.UnknownMulticastKbps = &rate
		case "unknown-unicast":
			setting.UnknownUnicastKbps = &rate
		default:
			return request, true, errors.New("storm-control class must be broadcast, unknown-multicast, or unknown-unicast")
		}
		return switches.Mutation{Resource: "storm_control", Action: "update", StormControl: setting}, true, nil
	case "qos":
		setting := &switches.PortQoSIntent{Port: port}
		request = switches.Mutation{Resource: "qos_ports", Action: "update", PortQoS: setting}
		if len(words) >= 2 && strings.EqualFold(words[1], "trust") &&
			(disable && len(words) == 2 || !disable && len(words) == 3 && strings.EqualFold(words[2], "enable")) {
			setting.Trust = new(!disable)
			return request, true, nil
		}
		usage := errors.New("use qos cos PRIORITY (0–7), qos trust enable, or no qos trust")
		if disable || len(words) != 3 || !strings.EqualFold(words[1], "cos") {
			return request, true, usage
		}
		priority, err := strconv.Atoi(words[2])
		if err != nil || priority < 0 || priority > 7 {
			return request, true, usage
		}
		setting.COS = &priority
		return request, true, nil
	default:
		return request, false, nil
	}
}

type portPolicyDraft struct {
	mutationDraft
}

func (c *console) configurePortPolicy(ctx context.Context, words []string) (bool, error) {
	port, physical := strings.CutPrefix(c.stagedTarget, "interface ")
	request, handled, err := parsePortPolicy(port, words)
	if !handled || err != nil {
		return handled, err
	}
	if c.configMode != "config-if" || !physical {
		return true, errors.New("select a physical interface before editing its traffic policy")
	}
	if (request.StormControl != nil && c.device.StormControlWrite == nil) ||
		(request.PortQoS != nil && c.device.PortQoSWrite == nil) {
		return true, c.unsupported("port policy configuration")
	}
	if draft, ok := c.plan.(*portPolicyDraft); ok && draft.request.Resource == request.Resource {
		draft.update(request)
		return true, nil
	}
	if c.pending() {
		return true, errors.New("finish the pending change before editing a different resource")
	}
	draft := &portPolicyDraft{mutationDraft{connection: c.device, request: request}}
	if err := c.retryExpiredRead(ctx, func() error { return draft.readBaseline(ctx, port) }); err != nil {
		return true, err
	}
	c.plan = draft
	return true, nil
}

func (d *portPolicyDraft) readBaseline(ctx context.Context, port string) error {
	if intent := d.request.StormControl; intent != nil {
		rows, err := d.connection.StormControlRead.StormControl(ctx)
		if err != nil {
			return err
		}
		for _, row := range rows {
			if row.Port == port {
				intent.Expected = &row
				return nil
			}
		}
	} else {
		rows, err := d.connection.PortQoSRead.PortQoS(ctx)
		if err != nil {
			return err
		}
		for _, row := range rows {
			if row.Port == port {
				d.request.PortQoS.Expected = &row
				return nil
			}
		}
	}
	return switches.ErrNotFound
}

func (d *portPolicyDraft) update(request switches.Mutation) {
	newStorm := request.StormControl
	if current := d.request.StormControl; current != nil {
		if newStorm.BroadcastKbps != nil {
			current.BroadcastKbps = newStorm.BroadcastKbps
		}
		if newStorm.UnknownMulticastKbps != nil {
			current.UnknownMulticastKbps = newStorm.UnknownMulticastKbps
		}
		if newStorm.UnknownUnicastKbps != nil {
			current.UnknownUnicastKbps = newStorm.UnknownUnicastKbps
		}
	} else {
		replaceSetting(&d.request.PortQoS.COS, request.PortQoS.COS)
		replaceSetting(&d.request.PortQoS.Trust, request.PortQoS.Trust)
	}
}

func (d *portPolicyDraft) Change() switches.Change {
	if intent := d.request.StormControl; intent != nil {
		after := intent.Overlay(*intent.Expected)
		if *intent.Expected != after {
			return switches.Change{BeforeStormControl: intent.Expected, AfterStormControl: &after}
		}
	} else {
		intent := d.request.PortQoS
		after := intent.Overlay(*intent.Expected)
		if *intent.Expected != after {
			return switches.Change{BeforePortQoS: intent.Expected, AfterPortQoS: &after}
		}
	}
	return switches.Change{}
}

func stormControlLines(row switches.StormControl) []string {
	lines := []string{"interface " + sessionDisplayValue(row.Port)}
	for i, rate := range []int{row.BroadcastKbps, row.UnknownMulticastKbps, row.UnknownUnicastKbps} {
		class := stormClasses[i]
		if rate == 0 {
			lines = append(lines, " no storm-control "+class)
		} else {
			lines = append(lines, fmt.Sprintf(" storm-control %s level kbps %d", class, rate))
		}
	}
	return lines
}

func portQoSLines(row switches.PortQoS) []string {
	trust := " no qos trust"
	if row.Trust {
		trust = " qos trust enable"
	}
	return []string{"interface " + sessionDisplayValue(row.Port), fmt.Sprintf(" qos cos %d", row.COS), trust}
}

func showStormControl(out io.Writer, rows []switches.StormControl) error {
	table := shellio.NewTable(out, "Port", "Broadcast (kbps)", "Unknown multicast (kbps)", "Unknown unicast (kbps)")
	table.Column(0, shellio.Interface)
	table.Column(1, shellio.Number)
	table.Column(2, shellio.Number)
	table.Column(3, shellio.Number)
	for _, row := range rows {
		table.Row(row.Port, strconv.Itoa(row.BroadcastKbps),
			strconv.Itoa(row.UnknownMulticastKbps), strconv.Itoa(row.UnknownUnicastKbps))
	}
	return table.Flush()
}

func showPortQoS(out io.Writer, rows []switches.PortQoS) error {
	table := shellio.NewTable(out, "Port", "CoS", "Trust enabled")
	table.Column(0, shellio.Interface)
	table.Column(1, shellio.Number)
	for _, row := range rows {
		table.Row(row.Port, strconv.Itoa(row.COS), strconv.FormatBool(row.Trust))
	}
	return table.Flush()
}
