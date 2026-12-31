package trendnetrest

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/switches"
)

type changeSetBaseline struct {
	device *device
	state  writeState
}

func (d *device) supportsChangeSet() bool {
	return d.writeUI && d.layer2DraftWrites && d.mac != ""
}

func (d *device) changeSet(ops []changeset.Operation[switches.Mutation]) changeset.Projected[switches.Mutation, writeState, writeStep] {
	validate := func(state writeState) error {
		for _, op := range ops {
			if access := op.Mutation.AccessVLAN; access != nil {
				if err := state.checkMembershipViews(access.Port); err != nil {
					return err
				}
				if !state.isAccessPort(access.Port) || state.ports[access.Port].PVID != access.VLAN {
					return fmt.Errorf("%w: final configuration would invalidate the access VLAN on port %s", switches.ErrConflict, access.Port)
				}
			}
		}
		return nil
	}
	return changeset.Projected[switches.Mutation, writeState, writeStep]{
		Plan: func(before writeState, op changeset.Operation[switches.Mutation]) ([]writeStep, func(writeState) any, error) {
			req := op.Mutation
			if op.Force || req.Interface != nil && req.Interface.Force {
				return nil, nil, switches.ErrUnsupported
			}
			if intent := req.Interface; intent != nil && d.profile.portNumber(intent.Port) > d.profile.physicalPorts {
				if req.Resource != "interface" || req.Action != "update" {
					return nil, nil, switches.ErrUnsupported
				}
				value, err := before.planLogicalPortNoop(*intent)
				return nil, value, err
			}
			if req.Resource == "vlan" && req.Action == "update" && req.VLAN != nil && before.unchangedProtectedVLAN(*req.VLAN) {
				id := req.VLAN.ID
				if err := req.VLAN.CheckBaseline(before.vlans[id].VLAN); err != nil {
					return nil, nil, err
				}
				return nil, func(state writeState) any { return state.vlans[id].VLAN }, nil
			}
			if req.Resource == "access_vlan" {
				if !d.supportsAccessVLAN() {
					return nil, nil, switches.ErrUnsupported
				}
				return before.planAccessVLAN(req)
			}
			if req.Resource == "lldp" {
				return before.planLLDP(req)
			}
			steps, value, _, err := d.planConfigWrite(before, req)
			return steps, value, err
		},
		Run:           d.runChangeSetSteps,
		ValidateFinal: validate,
		Verify: func(ctx context.Context, wanted writeState, steps []writeStep) error {
			return d.verifyChangeSet(ctx, wanted, steps, validate)
		},
		Uncertain: switches.ErrApplyUncertain,
	}
}

func (d *device) verifyChangeSet(ctx context.Context, wanted writeState, steps []writeStep, validate func(writeState) error) error {
	if err := d.checkWriteIdentity(ctx); err != nil {
		return err
	}
	actual, err := d.readChangeSetState(ctx, wanted.lldp != nil)
	if err != nil {
		return err
	}
	if !wanted.equalConfig(actual) {
		return fmt.Errorf("TRENDnet running configuration differs from the final draft")
	}
	if err := validate(actual); err != nil {
		return err
	}
	affected := make(map[string]bool)
	for _, step := range steps {
		for _, port := range step.affected {
			affected[port] = true
		}
	}
	return actual.checkPortMembership(slices.Sorted(maps.Keys(affected)))
}

func (d *device) runChangeSetSteps(ctx context.Context, current writeState, steps []writeStep, apply bool) (writeState, error) {
	if apply {
		return d.applySteps(ctx, current, steps, true, false)
	}
	for _, step := range steps {
		projected, err := d.applySteps(ctx, current, []writeStep{step}, false, false)
		if err != nil {
			return writeState{}, err
		}
		if step.path == vlanWritePath || step.path == "/api/delete_vlans" {
			projected = projected.projectPortMembership(step.affected)
		}
		current = projected
	}
	return current, nil
}

// During preview each native VLAN send is simulated. Project its port table
// view for the next step; actual apply still checks the two live views.
func (s writeState) projectPortMembership(affected []string) writeState {
	s.ports = maps.Clone(s.ports)
	ids := slices.Sorted(maps.Keys(s.vlans))
	for _, id := range affected {
		var tagged, untagged []string
		for _, vid := range ids {
			if slices.Contains(s.vlans[vid].Tagged, id) {
				tagged = append(tagged, strconv.Itoa(vid))
			}
			if slices.Contains(s.vlans[vid].Untagged, id) {
				untagged = append(untagged, strconv.Itoa(vid))
			}
		}
		port := s.ports[id]
		tagList, untagList := strings.Join(tagged, ","), strings.Join(untagged, ",")
		port.Tagged, port.Untagged = &tagList, &untagList
		s.ports[id] = port
	}
	return s
}

func (d *device) PreviewChangeSet(ctx context.Context, ops []changeset.Operation[switches.Mutation]) (changeset.Preview, error) {
	if !d.supportsChangeSet() {
		return changeset.Preview{}, switches.ErrUnsupported
	}
	return d.previewChangeSet(ctx, ops)
}

func (d *device) previewChangeSet(ctx context.Context, ops []changeset.Operation[switches.Mutation]) (changeset.Preview, error) {
	if err := d.checkWriteIdentity(ctx); err != nil {
		return changeset.Preview{}, err
	}
	before, err := d.readChangeSetState(ctx, changeSetIncludesLLDP(ops))
	if err != nil {
		return changeset.Preview{}, err
	}
	return d.changeSet(ops).Preview(ctx, before, ops, changeSetBaseline{d, before})
}

func (d *device) CommitChangeSet(ctx context.Context, ops []changeset.Operation[switches.Mutation], preview *changeset.Preview) (changeset.Result, error) {
	return d.CommitGuardedChangeSet(ctx, ops, preview, nil)
}

func (d *device) CommitGuardedChangeSet(ctx context.Context, ops []changeset.Operation[switches.Mutation], preview *changeset.Preview, guard func(context.Context) error) (changeset.Result, error) {
	if !d.supportsChangeSet() {
		return changeset.Result{}, switches.ErrUnsupported
	}
	return d.commitChangeSet(ctx, ops, preview, guard)
}

func (d *device) commitChangeSet(ctx context.Context, ops []changeset.Operation[switches.Mutation], preview *changeset.Preview, guard func(context.Context) error) (changeset.Result, error) {
	lock, err := lockApply(d.mac)
	if err != nil {
		return changeset.Result{}, err
	}
	defer lock.Close()
	if err := d.checkWriteIdentity(ctx); err != nil {
		return changeset.Result{}, err
	}
	before, err := d.readChangeSetState(ctx, changeSetIncludesLLDP(ops))
	if err != nil {
		return changeset.Result{}, err
	}
	if preview != nil {
		baseline, ok := preview.Baseline.(changeSetBaseline)
		if !ok || baseline.device != d || !baseline.state.equalConfig(before) {
			return changeset.Result{}, fmt.Errorf("%w: TRENDnet REST change-set preview is stale", switches.ErrConflict)
		}
	}
	if guard != nil {
		if err := guard(ctx); err != nil {
			return changeset.Result{}, err
		}
	}
	return d.changeSet(ops).Commit(ctx, before, ops)
}

func changeSetIncludesLLDP(ops []changeset.Operation[switches.Mutation]) bool {
	return slices.ContainsFunc(ops, func(op changeset.Operation[switches.Mutation]) bool {
		return op.Mutation.Resource == "lldp"
	})
}
