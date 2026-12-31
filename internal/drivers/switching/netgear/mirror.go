package netgear

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const mirrorCommand = "mirror_port"

func (d *device) PortMirroring(ctx context.Context) ([]switches.MirrorSession, error) {
	if d.Identity().Boot != "1.0.0.1" {
		return nil, switches.ErrUnsupported
	}
	state, err := d.readMirror(ctx)
	if err != nil {
		return nil, err
	}
	return []switches.MirrorSession{state.session}, nil
}

type nativeMirror struct {
	session      switches.MirrorSession
	destinations []string
}

func (d *device) readMirror(ctx context.Context) (nativeMirror, error) {
	var data struct {
		SessionMode  *int            `json:"sessionMode"`
		Destination  json.RawMessage `json:"dstPort"`
		Destinations []string        `json:"dsts"`
		Ports        []struct {
			Direction *int `json:"mirrorDirect"`
		} `json:"ports"`
	}
	if err := d.get(ctx, mirrorCommand, &data); err != nil {
		return nativeMirror{}, err
	}
	// The monitor table includes the CPU immediately after the physical
	// and LAG interfaces retained in the ordinary port inventory.
	labels := append(slices.Clone(d.portLabels), "CPU")
	if !enumValue(data.SessionMode, 2) || len(data.Ports) != len(labels) {
		return nativeMirror{}, errors.New("incomplete NETGEAR mirror configuration")
	}
	session := switches.MirrorSession{
		ID: 1, Enabled: *data.SessionMode == 1, RXSourcePorts: []string{}, TXSourcePorts: []string{},
	}
	switch string(data.Destination) {
	case `0`, `"0"`:
		if session.Enabled {
			return nativeMirror{}, errors.New("enabled NETGEAR mirroring has no destination")
		}
	default:
		if json.Unmarshal(data.Destination, &session.DestinationPort) != nil ||
			!slices.Contains(d.portLabels[:d.profile.ports], session.DestinationPort) {
			return nativeMirror{}, errors.New("invalid NETGEAR mirror destination")
		}
	}
	for i, row := range data.Ports {
		port := labels[i]
		if !enumValue(row.Direction, 4) || *row.Direction != 0 && port == session.DestinationPort {
			return nativeMirror{}, errors.New("invalid NETGEAR mirror source")
		}
		// The stock UI enumerates None, Tx and Rx, Rx, and Tx in this order.
		switch *row.Direction {
		case 1:
			session.RXSourcePorts = append(session.RXSourcePorts, port)
			session.TXSourcePorts = append(session.TXSourcePorts, port)
		case 2:
			session.RXSourcePorts = append(session.RXSourcePorts, port)
		case 3:
			session.TXSourcePorts = append(session.TXSourcePorts, port)
		}
	}
	return nativeMirror{session: session, destinations: data.Destinations}, nil
}

func (d *device) SetPortMirroring(ctx context.Context, intent switches.MirrorIntent, apply bool) (switches.Result, error) {
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	if d.verifiedOnly || webmgmt.VerifiedOnly(ctx) || d.Identity().Boot != "1.0.0.1" || d.serial == "" {
		return switches.Result{}, switches.ErrUnsupported
	}
	if intent.ID != 1 {
		return switches.Result{}, switches.ErrNotFound
	}
	if intent.DestinationIngress != nil && *intent.DestinationIngress {
		return switches.Result{}, &switches.WriteUnavailableError{Reason: "field_unsupported", Message: "NETGEAR does not expose destination ingress."}
	}
	return d.withConfigurationSession(ctx, apply, func(token string) (switches.Result, error) {
		read := func(ctx context.Context) (switches.MirrorSession, error) {
			identity, err := d.readIdentity(ctx)
			if err != nil {
				return switches.MirrorSession{}, err
			}
			if !d.profile.matches(identity) || identity.Boot != d.Identity().Boot {
				return switches.MirrorSession{}, fmt.Errorf("%w: NETGEAR mirror identity changed", switches.ErrConflict)
			}
			state, err := d.readMirror(ctx)
			return state.session, err
		}
		native, err := d.readMirror(ctx)
		if err != nil {
			return switches.Result{}, err
		}
		before, after := native.session, native.session
		if intent.Expected != nil && !before.Equal(*intent.Expected) {
			return switches.Result{}, fmt.Errorf("%w: NETGEAR mirror configuration changed; abort and restage", switches.ErrConflict)
		}
		if intent.DestinationPort != nil {
			after.DestinationPort = *intent.DestinationPort
			if !slices.Contains(d.portLabels[:d.profile.ports], after.DestinationPort) {
				return switches.Result{}, switches.ErrInvalidRequest
			}
			if after.DestinationPort != before.DestinationPort && !slices.Contains(native.destinations, after.DestinationPort) {
				return switches.Result{}, fmt.Errorf("%w: NETGEAR destination is unavailable in the native configuration", switches.ErrConflict)
			}
		}
		if intent.RXSourcePorts != nil {
			after.RXSourcePorts = append([]string{}, (*intent.RXSourcePorts)...)
		}
		if intent.TXSourcePorts != nil {
			after.TXSourcePorts = append([]string{}, (*intent.TXSourcePorts)...)
		}
		if intent.Enabled != nil && !*intent.Enabled {
			after = switches.MirrorSession{ID: 1, RXSourcePorts: []string{}, TXSourcePorts: []string{}}
		} else if intent.Enabled != nil || intent.DestinationPort != nil || intent.RXSourcePorts != nil || intent.TXSourcePorts != nil {
			after.Enabled = after.DestinationPort != "" && len(after.RXSourcePorts)+len(after.TXSourcePorts) != 0
			if intent.Enabled != nil && !after.Enabled {
				return switches.Result{}, fmt.Errorf("%w: enable requires a mirror destination and source", switches.ErrConflict)
			}
		}
		for _, ports := range [][]string{after.RXSourcePorts, after.TXSourcePorts} {
			seen := make(map[string]bool)
			for _, port := range ports {
				if seen[port] || port == after.DestinationPort || (port != "CPU" && !slices.Contains(d.portLabels, port)) {
					return switches.Result{}, switches.ErrInvalidRequest
				}
				seen[port] = true
			}
		}
		result := switches.Result{Changed: !before.Equal(after), Before: before, After: after}
		if !result.Changed {
			return result, nil
		}
		affected, err := d.mirrorAffected(before, after)
		if err != nil {
			return switches.Result{}, err
		}
		guard, err := d.readMirrorGuard(ctx, before, after, affected)
		if err != nil {
			return switches.Result{}, err
		}
		readGuarded := func(ctx context.Context) (switches.MirrorSession, error) {
			fresh, err := d.readMirrorGuard(ctx, before, after, affected)
			if err != nil {
				return switches.MirrorSession{}, err
			}
			if !guard.equal(fresh) {
				return switches.MirrorSession{}, fmt.Errorf("%w: NETGEAR interface or VLAN state changed during mirroring", switches.ErrConflict)
			}
			return read(ctx)
		}
		steps := d.mirrorSteps(before, after)
		_, err = runConfigurationSteps(ctx, d, before, steps, nil, apply, token, readGuarded, switches.MirrorSession.Equal)
		if err != nil {
			return switches.Result{}, err
		}
		return result, nil
	})
}

func mirrorDirection(session switches.MirrorSession, port string) int {
	switch rx, tx := slices.Contains(session.RXSourcePorts, port), slices.Contains(session.TXSourcePorts, port); {
	case rx && tx:
		return 1
	case rx:
		return 2
	case tx:
		return 3
	default:
		return 0
	}
}

func (d *device) mirrorAffected(before, after switches.MirrorSession) ([]string, error) {
	var affected []string
	for _, port := range append(slices.Clone(d.portLabels), "CPU") {
		previous, next := mirrorDirection(before, port), mirrorDirection(after, port)
		if previous == next && (next == 0 || (before.Enabled == after.Enabled && before.DestinationPort == after.DestinationPort)) {
			continue
		}
		if !slices.Contains(d.portLabels[:d.profile.ports], port) {
			return nil, &switches.WriteUnavailableError{Reason: "field_unsupported", Message: "NETGEAR mirroring changes require standalone physical sources."}
		}
		affected = append(affected, port)
	}
	for _, port := range []string{before.DestinationPort, after.DestinationPort} {
		if port != "" && !slices.Contains(affected, port) {
			affected = append(affected, port)
		}
	}
	return affected, nil
}

func (d *device) readMirrorGuard(ctx context.Context, before, after switches.MirrorSession, affected []string) (interfaceWriteState, error) {
	if err := d.checkWritePorts(ctx, affected); err != nil {
		return interfaceWriteState{}, err
	}
	vlan, err := d.readVLANChangeSetState(ctx)
	if err != nil {
		return interfaceWriteState{}, err
	}
	management, ok := vlan.vlans[vlan.reserved[0]]
	if !ok {
		return interfaceWriteState{}, fmt.Errorf("%w: NETGEAR management VLAN is missing", switches.ErrConflict)
	}
	ports, err := d.physicalPortRows(ctx)
	if err != nil {
		return interfaceWriteState{}, err
	}
	for i, row := range ports {
		port := d.portLabels[i]
		if !slices.Contains(affected, port) {
			continue
		}
		if *row.Admin == 2 || *row.Link == 1 && (port == before.DestinationPort || port == after.DestinationPort ||
			slices.Contains(management.value.Tagged, port) || slices.Contains(management.value.Untagged, port)) {
			return interfaceWriteState{}, fmt.Errorf("%w: NETGEAR mirror change would affect a disabled-by-protection, live destination, or management port %s", switches.ErrConflict, port)
		}
	}
	return interfaceWriteState{vlan: vlan, ports: ports}, nil
}

func (d *device) mirrorSteps(before, after switches.MirrorSession) []configurationStep[switches.MirrorSession] {
	current := before
	var steps []configurationStep[switches.MirrorSession]
	add := func(direction int, selected []string, global switches.MirrorSession) {
		current.Enabled, current.DestinationPort = global.Enabled, global.DestinationPort
		mode, destination := "0", current.DestinationPort
		if current.Enabled {
			mode = "1"
		}
		if destination == "" {
			destination = "0"
		}
		form := url.Values{"sessionMode": {mode}, "dstPort": {destination}, "mirrorDirect": {strconv.Itoa(direction)}}
		for _, port := range selected {
			form.Add("selEntry", strconv.Itoa(slices.Index(d.portLabels, port)))
			current.RXSourcePorts = mirrorDirectionPorts(current.RXSourcePorts, port, direction == 1 || direction == 2)
			current.TXSourcePorts = mirrorDirectionPorts(current.TXSourcePorts, port, direction == 1 || direction == 3)
		}
		steps = append(steps, configurationStep[switches.MirrorSession]{command: mirrorCommand, form: form, after: current})
	}
	// A destination cannot currently be a source. Clear the future
	// destination first and leave the old destination out of source updates
	// until the global destination is moved.
	if after.DestinationPort != before.DestinationPort && mirrorDirection(before, after.DestinationPort) != 0 {
		add(0, []string{after.DestinationPort}, before)
	}
	if after.DestinationPort != before.DestinationPort && mirrorDirection(after, before.DestinationPort) != 0 {
		add(-1, nil, after)
	}
	global := after
	if after.DestinationPort == "" && before.DestinationPort != "" {
		global = before
	}
	for direction := range 4 {
		var selected []string
		for _, port := range d.portLabels {
			if mirrorDirection(after, port) == direction && mirrorDirection(current, port) != direction {
				selected = append(selected, port)
			}
		}
		if len(selected) != 0 {
			add(direction, selected, global)
		}
	}
	if current.Enabled != after.Enabled || current.DestinationPort != after.DestinationPort {
		add(-1, nil, after)
	}
	return steps
}

func mirrorDirectionPorts(ports []string, port string, include bool) []string {
	index := slices.Index(ports, port)
	if include && index < 0 {
		return append(slices.Clone(ports), port)
	}
	if !include && index >= 0 {
		return slices.Delete(slices.Clone(ports), index, index+1)
	}
	return ports
}
