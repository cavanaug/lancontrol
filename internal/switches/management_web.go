package switches

import (
	"context"
	"fmt"
)

// ManagementWeb describes web-management session settings reported by a switch.
// IdleTimeoutMinutes == 0 means inactivity timeout is disabled on profiles that
// support disabling it.
type ManagementWeb struct {
	IdleTimeoutMinutes    int  `json:"idle_timeout_minutes"`
	MinIdleTimeoutMinutes int  `json:"min_idle_timeout_minutes,omitempty"`
	MaxIdleTimeoutMinutes int  `json:"max_idle_timeout_minutes,omitempty"`
	DisableSupported      bool `json:"disable_supported,omitempty"`
}

type ManagementWebIntent struct {
	IdleTimeoutMinutes *int           `json:"idle_timeout_minutes,omitempty"`
	Expected           *ManagementWeb `json:"-"`
}

func (i ManagementWebIntent) Validate() error {
	if i.IdleTimeoutMinutes == nil || *i.IdleTimeoutMinutes < 0 {
		return fmt.Errorf("%w: management web idle_timeout_minutes must be a non-negative integer", ErrInvalidRequest)
	}
	return nil
}

func (i ManagementWebIntent) Overlay(base ManagementWeb) ManagementWeb {
	if i.IdleTimeoutMinutes != nil {
		base.IdleTimeoutMinutes = *i.IdleTimeoutMinutes
	}
	return base
}

type ManagementWebReader interface {
	ManagementWeb(context.Context) (ManagementWeb, error)
}

type ManagementWebWriter interface {
	MutateManagementWeb(context.Context, ManagementWebIntent, bool) (Result, error)
}
