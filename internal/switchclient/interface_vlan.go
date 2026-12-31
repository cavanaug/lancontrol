package switchclient

import (
	"context"
	"errors"
	"slices"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
)

// InterfaceVLAN is the port's ingress PVID and the inverse of the VLAN egress
// membership table. The PVID is independent of either membership list.
type InterfaceVLAN struct {
	Port          string `json:"port"`
	PVID          *int   `json:"pvid,omitempty"`
	TaggedVLANs   []int  `json:"tagged_vlans"`
	UntaggedVLANs []int  `json:"untagged_vlans"`
}

func (c *Client) InterfaceVLAN(ctx context.Context, id string) (InterfaceVLAN, error) {
	ctx = readsnapshot.Ensure(ctx)
	s := c.connection.Services
	if s.PortVLAN == nil || s.VLAN == nil {
		return InterfaceVLAN{}, ErrUnsupported
	}
	var inventory Inventory
	var err error
	if s.Inventory != nil {
		inventory, err = s.Inventory.Inventory(ctx)
	} else {
		inventory.Interfaces, err = c.Interfaces(ctx)
		if err == nil {
			inventory.VLANs, err = c.VLANs(ctx)
		}
	}
	if err != nil {
		return InterfaceVLAN{}, err
	}
	var port *Interface
	for _, row := range inventory.Interfaces {
		if row.Port == id {
			if port != nil {
				return InterfaceVLAN{}, errors.New("duplicate interface identity")
			}
			port = &row
		}
	}
	if port == nil {
		return InterfaceVLAN{}, ErrNotFound
	}
	result := InterfaceVLAN{Port: port.Port, PVID: port.PVID, TaggedVLANs: []int{}, UntaggedVLANs: []int{}}
	seen := make(map[int]bool, len(inventory.VLANs))
	for _, vlan := range inventory.VLANs {
		tagged, untagged := slices.Contains(vlan.Tagged, id), slices.Contains(vlan.Untagged, id)
		if seen[vlan.ID] || tagged && untagged {
			return InterfaceVLAN{}, errors.New("inconsistent VLAN membership table")
		}
		seen[vlan.ID] = true
		if tagged {
			result.TaggedVLANs = append(result.TaggedVLANs, vlan.ID)
		}
		if untagged {
			result.UntaggedVLANs = append(result.UntaggedVLANs, vlan.ID)
		}
	}
	slices.Sort(result.TaggedVLANs)
	slices.Sort(result.UntaggedVLANs)
	return result, nil
}
