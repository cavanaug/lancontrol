package switchcli

import (
	"context"
	"errors"
	"fmt"

	"github.com/cavanaug/lancontrol/internal/debuglog"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func (c *console) renewExpiredSession(ctx context.Context, cause error) (retry bool, err error) {
	if !errors.Is(cause, switches.ErrSessionExpired) || errors.Is(cause, switches.ErrApplyUncertain) ||
		c.device == nil || c.credentials == nil {
		return false, cause
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	renewal, ok := c.device.Session.(switches.SessionRenewal)
	if !ok {
		return false, cause
	}
	debuglog.FromContext(ctx).Printf(3, "retry expired switch session driver=%q", c.device.Family)
	if err := renewal.RenewSession(ctx, c.credentials); err != nil {
		return false, fmt.Errorf("switch session expired; reauthentication failed: %w", err)
	}
	return true, nil
}

func (c *console) retryExpiredRead(ctx context.Context, read func() error) error {
	retry, err := c.renewExpiredSession(ctx, read())
	if retry {
		return read()
	}
	return err
}
