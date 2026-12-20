package trendnetrpc

import (
	"context"
	"fmt"
	"slices"
	"strconv"
)

// VLANChange is a typed create, update, or delete of a static VLAN.
type VLANChange struct {
	Action string
	Intent VLANIntent
}

func (c VLANChange) validate() error {
	id := c.Intent.ID
	switch c.Action {
	case "delete":
		if !validVID(id) || id == 1 {
			return fmt.Errorf("%w: only non-default VLAN IDs 2–4094 can be deleted", ErrInvalidIntent)
		}
	case "create", "update":
		if !validVID(id) || (c.Action == "create" || c.Intent.Name != "") && !printable(c.Intent.Name, 1, 32) {
			return fmt.Errorf("%w: VLAN ID must be 1–4094 and name must be 1–32 printable ASCII characters", ErrInvalidIntent)
		}
	default:
		return ErrInvalidIntent
	}
	return nil
}

type vlanWrite struct {
	action                    string
	id                        int
	transition                Transition[VLAN]
	affected, taggedAdditions []int
}

func (p *profile) planVLANWrite(before State, change VLANChange) (vlanWrite, error) {
	action, input := change.Action, change.Intent
	plan := vlanWrite{action: action, id: input.ID}
	old, present := before.VLANs[input.ID]
	if input.Expected != nil && !vlanEqual(old, *input.Expected) {
		return plan, fmt.Errorf("%w: staged VLAN changed; abort and restage", ErrConflict)
	}
	if action == "delete" {
		if !present {
			return plan, nil
		}
		for _, port := range before.Interfaces {
			if port.PVID == input.ID {
				return plan, fmt.Errorf("%w: VLAN is still used as a PVID on port %d", ErrConflict, port.Port)
			}
		}
		plan.transition = Transition[VLAN]{Changed: true, Before: &old}
		plan.affected = slices.Concat(old.Tagged, old.Untagged)
		return plan, nil
	}
	if present && action == "create" {
		return plan, fmt.Errorf("%w: VLAN already exists; import it instead of creating it", ErrConflict)
	}
	if !present && action == "update" {
		return plan, fmt.Errorf("%w: VLAN no longer exists; refresh before applying", ErrNotFound)
	}
	name := input.Name
	if name == "" {
		name = old.Name
	}
	if input.ID == 1 && old.Name != name {
		return plan, fmt.Errorf("%w: the default VLAN cannot be renamed", ErrConflict)
	}
	desired := VLAN{ID: input.ID, Name: name, Tagged: old.Tagged, Untagged: old.Untagged}
	if input.Tagged != nil {
		desired.Tagged = slices.Clone(*input.Tagged)
		slices.Sort(desired.Tagged)
	}
	if input.Untagged != nil {
		desired.Untagged = slices.Clone(*input.Untagged)
		slices.Sort(desired.Untagged)
	}
	if err := p.validateMembers(desired); err != nil {
		return plan, err
	}
	if present {
		plan.transition.Before = &old
	}
	plan.transition.Changed, plan.transition.After = !vlanEqual(old, desired), &desired
	if !plan.transition.Changed {
		return plan, nil
	}
	if !printable(desired.Name, 1, 32) {
		return plan, fmt.Errorf("%w: existing VLAN name cannot be sent in a write", ErrConflict)
	}
	for _, port := range old.Untagged {
		if !slices.Contains(desired.Untagged, port) && before.Interfaces[port].PVID == input.ID {
			return plan, fmt.Errorf("%w: move the PVID on port %d before removing its untagged membership", ErrConflict, port)
		}
	}
	plan.affected = p.changedPorts(old, desired)
	for _, port := range desired.Tagged {
		if !slices.Contains(old.Tagged, port) && !slices.Contains(old.Untagged, port) {
			plan.taggedAdditions = append(plan.taggedAdditions, port)
		}
	}
	return plan, nil
}

func (s *session) sendVLANWrite(ctx context.Context, plan vlanWrite, beforeActivate func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	vid := strconv.Itoa(plan.id)
	if plan.action == "delete" {
		// Unlike the other VLAN actions, delete takes an object, not rows.
		if err := s.action(ctx, "TaggedVLAN_Del", map[string]string{"dot1qVlanStaticVlanId": vid}, false); err != nil {
			return attempted(err)
		}
		return nil
	}
	desired := plan.transition.After
	row := map[string]string{
		"dot1qVlanStaticVlanId": vid, "dot1qVlanStaticName": desired.Name,
		"dot1qVlanStaticEgressPorts":   encodePorts(slices.Concat(desired.Tagged, desired.Untagged)),
		"dot1qVlanStaticUntaggedPorts": encodePorts(desired.Untagged),
	}
	action := "TaggedVLAN_Mod"
	if plan.action == "create" {
		// The stock UI reserves the ID before activating it. The reservation
		// is invisible in the running VLAN table.
		if err := s.action(ctx, "CreateVlanAndWait", map[string]string{"dot1qVlanStaticVlanId": vid}, true); err != nil {
			return attempted(err)
		}
		if err := beforeActivate(); err != nil {
			return attempted(fmt.Errorf("VLAN %d may still be reserved but invisible: %w", plan.id, err))
		}
		action = "TaggedVLAN_Add"
	}
	if err := s.action(ctx, action, row, true); err != nil {
		return attempted(err)
	}
	return nil
}
