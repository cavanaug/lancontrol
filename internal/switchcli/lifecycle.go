package switchcli

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/cavanaug/lancontrol/internal/shellio"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func lifecycleCommand(words []string) string {
	switch command := strings.ToLower(strings.Join(words, " ")); command {
	case "write memory", "reload":
		return command
	default:
		return ""
	}
}

func (c *console) executeLifecycle(ctx context.Context, command string) error {
	if err := shellio.CheckApply(ctx); err != nil {
		return err
	}
	if c.configuring || c.configSession != "" || c.pending() {
		return errors.New("finish any pending changes and exit configuration mode before saving or rebooting")
	}
	if command == "write memory" {
		if c.device.StartupSave == nil {
			return c.unsupported(saveCapability)
		}
		result, err := c.device.StartupSave.SaveStartup(ctx)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(c.out, "Saved startup configuration; verified %s.\n", strings.Join(result.VerifiedResources, ", "))
		return err
	}
	if c.device.Reboot == nil {
		return c.unsupported(rebootCapability)
	}
	result, err := c.device.Reboot.Reboot(ctx)
	if err == nil || errors.Is(err, switches.ErrApplyUncertain) {
		c.disconnect()
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(c.out, "Reboot verified (uptime %ds before, %ds after). Reconnect to continue.\n",
		result.UptimeBeforeSeconds, result.UptimeAfterSeconds)
	return err
}
