package tplinkjetstream

import (
	"context"
	"errors"
	"strconv"

	"github.com/cavanaug/lancontrol/internal/switches"
)

// The shared staged VLAN editor supports these fixtures. The shared staged
// port editor accepts numeric or g-prefixed labels, so adapt the native
// unit/slot/port labels here while using the same typed mutation baseline.
type fixturePortEditor struct {
	session *fixtureSession
}

func (e fixturePortEditor) StagePort(ctx context.Context, port int) (switches.PortPlan, error) {
	return e.StagePortLabel(ctx, portLabel(port))
}

func (e fixturePortEditor) StagePortLabel(ctx context.Context, label string) (switches.PortPlan, error) {
	if n, err := strconv.Atoi(label); err == nil && n > 0 && strconv.Itoa(n) == label {
		label = portLabel(n)
	}
	state, err := e.session.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	port, ok := state.ports[label]
	if !ok {
		return nil, switches.ErrNotFound
	}
	before := port.portVLAN(label)
	return &fixturePortPlan{replay: &e.session.replay, before: before, after: before}, nil
}

type fixturePortPlan struct {
	replay        *replayMutator
	before, after switches.PortVLAN
}

func (p *fixturePortPlan) SetPVID(id int) error {
	if !validVID(id) {
		return switches.ErrInvalidRequest
	}
	p.after.PVID = id
	return nil
}

func (p *fixturePortPlan) SetAdmission(mode string) error {
	switch normal := switches.NormalizeAdmission(mode); normal {
	case "all", "tagged-only":
		p.after.Admission = normal
		return nil
	default:
		return switches.ErrUnsupported
	}
}

func (p *fixturePortPlan) Change() switches.Change {
	if p.before == p.after {
		return switches.Change{}
	}
	return switches.Change{BeforePort: &p.before, AfterPort: &p.after}
}

func (p *fixturePortPlan) Check(ctx context.Context) error {
	_, err := p.replay.Mutate(ctx, p.mutation(), false)
	return err
}

func (p *fixturePortPlan) Apply(ctx context.Context) (bool, error) {
	result, err := p.replay.Mutate(ctx, p.mutation(), true)
	return result.Changed || errors.Is(err, switches.ErrApplyUncertain), err
}

func (p *fixturePortPlan) mutation() switches.Mutation {
	intent := &switches.InterfaceIntent{Port: p.before.Port, Expected: &p.before}
	if p.before.PVID != p.after.PVID {
		intent.PVID = &p.after.PVID
	}
	if p.before.Admission != p.after.Admission {
		intent.Admission = &p.after.Admission
	}
	return switches.Mutation{Resource: "interface", Action: "update", Interface: intent}
}
