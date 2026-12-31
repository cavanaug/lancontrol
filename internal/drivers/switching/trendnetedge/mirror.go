package trendnetedge

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

type nativeMirror struct {
	destination int
	direction   int // 0 disabled, 1 ingress, 2 egress, 3 ingress and egress
	sources     string
}

func (m nativeMirror) resource() switches.MirrorSession {
	session := switches.MirrorSession{ID: 1, Enabled: m.direction != 0, RXSourcePorts: []string{}, TXSourcePorts: []string{}}
	if m.destination != 0 {
		session.DestinationPort = strconv.Itoa(m.destination)
	}
	if !session.Enabled {
		// The native mask is undirected when disabled. Verify it as raw
		// state, but do not project it as RX or TX sources.
		return session
	}
	for i, bit := range m.sources {
		if bit != '1' {
			continue
		}
		port := strconv.Itoa(i + 1)
		if m.direction&1 != 0 {
			session.RXSourcePorts = append(session.RXSourcePorts, port)
		}
		if m.direction&2 != 0 {
			session.TXSourcePorts = append(session.TXSourcePorts, port)
		}
	}
	return session
}

func (d *device) readMirror(ctx context.Context) (nativeMirror, error) {
	data, err := d.script(ctx, "/DS/Mirror.js")
	if err != nil {
		return nativeMirror{}, err
	}
	mode, err := data.number("ds_MirrorEn", 0, 3)
	if err != nil {
		return nativeMirror{}, err
	}
	minDestination := 0
	if mode != 0 {
		minDestination = 1
	}
	destination, err := data.number("ds_MirrTag", minDestination, d.ports)
	if err != nil {
		return nativeMirror{}, err
	}
	var mask string
	if data.decode("ds_MirrSrc", &mask) != nil || !validBitmap(mask, d.ports, "01") ||
		(mode != 0 && (!strings.Contains(mask, "1") || mask[destination-1] != '0')) {
		return nativeMirror{}, invalidData("mirror source ports")
	}
	return nativeMirror{direction: mode, destination: destination, sources: mask}, nil
}

func (d *device) PortMirroring(ctx context.Context) ([]switches.MirrorSession, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	mirror, err := d.readMirror(ctx)
	if err != nil {
		return nil, err
	}
	return []switches.MirrorSession{mirror.resource()}, nil
}

func (d *device) SetPortMirroring(ctx context.Context, intent switches.MirrorIntent, apply bool) (switches.Result, error) {
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	if intent.ID != 1 {
		return switches.Result{}, switches.ErrNotFound
	}
	if (intent.DestinationIngress != nil && *intent.DestinationIngress) || webmgmt.VerifiedOnly(ctx) {
		return switches.Result{}, switches.ErrUnsupported
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if apply {
		lock, err := lockApply(d.mac)
		if err != nil {
			return switches.Result{}, err
		}
		defer lock.Close()
		if err := d.checkIdentity(ctx); err != nil {
			return switches.Result{}, err
		}
	}
	before, err := d.readMirror(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	row := before.resource()
	if intent.Expected != nil && !row.Equal(*intent.Expected) {
		return switches.Result{}, fmt.Errorf("%w: EdgeSmart mirror settings changed", switches.ErrConflict)
	}
	after, err := d.overlayMirror(before, intent)
	if err != nil {
		return switches.Result{}, err
	}
	result := switches.Result{Changed: before != after, Before: row, After: after.resource()}
	if !result.Changed {
		return result, nil
	}
	affected := make([]int, 0, d.ports)
	for index := range d.ports {
		if before.references(index) || after.references(index) {
			affected = append(affected, index)
		}
	}
	baseline, err := d.readWriteState(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if err := baseline.checkPorts(affected); err != nil {
		return switches.Result{}, err
	}
	if !apply {
		return result, nil
	}
	fresh, err := d.readWriteState(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if err := fresh.checkPorts(affected); err != nil {
		return switches.Result{}, err
	}
	latest, err := d.readMirror(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if latest != before || !baseline.sameConfig(fresh) {
		return switches.Result{}, fmt.Errorf("%w: EdgeSmart mirror or protected switch state changed before apply", switches.ErrConflict)
	}
	if err := ctx.Err(); err != nil {
		return switches.Result{}, err
	}
	form := url.Values{"cEn": {"1"}, "sMode": {strconv.Itoa(after.direction - 1)}, "sTagP": {strconv.Itoa(after.destination)}, "SrcLst": {after.sources}}
	if after.direction == 0 {
		form = url.Values{"cEn": {"0"}, "sMode": {strconv.Itoa(before.direction - 1)}, "sTagP": {strconv.Itoa(before.destination)}, "SrcLst": {""}}
	}
	if _, err := d.request(ctx, http.MethodPost, "/cgi/PortMirroring.cgi", form); err != nil {
		return switches.Result{}, uncertain(err)
	}
	if err := d.checkIdentity(ctx); err != nil {
		return switches.Result{}, uncertain(err)
	}
	actual, err := d.readMirror(ctx)
	if err != nil {
		return switches.Result{}, uncertain(err)
	}
	state, err := d.readWriteState(ctx)
	if err != nil {
		return switches.Result{}, uncertain(err)
	}
	if err := state.checkPorts(affected); err != nil {
		return switches.Result{}, uncertain(err)
	}
	if actual != after || !fresh.sameConfig(state) {
		return switches.Result{}, uncertain(fmt.Errorf("native readback did not match the EdgeSmart mirror change"))
	}
	result.After = actual.resource()
	return result, nil
}

func (m nativeMirror) references(index int) bool {
	return m.direction != 0 && (m.destination == index+1 || m.sources[index] == '1')
}

func (d *device) overlayMirror(before nativeMirror, intent switches.MirrorIntent) (nativeMirror, error) {
	row := before.resource()
	if intent.Enabled != nil {
		if !*intent.Enabled {
			// The stock disable request is not a reset. Verify the raw
			// destination and mask remain unchanged on independent readback.
			before.direction = 0
			return before, nil
		}
		row.Enabled = true
	}
	if intent.DestinationPort != nil {
		row.DestinationPort = *intent.DestinationPort
	}
	if intent.RXSourcePorts != nil {
		row.RXSourcePorts = *intent.RXSourcePorts
	}
	if intent.TXSourcePorts != nil {
		row.TXSourcePorts = *intent.TXSourcePorts
	}
	sourceCount := len(row.RXSourcePorts) + len(row.TXSourcePorts)
	if !row.Enabled && intent.DestinationPort == nil && sourceCount == 0 {
		return before, nil
	}
	destination := d.portIndex(row.DestinationPort)
	if !row.Enabled || destination < 0 || sourceCount == 0 {
		return nativeMirror{}, fmt.Errorf("%w: enabled mirroring requires a physical destination and one or more sources", switches.ErrInvalidRequest)
	}
	rx, err := d.mirrorSourceMask(row.RXSourcePorts, destination)
	if err != nil {
		return nativeMirror{}, err
	}
	tx, err := d.mirrorSourceMask(row.TXSourcePorts, destination)
	if err != nil {
		return nativeMirror{}, err
	}
	next := nativeMirror{destination: destination + 1}
	switch {
	case len(row.RXSourcePorts) == 0:
		next.direction, next.sources = 2, tx
	case len(row.TXSourcePorts) == 0:
		next.direction, next.sources = 1, rx
	case rx == tx:
		next.direction, next.sources = 3, rx
	default:
		return nativeMirror{}, fmt.Errorf("%w: EdgeSmart uses the same source mask for both mirror directions", switches.ErrUnsupported)
	}
	return next, nil
}

func (d *device) mirrorSourceMask(ports []string, destination int) (string, error) {
	mask := []byte(strings.Repeat("0", d.ports))
	for _, id := range ports {
		index := d.portIndex(id)
		if index < 0 || index == destination || mask[index] == '1' {
			return "", fmt.Errorf("%w: invalid, duplicate, or destination port %q in mirror sources", switches.ErrInvalidRequest, id)
		}
		mask[index] = '1'
	}
	return string(mask), nil
}
