package changeset

import (
	"context"
	"errors"
	"testing"
)

func TestProjectedCommitVerifiesFinalAggregate(t *testing.T) {
	uncertain := errors.New("uncertain")
	p := Projected[int, int, int]{
		Plan: func(state int, op Operation[int]) ([]int, func(int) any, error) {
			return []int{state | op.Mutation}, func(state int) any { return state }, nil
		},
		Run: func(_ context.Context, _ int, planned []int, _ bool) (int, error) {
			return planned[0], nil
		},
		Verify: func(_ context.Context, desired int, _ []int) error {
			if desired != 3 {
				t.Fatalf("final aggregate = %d, want 3", desired)
			}
			return errors.New("earlier field disappeared after the final write")
		},
		Uncertain: uncertain,
	}
	result, err := p.Commit(t.Context(), 0, []Operation[int]{{Step: 1, Mutation: 1}, {Step: 2, Mutation: 2}})
	if !errors.Is(err, uncertain) || !result.Attempted || len(result.Steps) != 2 ||
		result.Steps[0].Status != "uncertain" || result.Steps[1].Status != "uncertain" {
		t.Fatalf("result = %+v, error = %v", result, err)
	}
}
