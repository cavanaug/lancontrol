package trendnetrest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strconv"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func (d *device) stockTopology() bool {
	p := d.profile
	return d.writeUI && p.is3102Stock() && p.hardware == "v1.0R" && p.protocol == "v3.01.347" &&
		p.portLayout == (portLayout{physicalPorts: 10, fiberPorts: 2, trunkPorts: 8})
}

func (d *device) beginTopology(ctx context.Context, apply bool) (func(), error) {
	if !d.stockTopology() || !d.layer2DraftWrites || d.mac == "" {
		return nil, switches.ErrUnsupported
	}
	return d.lockTopologyApply(ctx, apply)
}

func (d *device) lockTopologyApply(ctx context.Context, apply bool) (func(), error) {
	if !apply {
		return func() {}, nil
	}
	lock, err := lockApply(d.mac)
	if err != nil {
		return nil, err
	}
	if err := d.checkWriteIdentity(ctx); err != nil {
		lock.Close()
		return nil, err
	}
	return func() { lock.Close() }, nil
}

func (d *device) patchTopology(ctx context.Context, path string, payload any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.token == "" {
		return errors.New("TRENDnet session is closed")
	}
	if err := d.rest(ctx, http.MethodPatch, path, d.token, body, nil); err != nil {
		return fmt.Errorf("%w: TRENDnet rejected or did not acknowledge PATCH %s", switches.ErrApplyUncertain, path)
	}
	return nil
}

// Global changes require no aggregation and, by default, quiescent ports.
// Explicit RSTP maintenance still requires an exact physical-link snapshot.
func (d *device) checkTopologyPorts(ctx context.Context, s writeState, ports []string, expectedLive *[]string) error {
	if ports != nil {
		if err := s.checkPorts(ports); err != nil {
			return err
		}
		return s.checkPortMembership(ports)
	}
	groups, err := d.readLiveLAGMembership(ctx)
	if err != nil {
		return err
	}
	if len(groups) != 0 || len(s.blocked) != 1 {
		return fmt.Errorf("%w: switch-wide topology changes require no configured LAG members", switches.ErrConflict)
	}
	for id := range s.blocked {
		if s.portNumber(id) > s.physicalPorts {
			return fmt.Errorf("%w: the TRENDnet management uplink is a logical LAG", switches.ErrConflict)
		}
	}
	all := make([]string, s.physicalPorts)
	var live []string
	for i := range all {
		id := strconv.Itoa(i + 1)
		all[i] = id
		if linkUp(s.ports[id]) {
			if expectedLive == nil {
				return fmt.Errorf("%w: switch-wide topology changes require port %s to be down", switches.ErrConflict, id)
			}
			live = append(live, id)
		}
	}
	if err := switches.CheckExpectedLivePorts(expectedLive, live); err != nil {
		return err
	}
	return s.checkPortMembership(all)
}

func applyQuiescentTopology[T any](
	ctx context.Context, d *device, apply bool, path string, payload any, ports []string,
	read func(context.Context) (T, error), before, after T,
) error {
	return applyTopology(ctx, d, apply, path, payload, ports, nil, read, before, after)
}

func applyTopology[T any](
	ctx context.Context, d *device, apply bool, path string, payload any, ports []string, expectedLive *[]string,
	read func(context.Context) (T, error), before, after T,
) error {
	guard, err := d.readWriteState(ctx)
	if err != nil {
		return err
	}
	if err := d.checkTopologyPorts(ctx, guard, ports, expectedLive); err != nil || !apply {
		return err
	}
	latest, err := read(ctx)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(before, latest) {
		return fmt.Errorf("%w: TRENDnet topology configuration changed before apply", switches.ErrConflict)
	}
	fresh, err := d.readWriteState(ctx)
	if err != nil {
		return err
	}
	if !guard.equalConfig(fresh) {
		return fmt.Errorf("%w: TRENDnet protected configuration changed before apply", switches.ErrConflict)
	}
	if err := d.checkTopologyPorts(ctx, fresh, ports, expectedLive); err != nil {
		return err
	}
	if err := d.patchTopology(ctx, path, payload); err != nil {
		return err
	}
	actual, err := read(ctx)
	if err != nil || !reflect.DeepEqual(after, actual) {
		return fmt.Errorf("%w: TRENDnet topology readback differs for %s", switches.ErrApplyUncertain, path)
	}
	fresh, err = d.readWriteState(ctx)
	if err != nil || !guard.equalConfig(fresh) || d.checkTopologyPorts(ctx, fresh, ports, expectedLive) != nil {
		return fmt.Errorf("%w: affected TRENDnet topology state could not be verified", switches.ErrApplyUncertain)
	}
	return nil
}
