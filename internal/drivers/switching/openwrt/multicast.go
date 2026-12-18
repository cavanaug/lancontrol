package openwrt

import (
	"context"
	"errors"
	"strings"

	"github.com/cavanaug/switchctl/internal/switches"
)

func (d *device) IGMPSnooping(ctx context.Context) (switches.IGMPStatus, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	// The selected Linux bridge's flag covers both IGMP and MLD. It says
	// nothing about per-VLAN policy or hardware multicast forwarding.
	command := `br="/sys/class/net/` + d.bridge + `/bridge"
[ "$(cat "$br/vlan_filtering" 2>/dev/null)" = 1 ] || exit 1
cat "$br/multicast_snooping"`
	text, err := d.session.Read(ctx, "DSA bridge multicast snooping", command)
	if err != nil {
		return switches.IGMPStatus{}, err
	}
	flag := strings.TrimSpace(text)
	if flag != "0" && flag != "1" {
		return switches.IGMPStatus{}, errors.New("invalid OpenWrt bridge multicast snooping flag")
	}
	return switches.IGMPStatus{
		Enabled: flag == "1", Groups: []switches.MulticastGroup{}, GroupsUnavailable: true,
	}, nil
}
