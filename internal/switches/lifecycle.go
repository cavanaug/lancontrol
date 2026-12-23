package switches

import "context"

// StartupSaver persists running configuration and verifies the selected
// next-boot configuration. The result names the settings verified by readback.
type StartupSaver interface {
	SaveStartup(context.Context) (StartupSaveResult, error)
}

type StartupSaveResult struct {
	Slot              string   `json:"slot,omitempty"`
	VerifiedResources []string `json:"verified_resources"`
}

// Rebooter restarts the switch without implicitly saving. Success requires
// authenticated readback from the same switch and evidence of a fresh boot.
type Rebooter interface {
	Reboot(context.Context) (RebootResult, error)
}

type RebootResult struct {
	UptimeBeforeSeconds uint64 `json:"uptime_before_seconds"`
	UptimeAfterSeconds  uint64 `json:"uptime_after_seconds"`
}
