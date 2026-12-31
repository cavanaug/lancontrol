package hrui

import (
	"context"
	"fmt"
	"strconv"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func (d *Device) Mutate(ctx context.Context, request switches.Mutation, apply bool) (switches.Result, error) {
	plan, err := d.planMutation(request, func() (switchState, error) { return d.snapshot(ctx) })
	if err != nil {
		return switches.Result{}, err
	}
	var beforeStatus, afterStatus switches.PortStatus
	if plan.port != nil {
		beforeStatus, err = d.interfaceStatus(ctx, plan.port.Port)
		if err != nil {
			return switches.Result{}, err
		}
		afterStatus = beforeStatus
	}
	if apply {
		attempted, err := plan.Apply(ctx)
		if err != nil {
			if attempted {
				return switches.Result{}, fmt.Errorf("%w: %v", switches.ErrApplyUncertain, err)
			}
			return switches.Result{}, err
		}
		if attempted && plan.port != nil {
			afterStatus = plan.verifiedStatus
		}
	} else if err := plan.Check(ctx); err != nil {
		return switches.Result{}, err
	}
	return plan.automationResult(beforeStatus, afterStatus), nil
}

func (d *Device) interfaceStatus(ctx context.Context, port string) (switches.PortStatus, error) {
	rows, err := d.PortStatus(ctx)
	if err != nil {
		return switches.PortStatus{}, err
	}
	for _, row := range rows {
		if row.Port == port {
			return row, nil
		}
	}
	return switches.PortStatus{}, fmt.Errorf("%s status is missing port %s", d.identity.Model, port)
}

func (d *Device) planMutation(request switches.Mutation, readState func() (switchState, error)) (*Plan, error) {
	switch request.Resource {
	case "vlan":
		return d.planVLAN(request.Action, request.VLAN, readState)
	case "interface":
		return d.planInterface(request.Action, request.Interface, readState)
	default:
		return nil, switches.ErrUnsupported
	}
}

func (d *Device) planVLAN(action string, intent *switches.VLANIntent, readState func() (switchState, error)) (*Plan, error) {
	if intent == nil || !validVID(intent.ID) {
		return nil, switches.ErrInvalidRequest
	}
	switch action {
	case "create":
		if intent.Name == nil {
			return nil, switches.ErrInvalidRequest
		}
	case "delete":
		if intent.ID == 1 {
			return nil, fmt.Errorf("%w: cannot delete default VLAN 1", switches.ErrConflict)
		}
	case "update":
	default:
		return nil, switches.ErrInvalidRequest
	}
	before, err := readState()
	if err != nil {
		return nil, err
	}
	_, exists := before.vlans[intent.ID]
	if action == "create" && exists {
		return nil, switches.ErrConflict
	}
	if action == "update" && !exists {
		return nil, switches.ErrNotFound
	}
	plan := d.vlanPlan(before, intent.ID, action == "delete")
	if action == "delete" {
		return plan, nil
	}
	if intent.Name != nil {
		if err := plan.SetName(*intent.Name); err != nil {
			return nil, fmt.Errorf("%w: %s", switches.ErrInvalidRequest, err)
		}
	}
	// Both membership sets are replaced together when supplied. Check
	// against the final opposing set, not against a port's old tagging.
	if intent.Tagged != nil && intent.Untagged != nil {
		plan.vlan.Tagged, plan.vlan.Untagged = nil, nil
	}
	if intent.Tagged != nil {
		if err := plan.SetMembers(true, *intent.Tagged); err != nil {
			return nil, fmt.Errorf("%w: %s", switches.ErrInvalidRequest, err)
		}
	}
	if intent.Untagged != nil {
		if err := plan.SetMembers(false, *intent.Untagged); err != nil {
			return nil, fmt.Errorf("%w: %s", switches.ErrInvalidRequest, err)
		}
	}
	return plan, nil
}

func (d *Device) planInterface(action string, intent *switches.InterfaceIntent, readState func() (switchState, error)) (*Plan, error) {
	if action != "update" || intent == nil {
		return nil, switches.ErrInvalidRequest
	}
	if intent.Description != nil || intent.Enabled != nil {
		return nil, switches.ErrUnsupported
	}
	port, err := strconv.Atoi(intent.Port)
	if err != nil || port < 1 || port > d.profile.ports || strconv.Itoa(port) != intent.Port {
		return nil, switches.ErrInvalidRequest
	}
	before, err := readState()
	if err != nil {
		return nil, err
	}
	plan := d.portPlan(before, intent.Port)
	if intent.PVID != nil {
		if err := plan.SetPVID(*intent.PVID); err != nil {
			return nil, fmt.Errorf("%w: %s", switches.ErrInvalidRequest, err)
		}
	}
	if intent.Admission != nil {
		if err := plan.SetAdmission(*intent.Admission); err != nil {
			return nil, fmt.Errorf("%w: %s", switches.ErrInvalidRequest, err)
		}
	}
	return plan, nil
}

func (p *Plan) automationResult(beforeStatus, afterStatus switches.PortStatus) switches.Result {
	after := p.desired()
	result := switches.Result{Changed: !p.before.equal(after)}
	if p.port != nil {
		before := p.before.ports[p.port.Port]
		result.Before = switches.InterfaceFromPort(before, beforeStatus)
		result.After = switches.InterfaceFromPort(*p.port, afterStatus)
		return result
	}
	result.Before = p.before.vlanResource(p.vlanID)
	result.After = after.vlanResource(p.vlanID)
	return result
}

func (s switchState) vlanResource(id int) any {
	if vlan, ok := s.vlans[id]; ok {
		vlan.Tagged, vlan.Untagged = append([]string{}, vlan.Tagged...), append([]string{}, vlan.Untagged...)
		return vlan
	}
	return nil
}
