package switchcli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/shellio"
	"github.com/cavanaug/lancontrol/internal/switches"
)

const (
	showManagementWebCommand = "show management web"
	webIdleTimeoutCapability = "Configure web session idle timeout"
)

func parseManagementWebCommand(words []string) (switches.Mutation, bool, error) {
	var request switches.Mutation
	if len(words) < 2 {
		return request, false, nil
	}
	no := strings.EqualFold(words[0], "no")
	if no {
		words = words[1:]
	}
	if len(words) < 2 || !strings.EqualFold(words[0], "management") || !strings.EqualFold(words[1], "web") {
		return request, false, nil
	}
	if len(words) < 3 || !strings.EqualFold(words[2], "idle-timeout") {
		return request, true, errors.New("use management web idle-timeout MINUTES or no management web idle-timeout")
	}
	var minutes int
	if no {
		if len(words) != 3 {
			return request, true, errors.New("use no management web idle-timeout")
		}
		minutes = 0
	} else {
		if len(words) != 4 {
			return request, true, errors.New("use management web idle-timeout MINUTES")
		}
		v, err := strconv.Atoi(words[3])
		if err != nil || v < 0 {
			return request, true, errors.New("web idle-timeout must be a non-negative integer in minutes")
		}
		minutes = v
	}
	intent := &switches.ManagementWebIntent{IdleTimeoutMinutes: &minutes}
	request = switches.Mutation{Resource: "management_web", Action: "update", ManagementWeb: intent}
	return request, true, intent.Validate()
}

func (c *console) configureManagementWeb(ctx context.Context, words []string) (bool, error) {
	request, handled, err := parseManagementWebCommand(words)
	if !handled || err != nil {
		return handled, err
	}
	if c.configMode != "" && c.configMode != "config" {
		return true, errors.New("select global configuration mode for web management settings")
	}
	writer, reader := c.device.ManagementWebWrite, c.device.ManagementWebRead
	if writer == nil || reader == nil {
		return true, c.unsupported(webIdleTimeoutCapability)
	}
	patch := request.ManagementWeb
	if draft, ok := c.plan.(*settingsDraft); ok && draft.request.ManagementWeb != nil {
		draft.request.ManagementWeb.IdleTimeoutMinutes = patch.IdleTimeoutMinutes
		return true, nil
	}
	if c.pending() {
		return true, errors.New("finish the pending change before editing web management settings")
	}
	err = c.retryExpiredRead(ctx, func() error {
		before, err := reader.ManagementWeb(ctx)
		if err != nil {
			return err
		}
		if err := validateManagementWebTarget(before, *patch.IdleTimeoutMinutes); err != nil {
			return err
		}
		patch.Expected = &before
		c.plan = candidateSettings(c.device, request, before, func(base switches.ManagementWeb) switches.ManagementWeb {
			return patch.Overlay(base)
		}, managementWebLines)
		c.stagedTarget = ""
		return nil
	})
	return true, err
}

func validateManagementWebTarget(current switches.ManagementWeb, minutes int) error {
	if minutes == 0 {
		if current.MinIdleTimeoutMinutes > 0 && !current.DisableSupported {
			return fmt.Errorf("%w: disabling web idle timeout is unsupported on this switch (minimum %d minutes)",
				switches.ErrUnsupported, current.MinIdleTimeoutMinutes)
		}
		return nil
	}
	if current.MinIdleTimeoutMinutes > 0 && minutes < current.MinIdleTimeoutMinutes {
		return fmt.Errorf("%w: web idle timeout must be at least %d minutes", switches.ErrInvalidRequest, current.MinIdleTimeoutMinutes)
	}
	if current.MaxIdleTimeoutMinutes > 0 && minutes > current.MaxIdleTimeoutMinutes {
		return fmt.Errorf("%w: web idle timeout must be at most %d minutes", switches.ErrInvalidRequest, current.MaxIdleTimeoutMinutes)
	}
	return nil
}

func managementWebLines(cfg switches.ManagementWeb) []string {
	return []string{fmt.Sprintf("management web idle-timeout %d", cfg.IdleTimeoutMinutes)}
}

func showManagementWeb(out io.Writer, cfg switches.ManagementWeb) error {
	table := shellio.NewTable(out, "Web Management", "Value")
	switch cfg.IdleTimeoutMinutes {
	case 0:
		table.Row("Idle timeout", "disabled (0 minutes)")
	case 1:
		table.Row("Idle timeout", "1 minute")
	default:
		table.Row("Idle timeout", fmt.Sprintf("%d minutes", cfg.IdleTimeoutMinutes))
	}
	return table.Flush()
}
