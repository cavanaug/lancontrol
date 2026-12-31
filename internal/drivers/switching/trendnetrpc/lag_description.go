package trendnetrpc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

// Accept only the observed channel fields and the RPC row-count metadata.
// An extra field may provide a native label, even when its current value is empty.
func hasMemberOnlyLAGFields(raw json.RawMessage) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return false
	}
	for field := range fields {
		switch field {
		case "laPortChannelIfIndex", "laPortChannelMode", "laPortChannelMemberList",
			"laPortChannelActivePortList", "laPortChannelStandbyPortList", "Count":
		default:
			return false
		}
	}
	return true
}

func (state State) checkLAGDescriptionShape() error {
	for _, lag := range state.LAGs {
		if lag.unqualifiedDescriptionShape {
			return fmt.Errorf("%w: unqualified TRENDnet LAG description fields on po%d", ErrUnsupportedProfile, lag.ID)
		}
	}
	return nil
}

// LAGDescription derives a logical description from all configured members,
// including members that are not currently forwarding.
func (state State) LAGDescription(id int) (switches.LogicalDescription, error) {
	if id < 1 || id > len(state.LAGs) {
		return switches.LogicalDescription{}, ErrNotFound
	}
	if err := state.checkLAGDescriptionShape(); err != nil {
		return switches.LogicalDescription{}, err
	}
	lag := state.LAGs[id-1]
	result := switches.LogicalDescription{Port: "po" + strconv.Itoa(id)}
	if lag.Mode == "" || lag.Mode == "disabled" {
		return result, nil
	}
	for i, member := range lag.Members {
		port, ok := state.Interfaces[member]
		if !ok || port.Combo {
			return switches.LogicalDescription{}, fmt.Errorf("%w: missing description for LAG member %d", ErrConflict, member)
		}
		result.Members = append(result.Members, switches.LAGMemberDescription{
			Port: strconv.Itoa(member), Description: port.Description,
		})
		_, value := switches.SplitLAGMemberDescription(port.Description)
		if i == 0 {
			result.Description = value
		} else if value != result.Description {
			result.Description = ""
		}
	}
	return result, nil
}

func (c *Client) ChangeLAGDescription(ctx context.Context, id int, value string, expected []switches.LAGMemberDescription, apply bool) (switches.Result, error) {
	if c.verifiedOnly || webmgmt.VerifiedOnly(ctx) {
		return switches.Result{}, ErrUnsupportedProfile
	}
	if !printable(value, 0, 32) {
		return switches.Result{}, ErrInvalidIntent
	}
	var result switches.Result
	err := c.change(ctx, apply, func(s *session, state State) error {
		if !s.stock3284 && !s.profile.guardMemberLAGDescriptions {
			return ErrUnsupportedProfile
		}
		page, err := s.webUIPage(ctx)
		if err != nil {
			return err
		}
		if !hasPhysicalInterfaceUI(page) {
			return ErrUnsupportedProfile
		}
		before, err := state.LAGDescription(id)
		if err != nil {
			return err
		}
		if len(before.Members) == 0 {
			return fmt.Errorf("%w: po%d has no enabled LAG membership", ErrConflict, id)
		}
		if expected != nil && !slices.Equal(expected, before.Members) {
			return fmt.Errorf("%w: staged LAG membership or port descriptions changed; abort and restage", ErrConflict)
		}
		members := state.LAGs[id-1].Members
		after := switches.LogicalDescription{
			Port: before.Port, Description: value, Members: slices.Clone(before.Members),
		}
		var changes []Interface
		for i, member := range members {
			desired := state.Interfaces[member]
			desired.Description = switches.WithLAGMemberDescription(desired.Description, value)
			if !printable(desired.Description, 0, 32) {
				return fmt.Errorf("%w: port %d description including lag.desc- must fit 32 printable ASCII characters", ErrInvalidIntent, member)
			}
			after.Members[i].Description = desired.Description
			if desired != state.Interfaces[member] {
				changes = append(changes, desired)
			}
		}
		result = switches.Result{Changed: len(changes) != 0, Before: before, After: after}
		if len(changes) == 0 {
			return nil
		}
		return s.writeLAGMemberDescriptions(ctx, state, id, changes, apply)
	})
	return result, err
}

func (s *session) writeLAGMemberDescriptions(ctx context.Context, state State, id int, changes []Interface, apply bool) error {
	if _, err := s.startupBackup(ctx); err != nil {
		return err
	}
	if err := s.checkFreshLAGDescription(ctx, state); err != nil {
		return err
	}
	for _, member := range state.LAGs[id-1].Members {
		port := state.Interfaces[member]
		if slices.Contains(s.profile.protectedPorts, member) || !port.LinkKnown ||
			slices.ContainsFunc(state.LAGs, func(lag LAG) bool {
				return lag.ID != id && slices.Contains(lag.Members, member)
			}) {
			return fmt.Errorf("%w: po%d has a protected, ambiguous, or unreported member port %d", ErrConflict, id, member)
		}
	}
	// Qualify every changed member before attempting the first write.
	for _, desired := range changes {
		if _, err := s.physicalFields(ctx, state.Interfaces[desired.Port], desired); err != nil {
			return err
		}
	}
	if !apply {
		return nil
	}
	for i, desired := range changes {
		// Ordinary physical writes reject any LAG member. This operation
		// instead pins the group and permits only the verified suffix edits.
		if err := s.applyLAGMemberDescription(ctx, state, desired); err != nil {
			var writeErr *AttemptedError
			if i > 0 && !errors.As(err, &writeErr) {
				return attempted(err)
			}
			return err
		}
	}
	return nil
}

func (s *session) applyLAGMemberDescription(ctx context.Context, state State, desired Interface) error {
	if err := s.checkFreshLAGDescription(ctx, state); err != nil {
		return err
	}
	fields, err := s.physicalFields(ctx, state.Interfaces[desired.Port], desired)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.action(ctx, "Port_Set", fields, true); err != nil {
		return attempted(err)
	}
	state.Interfaces[desired.Port] = desired
	after, err := s.verify(ctx, state)
	if err != nil {
		return err
	}
	if err := after.checkLAGDescriptionShape(); err != nil {
		return attempted(err)
	}
	return nil
}

func (s *session) checkFreshLAGDescription(ctx context.Context, before State) error {
	fresh, err := s.freshConfig(ctx, before)
	if err != nil {
		return err
	}
	return fresh.checkLAGDescriptionShape()
}
