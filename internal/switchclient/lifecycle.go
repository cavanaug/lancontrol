package switchclient

import (
	"context"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func (c *Client) SaveStartup(ctx context.Context) (switches.StartupSaveResult, error) {
	if c.connection.StartupSave == nil {
		return switches.StartupSaveResult{}, switches.MissingWriter("startup configuration save")
	}
	return c.connection.StartupSave.SaveStartup(ctx)
}

func (c *Client) Reboot(ctx context.Context) (switches.RebootResult, error) {
	if c.connection.Reboot == nil {
		return switches.RebootResult{}, switches.MissingWriter("reboot")
	}
	return c.connection.Reboot.Reboot(ctx)
}
