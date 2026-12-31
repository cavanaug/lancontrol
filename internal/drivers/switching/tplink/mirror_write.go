package tplink

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strconv"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const (
	mirrorEnableCGI = "/mirror_enabled_set.cgi"
	mirrorSourceCGI = "/mirrored_port_set.cgi"
)

type mirrorState struct {
	session    switches.MirrorSession
	running    writeState
	management protectedManagement
	loop       switches.LoopDetectionConfig
}

type mirrorStep struct {
	path  string
	query url.Values
	after switches.MirrorSession
}

func (d *device) SetPortMirroring(ctx context.Context, intent switches.MirrorIntent, apply bool) (switches.Result, error) {
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	if d.mac == "" || webmgmt.VerifiedOnly(ctx) || intent.DestinationIngress != nil && *intent.DestinationIngress {
		return switches.Result{}, switches.ErrUnsupported
	}
	if intent.ID != 1 {
		return switches.Result{}, switches.ErrNotFound
	}
	if apply {
		lock, err := lockDevice("apply", d.mac)
		if err != nil {
			return switches.Result{}, err
		}
		defer lock.Close()
	}
	before, err := d.readMirrorState(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if intent.Expected != nil && !before.session.Equal(*intent.Expected) {
		return switches.Result{}, fmt.Errorf("%w: TP-Link mirror session changed; abort and restage", switches.ErrConflict)
	}
	steps, desired, err := before.planMirror(intent)
	if err != nil {
		return switches.Result{}, err
	}
	result := switches.Result{Changed: len(steps) != 0, Before: before.session, After: desired}
	if !apply {
		return result, nil
	}
	current := before.session
	for i, step := range steps {
		fresh, err := d.readMirrorState(ctx)
		if err != nil {
			return switches.Result{}, writeFailure(i, err)
		}
		if !fresh.session.Equal(current) || !before.sameProtectedState(fresh) {
			return switches.Result{}, writeFailure(i, fmt.Errorf("%w: TP-Link mirror or protected state changed before apply", switches.ErrConflict))
		}
		if err := ctx.Err(); err != nil {
			return switches.Result{}, writeFailure(i, err)
		}
		_, sendErr := d.applyForm(ctx, step.path, mirrorPath, step.query, portGroup)
		actual, readErr := d.readMirrorState(ctx)
		if sendErr != nil || readErr != nil || !actual.session.Equal(step.after) || !before.sameProtectedState(actual) {
			return switches.Result{}, fmt.Errorf("%w: could not verify TP-Link mirroring and protected state after %s", switches.ErrApplyUncertain, step.path)
		}
		current = actual.session
	}
	result.After = current
	return result, nil
}

func (d *device) readMirrorState(ctx context.Context) (mirrorState, error) {
	ctx = readsnapshot.Bypass(ctx)
	running, management, err := d.readProtectedState(ctx)
	if err != nil {
		return mirrorState{}, err
	}
	loop, err := d.LoopDetectionConfig(ctx)
	if err != nil {
		return mirrorState{}, err
	}
	sessions, err := d.PortMirroring(ctx)
	if err != nil {
		return mirrorState{}, err
	}
	return mirrorState{session: sessions[0], running: running, management: management, loop: loop}, nil
}

func (s mirrorState) sameProtectedState(other mirrorState) bool {
	return s.loop == other.loop && s.running.equalConfig(other.running) &&
		slices.Equal(s.running.ports.Negotiated, other.running.ports.Negotiated) &&
		(!s.management.unresolvedDHCP || slices.Equal(s.running.ports.ActiveFlow, other.running.ports.ActiveFlow)) &&
		s.management.same(other.management)
}

func (s mirrorState) planMirror(intent switches.MirrorIntent) ([]mirrorStep, switches.MirrorSession, error) {
	before := s.session
	desired := before
	if intent.Enabled != nil {
		desired.Enabled = *intent.Enabled
	}
	if intent.DestinationPort != nil {
		desired.DestinationPort = *intent.DestinationPort
	}
	if intent.RXSourcePorts != nil {
		desired.RXSourcePorts = append([]string{}, (*intent.RXSourcePorts)...)
	}
	if intent.TXSourcePorts != nil {
		desired.TXSourcePorts = append([]string{}, (*intent.TXSourcePorts)...)
	}
	if before.Equal(desired) {
		return nil, before, nil
	}
	if !desired.Enabled {
		if !before.Enabled {
			return nil, before, fmt.Errorf("%w: enable the mirror session before editing sources", switches.ErrConflict)
		}
		desired.DestinationPort = ""
		desired.RXSourcePorts, desired.TXSourcePorts = []string{}, []string{}
	} else if desired.DestinationPort == "" {
		return nil, before, fmt.Errorf("%w: TP-Link needs a mirror destination before enabling", switches.ErrInvalidRequest)
	}
	for _, candidate := range []switches.MirrorSession{before, desired} {
		if err := s.validateMirrorPorts(candidate); err != nil {
			return nil, before, err
		}
	}
	current := before
	var steps []mirrorStep
	addSource := func(port string, rx, tx bool) {
		form := url.Values{"mirroredport": {port}, "ingressState": {"4"}, "egressState": {"4"}}
		if slices.Contains(current.RXSourcePorts, port) != rx {
			form.Set("ingressState", mirrorFlag(rx))
			current.RXSourcePorts = setMirrorPort(current.RXSourcePorts, port, rx)
		}
		if slices.Contains(current.TXSourcePorts, port) != tx {
			form.Set("egressState", mirrorFlag(tx))
			current.TXSourcePorts = setMirrorPort(current.TXSourcePorts, port, tx)
		}
		if form.Get("ingressState") != "4" || form.Get("egressState") != "4" {
			steps = append(steps, mirrorStep{path: mirrorSourceCGI, query: form, after: current})
		}
	}
	if before.Enabled != desired.Enabled || before.DestinationPort != desired.DestinationPort {
		if !desired.Enabled {
			// The global form disables its destination selector and carries no
			// sources. Verify the source removals before resetting the session.
			for i := range portCount {
				addSource(strconv.Itoa(i+1), false, false)
			}
		} else {
			addSource(desired.DestinationPort, false, false)
		}
		form := url.Values{"state": {mirrorFlag(desired.Enabled)}}
		if desired.Enabled {
			form.Set("mirroringport", desired.DestinationPort)
		}
		current.Enabled, current.DestinationPort = desired.Enabled, desired.DestinationPort
		steps = append(steps, mirrorStep{path: mirrorEnableCGI, query: form, after: current})
	}
	for i := range portCount {
		port := strconv.Itoa(i + 1)
		addSource(port, slices.Contains(desired.RXSourcePorts, port), slices.Contains(desired.TXSourcePorts, port))
	}
	return steps, desired, nil
}

func (s mirrorState) validateMirrorPorts(session switches.MirrorSession) error {
	if session.DestinationPort != "" {
		index, ok := portIndex(session.DestinationPort)
		if !ok || slices.Contains(session.RXSourcePorts, session.DestinationPort) ||
			slices.Contains(session.TXSourcePorts, session.DestinationPort) {
			return fmt.Errorf("%w: invalid TP-Link mirror destination", switches.ErrInvalidRequest)
		}
		if s.running.ports.LAG[index] != 0 || s.running.ports.Negotiated[index] != 0 {
			return fmt.Errorf("%w: TP-Link mirror destination %s is live or belongs to a LAG", switches.ErrConflict, session.DestinationPort)
		}
	}
	for _, sources := range [][]string{session.RXSourcePorts, session.TXSourcePorts} {
		var seen uint
		for _, port := range sources {
			index, ok := portIndex(port)
			if !ok || seen&(1<<index) != 0 {
				return fmt.Errorf("%w: invalid or duplicate TP-Link mirror source %q", switches.ErrInvalidRequest, port)
			}
			if s.running.ports.LAG[index] != 0 {
				return fmt.Errorf("%w: TP-Link mirror source %s belongs to a LAG", switches.ErrConflict, port)
			}
			// With no proven management binding, neither the old nor the
			// proposed mirror session may touch a port whose link is up or unknown.
			if s.management.unresolvedDHCP && s.running.ports.Negotiated[index] != 0 {
				return fmt.Errorf("%w: TP-Link mirror source %s must have a known down link while the management binding is unconfirmed", switches.ErrConflict, port)
			}
			seen |= 1 << index
		}
	}
	return nil
}

func setMirrorPort(ports []string, target string, present bool) []string {
	next := append([]string{}, ports...)
	if present {
		return append(next, target)
	}
	return slices.DeleteFunc(next, func(port string) bool { return port == target })
}

func mirrorFlag(value bool) string {
	if value {
		return "1"
	}
	return "0"
}
