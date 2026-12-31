package tplinkeasymanaged

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strconv"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const mirrorCGI = "/mirror_port_set.cgi"

type mirrorStep struct {
	form  url.Values
	after switches.MirrorSession
}

func (d *device) SetPortMirroring(ctx context.Context, intent switches.MirrorIntent, apply bool) (switches.Result, error) {
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	if d.mac == "" || intent.DestinationIngress != nil && *intent.DestinationIngress {
		return switches.Result{}, switches.ErrUnsupported
	}
	if apply {
		lock, err := d.lockApply()
		if err != nil {
			return switches.Result{}, err
		}
		defer lock.Close()
	}
	running, before, err := d.mirrorState(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if intent.ID > len(before) {
		return switches.Result{}, switches.ErrNotFound
	}
	index := intent.ID - 1
	session := before[index]
	if intent.Expected != nil && !session.Equal(*intent.Expected) {
		return switches.Result{}, fmt.Errorf("%w: TP-Link mirror session changed; abort and restage", switches.ErrConflict)
	}
	desired, steps, err := planMirror(intent, before, running)
	if err != nil {
		return switches.Result{}, err
	}
	result := switches.Result{Changed: len(steps) != 0, Before: session, After: desired}
	if !apply || !result.Changed {
		return result, nil
	}
	for i, step := range steps {
		fresh, freshSessions, err := d.mirrorState(ctx)
		if err != nil {
			return switches.Result{}, incompleteApply(i, err)
		}
		if !sameMirrorSessions(before, freshSessions) || !sameIGMPProtectedState(running, fresh) {
			return switches.Result{}, incompleteApply(i,
				fmt.Errorf("%w: TP-Link mirror or protected state changed before apply", switches.ErrConflict))
		}
		if err := ctx.Err(); err != nil {
			return switches.Result{}, incompleteApply(i, err)
		}
		_, writeErr := d.exchange(ctx, mirrorCGI, "/"+mirrorPage, step.form, nil)
		actual, readback, readErr := d.mirrorState(ctx)
		before[index] = step.after
		if writeErr != nil || readErr != nil || !sameMirrorSessions(before, readback) || !sameIGMPProtectedState(fresh, actual) {
			return switches.Result{}, fmt.Errorf("%w: could not verify TP-Link mirroring and protected state", switches.ErrApplyUncertain)
		}
		result.After = readback[index]
	}
	return result, nil
}

func (d *device) mirrorState(ctx context.Context) (state, []switches.MirrorSession, error) {
	running, err := d.writeState(ctx)
	if err != nil {
		return state{}, nil, err
	}
	sessions, err := d.readMirroring(ctx, running.ports)
	return running, sessions, err
}

func sameMirrorSessions(a, b []switches.MirrorSession) bool {
	return slices.EqualFunc(a, b, switches.MirrorSession.Equal)
}

func planMirror(intent switches.MirrorIntent, sessions []switches.MirrorSession, state state) (switches.MirrorSession, []mirrorStep, error) {
	before := sessions[intent.ID-1]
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
		return before, nil, nil
	}
	if !desired.Enabled {
		if !before.Enabled {
			return before, nil, fmt.Errorf("%w: enable the mirror session before editing sources", switches.ErrConflict)
		}
		desired.DestinationPort = ""
		desired.RXSourcePorts, desired.TXSourcePorts = []string{}, []string{}
	} else if desired.DestinationPort == "" {
		return before, nil, fmt.Errorf("%w: TP-Link needs a mirror destination before enabling", switches.ErrInvalidRequest)
	}
	if state.ip.Effective == nil {
		return before, nil, fmt.Errorf("%w: TP-Link management IPv4 is unconfirmed", switches.ErrConflict)
	}
	oldDestination, err := mirrorMask([]string{before.DestinationPort}, state.ports, true)
	if err != nil {
		return before, nil, err
	}
	destination, err := mirrorMask([]string{desired.DestinationPort}, state.ports, true)
	if err != nil {
		return before, nil, err
	}
	oldRX, err := mirrorMask(before.RXSourcePorts, state.ports, false)
	if err != nil {
		return before, nil, err
	}
	oldTX, err := mirrorMask(before.TXSourcePorts, state.ports, false)
	if err != nil {
		return before, nil, err
	}
	rx, err := mirrorMask(desired.RXSourcePorts, state.ports, false)
	if err != nil {
		return before, nil, err
	}
	tx, err := mirrorMask(desired.TXSourcePorts, state.ports, false)
	if err != nil {
		return before, nil, err
	}
	if destination&(rx|tx) != 0 {
		return before, nil, fmt.Errorf("%w: a mirror destination cannot be a source", switches.ErrInvalidRequest)
	}
	for _, other := range sessions {
		if other.ID == desired.ID {
			continue
		}
		if desired.DestinationPort != "" && (desired.DestinationPort == other.DestinationPort ||
			slices.Contains(other.RXSourcePorts, desired.DestinationPort) || slices.Contains(other.TXSourcePorts, desired.DestinationPort)) ||
			other.DestinationPort != "" && (slices.Contains(desired.RXSourcePorts, other.DestinationPort) ||
				slices.Contains(desired.TXSourcePorts, other.DestinationPort)) {
			return before, nil, fmt.Errorf("%w: TP-Link mirror port conflicts with another session", switches.ErrConflict)
		}
	}
	// The destination selector excludes currently configured sources. A disabled
	// session also cannot be selected in the source editor. Clear either
	// dependency first while the source editor still accepts the slot.
	clearMask := destination
	if !desired.Enabled {
		clearMask = oldRX | oldTX
	}
	var steps []mirrorStep
	if clearMask&(oldRX|oldTX) != 0 {
		oldRX, oldTX = oldRX&^clearMask, oldTX&^clearMask
		intermediate := before
		intermediate.RXSourcePorts = mirrorPortList(oldRX, len(state.ports))
		intermediate.TXSourcePorts = mirrorPortList(oldTX, len(state.ports))
		form := url.Values{}
		setMirrorMasks(form, intent.ID, oldRX, oldTX)
		steps = append(steps, mirrorStep{form: form, after: intermediate})
	}
	form := url.Values{}
	if before.Enabled != desired.Enabled || oldDestination != destination {
		id := strconv.Itoa(desired.ID)
		form.Set("state"+id, "0")
		if desired.Enabled {
			form.Set("state"+id, "1")
		}
		form.Set("oldDstPort"+id, strconv.Itoa(oldDestination))
		form.Set("dstPort"+id, strconv.Itoa(destination))
	}
	if rx != oldRX || tx != oldTX {
		setMirrorMasks(form, intent.ID, rx, tx)
	}
	steps = append(steps, mirrorStep{form: form, after: desired})
	return desired, steps, nil
}

func setMirrorMasks(form url.Values, id, rx, tx int) {
	form.Set("session", strconv.Itoa(id-1))
	form.Set("ingressState", strconv.Itoa(rx))
	form.Set("egressState", strconv.Itoa(tx))
}

func mirrorPortList(mask, ports int) []string {
	labels := []string{}
	for i := range ports {
		if mask&(1<<i) != 0 {
			labels = append(labels, strconv.Itoa(i+1))
		}
	}
	return labels
}

func mirrorMask(labels []string, ports []port, destination bool) (int, error) {
	mask := 0
	for _, label := range labels {
		if destination && label == "" {
			continue
		}
		index, err := portIndex(label, len(ports))
		if err != nil || strconv.Itoa(index+1) != label || mask&(1<<index) != 0 {
			return 0, fmt.Errorf("%w: invalid or duplicate TP-Link mirror port %q", switches.ErrInvalidRequest, label)
		}
		port := ports[index]
		if port.lag != 0 || port.loopState != 0 || destination && port.link != 0 {
			return 0, fmt.Errorf("%w: TP-Link mirror port %s belongs to a LAG, is loop-protected, or is a live destination", switches.ErrConflict, label)
		}
		mask |= 1 << index
	}
	return mask, nil
}
