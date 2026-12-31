package switchclient

import (
	"context"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func (c *Client) PreviewChangeSet(ctx context.Context, ops []changeset.Operation[Mutation]) (changeset.Preview, error) {
	if err := c.checkChangeSet(ops); err != nil {
		return changeset.Preview{}, err
	}
	return c.connection.ChangeSet.PreviewChangeSet(ctx, ops)
}

func (c *Client) CommitChangeSet(ctx context.Context, ops []changeset.Operation[Mutation], expected *changeset.Preview) (changeset.Result, error) {
	if err := c.checkChangeSet(ops); err != nil {
		return changeset.Result{}, err
	}
	return c.connection.ChangeSet.CommitChangeSet(ctx, ops, expected)
}

func (c *Client) checkChangeSet(ops []changeset.Operation[Mutation]) error {
	if c.connection.WriteCapabilityError != nil {
		return c.connection.WriteCapabilityError
	}
	if c.connection.ChangeSet == nil {
		return switches.MissingCapability("configuration sessions")
	}
	for _, op := range ops {
		if err := ValidateMutation(op.Mutation); err != nil {
			return err
		}
		if op.Force && (!c.connection.PortProtectionForce ||
			op.Mutation.Resource != "vlan" && op.Mutation.Resource != "interface") {
			return ErrUnsupported
		}
	}
	return nil
}
