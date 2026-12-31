package switchclient

import (
	"context"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func (c *Client) CableTest(ctx context.Context, port string) (switches.CableTestResult, error) {
	if c.connection.CableTest == nil {
		return switches.CableTestResult{}, switches.MissingWriter("cable test")
	}
	return c.connection.CableTest.CableTest(ctx, port)
}
