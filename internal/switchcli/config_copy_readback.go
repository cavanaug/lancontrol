package switchcli

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
)

// Copy checks read-only statements against the same typed running values used
// by show running-config. Matching statements assert state; they never write.
func (c *console) checkConfigCopyAssertions(ctx context.Context, reads []runningConfigRead, assertions []configCopyAssertion) ([]error, error) {
	if len(assertions) == 0 {
		return nil, nil
	}
	view, err := c.readRunningConfig(readsnapshot.Bypass(ctx), reads)
	if err != nil {
		return nil, err
	}
	var mismatches []error
	for _, assertion := range assertions {
		if !assertion.matches(view) {
			mismatches = append(mismatches, fmt.Errorf("line %d: %w: setting cannot be written in this change set and does not match running configuration",
				assertion.line, switches.ErrUnsupported))
		}
	}
	return mismatches, nil
}

func (c *console) verifyConfigCopyAssertions(ctx context.Context, reads []runningConfigRead, assertions []configCopyAssertion) error {
	mismatches, err := c.checkConfigCopyAssertions(ctx, reads, assertions)
	if err != nil {
		return err
	}
	if err := errors.Join(mismatches...); err != nil {
		return fmt.Errorf("%w: %v", switches.ErrConflict, err)
	}
	return nil
}

func (a configCopyAssertion) matches(view configurationView) bool {
	switch {
	case a.vlan != 0:
		for _, vlan := range view.vlans {
			if vlan.ID == a.vlan {
				return (a.name == nil || *a.name == vlan.Name) &&
					(a.tagged == nil || slices.Equal(slices.Sorted(slices.Values(*a.tagged)), slices.Sorted(slices.Values(vlan.Tagged))))
			}
		}
		return false
	case a.port != "":
		port := a.port
		if strings.HasPrefix(a.text, "ip address ") && (strings.EqualFold(port, view.managementPort) ||
			strings.EqualFold(port, view.managementAlias)) {
			port = view.managementPort
		}
		return eosNameToken(port) && slices.Contains(view.interfaceSettings(port), a.text)
	default:
		return slices.Contains(view.globals, a.text) || slices.Contains(view.afterInterfaces, a.text)
	}
}
