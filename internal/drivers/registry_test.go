package drivers

import (
	"context"
	"errors"
	"testing"

	"github.com/cavanaug/switchctl/internal/switches"
)

func TestRegistryFallsThroughOnlyOnUnauthenticatedFamilyMiss(t *testing.T) {
	ctx := context.Background()
	authFailure := errors.New("authentication failed")
	for _, first := range []error{switches.ErrNoMatch, authFailure} {
		t.Run(first.Error(), func(t *testing.T) {
			fallback := &switches.Connection{Family: "second family"}
			fallbackCalled := false
			registry := familyRegistry{
				func(context.Context, string, bool, switches.Credentials) (*switches.Connection, error) {
					return nil, first
				},
				func(context.Context, string, bool, switches.Credentials) (*switches.Connection, error) {
					fallbackCalled = true
					return fallback, nil
				},
			}
			connection, err := registry.open(ctx, "switch", true, nil)
			if first == switches.ErrNoMatch {
				if !fallbackCalled || connection != fallback || err != nil {
					t.Fatalf("expected fallback; got %v, %v", connection, err)
				}
				return
			}
			if fallbackCalled || connection != nil || err != authFailure {
				t.Fatalf("authentication error was not terminal: %v, %v", connection, err)
			}
		})
	}
}
