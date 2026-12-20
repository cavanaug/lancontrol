package switches

import (
	"context"
	"fmt"
)

type FirmwareImage struct {
	ID      string `json:"id"`
	Version string `json:"version,omitempty"` // Omitted for an empty image bank.
}

type FirmwareBoot struct {
	Images   []FirmwareImage `json:"images"`
	Current  string          `json:"current"`
	NextBoot string          `json:"next_boot"`
}

type ConfigurationBoot struct {
	Slots    []string `json:"slots"`
	Current  string   `json:"current"`
	NextBoot string   `json:"next_boot"`
}

type FirmwareBootReader interface {
	FirmwareBoot(context.Context) (FirmwareBoot, error)
}

type ConfigurationBootReader interface {
	ConfigurationBoot(context.Context) (ConfigurationBoot, error)
}

type BootSelection struct {
	NextBoot string `json:"next_boot"`
}

func (s *BootSelection) Validate(action, prefix string) error {
	if action != "update" || s == nil || (s.NextBoot != prefix+"1" && s.NextBoot != prefix+"2") {
		return fmt.Errorf("%w: next_boot must be %s1 or %s2", ErrInvalidRequest, prefix, prefix)
	}
	return nil
}
