package switchclient

import "context"

// StaticVLANs returns permanent VLAN membership from a qualified static VLAN
// source. Drivers with only a general VLAN reader return ErrUnsupported.
func (c *Client) StaticVLANs(ctx context.Context) ([]VLAN, error) {
	reader, ok := c.connection.VLAN.(interface {
		StaticVLANs(context.Context) ([]VLAN, error)
	})
	if !ok {
		return nil, ErrUnsupported
	}
	vlans, err := reader.StaticVLANs(ctx)
	if err != nil {
		return nil, err
	}
	for i := range vlans {
		vlans[i].Tagged = nonNil(vlans[i].Tagged)
		vlans[i].Untagged = nonNil(vlans[i].Untagged)
	}
	return nonNil(vlans), nil
}
