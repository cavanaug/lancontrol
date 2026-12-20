package trendnetrest

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/switchctl/internal/changeset"
	"github.com/cavanaug/switchctl/internal/switches"
)

type changeSetBaseline struct {
	device *device
	state  writeState
}

func (d *device) supportsChangeSet() bool {
	return d.writeUI && d.layer2DraftWrites && d.mac != ""
}

func (d *device) changeSet() changeset.Projected[switches.Mutation, writeState, writeStep] {
	return changeset.Projected[switches.Mutation, writeState, writeStep]{
		Plan: func(before writeState, op changeset.Operation[switches.Mutation]) ([]writeStep, func(writeState) any, error) {
			intent := op.Mutation.Interface
			if op.Force || intent != nil && (intent.Force ||
				d.profile.portNumber(intent.Port) > d.profile.physicalPorts) {
				return nil, nil, switches.ErrUnsupported
			}
			steps, value, _, err := d.planConfigWrite(before, op.Mutation)
			return steps, value, err
		},
		Run:       d.runChangeSetSteps,
		Verify:    d.verifyChangeSet,
		Uncertain: switches.ErrApplyUncertain,
	}
}

func (d *device) verifyChangeSet(ctx context.Context, wanted writeState, steps []writeStep) error {
	if err := d.checkWriteIdentity(ctx); err != nil {
		return err
	}
	actual, err := d.readWriteState(ctx)
	if err != nil {
		return err
	}
	if !wanted.equalConfig(actual) {
		return fmt.Errorf("TRENDnet running configuration differs from the final draft")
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
	if err := d.checkWriteIdentity(ctx); err != nil {
		return changeset.Preview{}, err
	}
	before, err := d.readWriteState(ctx)
	if err != nil {
		return changeset.Preview{}, err
	}
	return d.changeSet().Preview(ctx, before, ops, changeSetBaseline{d, before})
}

func (d *device) CommitChangeSet(ctx context.Context, ops []changeset.Operation[switches.Mutation], preview *changeset.Preview) (changeset.Result, error) {
	if !d.supportsChangeSet() {
		return changeset.Result{}, switches.ErrUnsupported
	}
	lock, err := lockApply(d.mac)
	if err != nil {
		return changeset.Result{}, err
	}
	defer lock.Close()
	if err := d.checkWriteIdentity(ctx); err != nil {
		return changeset.Result{}, err
	}
	before, err := d.readWriteState(ctx)
	if err != nil {
		return changeset.Result{}, err
	}
	if preview != nil {
		baseline, ok := preview.Baseline.(changeSetBaseline)
		if !ok || baseline.device != d || !baseline.state.equalConfig(before) {
			return changeset.Result{}, fmt.Errorf("%w: TRENDnet REST change-set preview is stale", switches.ErrConflict)
		}
	}
	return d.changeSet().Commit(ctx, before, ops)
}
