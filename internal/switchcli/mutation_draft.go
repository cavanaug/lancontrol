package switchcli

import (
	"context"
	"errors"
	"slices"

	"github.com/cavanaug/lancontrol/internal/switches"
)

// mutationDraft sends the same typed candidate to preview and apply. A
// failed apply that might have reached the switch is never retried.
type mutationDraft struct {
	connection *switches.Connection
	request    switches.Mutation
}

func (d *mutationDraft) Check(ctx context.Context) error {
	_, err := d.connection.Mutate(ctx, d.request, false)
	return err
}

func (d *mutationDraft) Apply(ctx context.Context) (bool, error) {
	result, err := d.connection.Mutate(ctx, d.request, true)
	return result.Changed || errors.Is(err, switches.ErrApplyUncertain), err
}

type settingsDraft struct {
	mutationDraft
	lines func() (before, after []string)
}

func (d *settingsDraft) Change() switches.Change {
	before, after := d.lines()
	if slices.Equal(before, after) {
		return switches.Change{}
	}
	return switches.Change{BeforeSettings: &before, AfterSettings: &after}
}

func candidateSettings[T any](device *switches.Connection, request switches.Mutation,
	before T, overlay func(T) T, render func(T) []string,
) *settingsDraft {
	return &settingsDraft{
		mutationDraft: mutationDraft{connection: device, request: request},
		lines: func() ([]string, []string) {
			return render(before), render(overlay(before))
		},
	}
}
