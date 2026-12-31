package trendnetrest

import (
	"context"
	"fmt"
	"slices"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func (d *device) MutateLACP(ctx context.Context, intent switches.LACPIntent, apply bool) (switches.Result, error) {
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	closeLock, err := d.beginTopology(ctx, apply)
	if err != nil {
		return switches.Result{}, err
	}
	defer closeLock()

	before, err := d.readLAGTopology(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	settings := before.config.LACP
	if intent.Expected != nil && *intent.Expected != settings {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet LACP settings changed; abort and restage", switches.ErrConflict)
	}
	target := intent.Overlay(settings)
	if !validLACPAlgorithm(target.LoadBalanceAlgorithm) {
		return switches.Result{}, fmt.Errorf("%w: unsupported TRENDnet load-balancing algorithm", switches.ErrInvalidRequest)
	}
	result := switches.Result{Changed: settings != target, Before: settings, After: target}
	if !result.Changed {
		return result, nil
	}
	after := before
	after.config.LACP = target
	payload := struct {
		Priority  int    `json:"systemPriority"`
		Algorithm string `json:"loadBalanceAlgorithm"`
	}{Priority: target.SystemPriority, Algorithm: target.LoadBalanceAlgorithm}
	if err := applyQuiescentTopology(ctx, d, apply, topologyLAGPath, payload, nil, d.readLAGTopology, before, after); err != nil {
		return switches.Result{}, err
	}
	return result, nil
}

func (d *device) MutateLACPPort(ctx context.Context, intent switches.LACPPortIntent, apply bool) (switches.Result, error) {
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	closeLock, err := d.beginTopology(ctx, apply)
	if err != nil {
		return switches.Result{}, err
	}
	defer closeLock()

	number := d.profile.portNumber(intent.Port)
	if number == 0 || number > d.profile.physicalPorts {
		return switches.Result{}, switches.ErrNotFound
	}
	before, err := d.readLAGTopology(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	settings := before.config.PortLACP[number-1]
	if intent.Expected != nil && *intent.Expected != settings {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet LACP port timeout changed; abort and restage", switches.ErrConflict)
	}
	target := switches.LACPPortConfig{Port: intent.Port, Timeout: *intent.Timeout}
	result := switches.Result{Changed: settings != target, Before: settings, After: target}
	if !result.Changed {
		return result, nil
	}
	after := before
	after.config.PortLACP = slices.Clone(before.config.PortLACP)
	after.config.PortLACP[number-1] = target
	payload := struct {
		Timeouts []nativeLACPTimeoutPatch `json:"portTimeout"`
	}{Timeouts: []nativeLACPTimeoutPatch{{Port: number, Timeout: target.Timeout}}}
	if err := applyQuiescentTopology(ctx, d, apply, topologyLAGPath, payload, []string{intent.Port}, d.readLAGTopology, before, after); err != nil {
		return switches.Result{}, err
	}
	return result, nil
}

type nativeLACPTimeoutPatch struct {
	Port    int                      `json:"portNo"`
	Timeout switches.LACPPortTimeout `json:"timeout"`
}
