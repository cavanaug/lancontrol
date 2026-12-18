package switches

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// BindStagedEdits exposes the checked mutators as console editors.
// Each bound mutator must validate its intent baseline inside its apply lock.
func (c *Connection) BindStagedEdits() {
	if c.WriteCapabilityError != nil {
		return
	}
	editor := stagedEditor{conn: c}
	if c.VLANEdit == nil && c.VLAN != nil && c.VLANWrite != nil {
		c.VLANEdit = editor
	}
	if c.PortEdit == nil && c.PortVLAN != nil && c.InterfaceWrite != nil {
		c.PortEdit = editor
	}
}

type stagedEditor struct {
	conn *Connection
}

func (e stagedEditor) StageVLAN(ctx context.Context, id int, remove bool) (VLANPlan, error) {
	if id < 1 || id > 4094 {
		return nil, ErrInvalidRequest
	}
	rows, err := e.conn.VLAN.VLANs(ctx)
	if err != nil {
		return nil, err
	}
	p := &stagedVLAN{conn: e.conn, after: VLAN{ID: id}, remove: remove}
	for _, row := range rows {
		if row.ID == id {
			p.before, p.after = row, row
			break
		}
	}
	return p, nil
}

func (e stagedEditor) StagePort(ctx context.Context, port int) (PortPlan, error) {
	return e.StagePortLabel(ctx, strconv.Itoa(port))
}

func (e stagedEditor) StagePortLabel(ctx context.Context, label string) (PortPlan, error) {
	rows, err := e.conn.PortVLAN.PortVLANs(ctx)
	if err != nil {
		return nil, err
	}
	number := strings.TrimPrefix(label, "g")
	n, err := strconv.Atoi(number)
	if err != nil || n <= 0 || strconv.Itoa(n) != number {
		return nil, fmt.Errorf("%w: expected a physical port number or g-prefixed port", ErrInvalidRequest)
	}
	for _, row := range rows {
		if row.Port == label || label == number && row.Port == "g"+label {
			return &stagedPort{conn: e.conn, before: row, after: row}, nil
		}
	}
	return nil, ErrNotFound
}

type stagedVLAN struct {
	conn          *Connection
	before, after VLAN
	remove        bool
}

func (p *stagedVLAN) SetName(name string) error {
	if p.remove || strings.TrimSpace(name) == "" {
		return ErrInvalidRequest
	}
	p.after.Name = name
	return nil
}

func (p *stagedVLAN) SetMembers(tagged bool, ports []string) error {
	if p.remove {
		return ErrInvalidRequest
	}
	if tagged {
		p.after.Tagged = slices.Clone(ports)
	} else {
		p.after.Untagged = slices.Clone(ports)
	}
	return nil
}

func (p *stagedVLAN) Change() Change {
	if p.remove {
		if p.before.ID != 0 {
			return Change{BeforeVLAN: &p.before}
		}
		return Change{}
	}
	if p.before.ID == 0 {
		return Change{AfterVLAN: &p.after}
	}
	if equalVLAN(p.before, p.after) {
		return Change{}
	}
	return Change{BeforeVLAN: &p.before, AfterVLAN: &p.after}
}

func (p *stagedVLAN) mutation() Mutation {
	intent := &VLANIntent{ID: p.after.ID, Expected: &p.before}
	action := "update"
	if p.remove {
		return Mutation{Resource: "vlan", Action: "delete", VLAN: intent}
	}
	if p.before.ID == 0 {
		action = "create"
	}
	if p.after.Name != p.before.Name {
		intent.Name = &p.after.Name
	}
	if !sameMembers(p.before.Tagged, p.after.Tagged) {
		intent.Tagged = &p.after.Tagged
	}
	if !sameMembers(p.before.Untagged, p.after.Untagged) {
		intent.Untagged = &p.after.Untagged
	}
	return Mutation{Resource: "vlan", Action: action, VLAN: intent}
}

func (p *stagedVLAN) Check(ctx context.Context) error {
	if err := p.checkCreateName(); err != nil {
		return err
	}
	_, err := p.conn.Mutate(ctx, p.mutation(), false)
	return err
}

func (p *stagedVLAN) Apply(ctx context.Context) (bool, error) {
	if err := p.checkCreateName(); err != nil {
		return false, err
	}
	result, err := p.conn.Mutate(ctx, p.mutation(), true)
	return result.Changed || errors.Is(err, ErrApplyUncertain), err
}

func (p *stagedVLAN) checkCreateName() error {
	if !p.remove && p.before.ID == 0 && p.after.Name == "" {
		return fmt.Errorf("%w: set a name before creating VLAN %d on this profile", ErrInvalidRequest, p.after.ID)
	}
	return nil
}

type stagedPort struct {
	conn          *Connection
	before, after PortVLAN
}

func (p *stagedPort) SetPVID(id int) error {
	if id < 1 || id > 4094 {
		return ErrInvalidRequest
	}
	p.after.PVID = id
	return nil
}

func (p *stagedPort) SetAdmission(mode string) error {
	if NormalizeAdmission(p.before.Admission) == "" {
		return ErrUnsupported
	}
	mode = NormalizeAdmission(mode)
	if mode == "" {
		return ErrInvalidRequest
	}
	p.after.Admission = mode
	return nil
}

func (p *stagedPort) SetIsolated(isolated bool) error {
	if !p.conn.PortIsolationWrite || p.before.Isolated == nil {
		return ErrUnsupported
	}
	p.after.Isolated = &isolated
	return nil
}

func (p *stagedPort) isolationChanged() bool {
	return p.before.Isolated != nil && *p.before.Isolated != *p.after.Isolated
}

func (p *stagedPort) Change() Change {
	if p.before.PVID == p.after.PVID && NormalizeAdmission(p.before.Admission) == NormalizeAdmission(p.after.Admission) && !p.isolationChanged() {
		return Change{}
	}
	return Change{BeforePort: &p.before, AfterPort: &p.after}
}

func (p *stagedPort) mutation() Mutation {
	intent := &InterfaceIntent{Port: p.before.Port, Expected: &p.before}
	if p.before.PVID != p.after.PVID {
		intent.PVID = &p.after.PVID
	}
	if NormalizeAdmission(p.before.Admission) != NormalizeAdmission(p.after.Admission) {
		intent.Admission = &p.after.Admission
	}
	if p.isolationChanged() {
		intent.Isolated = p.after.Isolated
	}
	return Mutation{Resource: "interface", Action: "update", Interface: intent}
}

func (p *stagedPort) Check(ctx context.Context) error {
	_, err := p.conn.Mutate(ctx, p.mutation(), false)
	return err
}

func (p *stagedPort) Apply(ctx context.Context) (bool, error) {
	result, err := p.conn.Mutate(ctx, p.mutation(), true)
	return result.Changed || errors.Is(err, ErrApplyUncertain), err
}
