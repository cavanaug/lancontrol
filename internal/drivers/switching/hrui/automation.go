package hrui

import (
	"context"
	"fmt"
	"strconv"

	"github.com/cavanaug/switchctl/internal/switches"
)

func (d *Device) Mutate(ctx context.Context, request switches.Mutation, apply bool) (switches.Result, error) {
	var plan *Plan
	var err error
	switch request.Resource {
	case "vlan":
		plan, err = d.planVLAN(ctx, request.Action, request.VLAN)
	case "interface":
		plan, err = d.planInterface(ctx, request.Action, request.Interface)
	default:
		return switches.Result{}, switches.ErrUnsupported
	}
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

func (d *Device) planVLAN(ctx context.Context, action string, intent *switches.VLANIntent) (*Plan, error) {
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
	plan, err := d.EditVLAN(ctx, intent.ID, action == "delete")
	if err != nil {
		return nil, err
	}
	_, exists := plan.before.vlans[intent.ID]
	if action == "create" && exists {
		return nil, switches.ErrConflict
	}
	if action == "update" && !exists {
		return nil, switches.ErrNotFound
	}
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

func (d *Device) planInterface(ctx context.Context, action string, intent *switches.InterfaceIntent) (*Plan, error) {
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
	plan, err := d.EditPort(ctx, port)
	if err != nil {
		return nil, err
	}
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
	if vlan, ok := p.before.vlans[p.vlanID]; ok {
		vlan.Tagged, vlan.Untagged = append([]string{}, vlan.Tagged...), append([]string{}, vlan.Untagged...)
		result.Before = vlan
	}
	if vlan, ok := after.vlans[p.vlanID]; ok {
		vlan.Tagged, vlan.Untagged = append([]string{}, vlan.Tagged...), append([]string{}, vlan.Untagged...)
		result.After = vlan
	}
	return result
}
