package switches

import (
	"context"
	"fmt"
	"slices"
	"time"
)

// CableTester runs one potentially disruptive test on a physical copper port.
// It returns the firmware's measurements from that test.
type CableTester interface {
	CableTest(context.Context, string) (CableTestResult, error)
}

type CableTestResult struct {
	Port              string          `json:"port"`
	Status            string          `json:"status,omitempty"`
	LengthMeters      *float64        `json:"length_meters,omitempty"`
	FaultMeters       *float64        `json:"fault_distance_meters,omitempty"`
	LengthRangeMeters *CableRange     `json:"length_range_meters,omitempty"`
	FaultRangeMeters  *CableRange     `json:"fault_distance_range_meters,omitempty"`
	Pairs             []CableTestPair `json:"pairs,omitempty"`
}

type CableRange struct {
	Min float64 `json:"min"`
	Max float64 `json:"max"`
}

type CableTestPair struct {
	Pair         string   `json:"pair"`
	Status       string   `json:"status"`
	LengthMeters *float64 `json:"length_meters,omitempty"`
	FaultMeters  *float64 `json:"fault_distance_meters,omitempty"`
}

// CheckCableTestPort requires positive evidence that the selected port is
// enabled and idle. Drivers separately establish the physical copper layout.
func CheckCableTestPort(port PortStatus, uplink string, lags []LAG, blocked bool) error {
	if port.Port == uplink || blocked {
		return fmt.Errorf("%w: port %s is protected", ErrConflict, port.Port)
	}
	if port.Enabled == nil || !*port.Enabled || port.LinkUp == nil || *port.LinkUp {
		return fmt.Errorf("%w: port %s must be enabled with a known down link", ErrConflict, port.Port)
	}
	for _, lag := range lags {
		if slices.Contains(lag.Members, port.Port) || slices.Contains(lag.ActiveMembers, port.Port) {
			return fmt.Errorf("%w: port %s belongs to a LAG", ErrConflict, port.Port)
		}
	}
	return nil
}

// WaitCableResult pauses only between reads; callers never retry a trigger.
func WaitCableResult(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
