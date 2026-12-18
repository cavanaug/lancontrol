package switches

import (
	"context"
	"maps"
	"slices"
)

// VLANMembershipChanges returns the ports whose VLAN tagging or membership changes.
func VLANMembershipChanges(before, after VLAN) []string {
	changed := make(map[string]bool)
	for _, pair := range [][2][]string{{before.Tagged, after.Tagged}, {before.Untagged, after.Untagged}} {
		for _, port := range pair[0] {
			if !slices.Contains(pair[1], port) {
				changed[port] = true
			}
		}
		for _, port := range pair[1] {
			if !slices.Contains(pair[0], port) {
				changed[port] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(changed))
}

// LiveMutationPorts reports known live targets for advisory output before a
// VLAN or interface mutation. Read failures do not affect mutation validation.
func (c *Connection) LiveMutationPorts(ctx context.Context, request Mutation) []string {
	switch request.Resource {
	case "interface":
		if request.Interface != nil && !request.Interface.DescriptionOnly() {
			return c.LivePorts(ctx, []string{request.Interface.Port})
		}
	case "vlan":
		intent := request.VLAN
		if intent == nil || request.Action != "delete" && intent.Tagged == nil && intent.Untagged == nil {
			return nil
		}
		var before VLAN
		if request.Action != "create" {
			if c.VLAN == nil {
				return nil
			}
			rows, err := c.VLAN.VLANs(ctx)
			if err != nil {
				return nil
			}
			for _, row := range rows {
				if row.ID == intent.ID {
					before = row
					break
				}
			}
		}
		after := before
		if request.Action == "delete" {
			after = VLAN{}
		} else {
			if intent.Tagged != nil {
				after.Tagged = *intent.Tagged
			}
			if intent.Untagged != nil {
				after.Untagged = *intent.Untagged
			}
		}
		return c.LivePorts(ctx, VLANMembershipChanges(before, after))
	}
	return nil
}

// LivePorts returns confirmed live physical ports and aggregates among targets.
func (c *Connection) LivePorts(ctx context.Context, targets []string) []string {
	if len(targets) == 0 {
		return nil
	}
	status := make(map[string]bool)
	if c.Status != nil {
		if rows, err := c.Status.PortStatus(ctx); err == nil {
			for _, row := range rows {
				if row.LinkUp != nil {
					status[row.Port] = *row.LinkUp
				}
			}
		}
	}
	missing := slices.ContainsFunc(targets, func(port string) bool {
		_, known := status[port]
		return !known
	})
	if missing && c.LAG != nil {
		if groups, err := c.LAG.LinkAggregation(ctx); err == nil {
			for _, group := range groups {
				if len(group.ActiveMembers) != 0 {
					status[group.ID] = true
				}
			}
		}
	}
	var live []string
	for _, port := range targets {
		if status[port] {
			live = append(live, port)
		}
	}
	return live
}
