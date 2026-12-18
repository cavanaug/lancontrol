package openwrt

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
)

const vlanObservationSeparator = "\n--wifictl-netifd--\n"
const vlanObservationCommand = `if [ -r /proc/net/vlan/config ]; then cat /proc/net/vlan/config; fi
printf '\n--wifictl-netifd--\n'
ubus call network.interface dump`

// A device name ending in ".42" or a UCI network called "vlan42" is
// insufficient evidence. Join active netifd attachments to kernel VLAN IDs.
func (d *Device) observedVLANs(ctx context.Context) map[string]int {
	text, err := d.read(ctx, "wireless VLAN attachments", vlanObservationCommand)
	if err != nil {
		return nil
	}
	native, interfaces, ok := strings.Cut(text, vlanObservationSeparator)
	if !ok {
		return nil
	}
	kernel := make(map[string]int)
	for line := range strings.SplitSeq(native, "\n") {
		fields := strings.Split(line, "|")
		if len(fields) != 3 {
			continue
		}
		name := strings.TrimSpace(fields[0])
		id, err := strconv.Atoi(strings.TrimSpace(fields[1]))
		if _, duplicate := kernel[name]; err != nil || !interfaceNamePattern.MatchString(name) || id < 0 || id > 4094 || duplicate {
			return nil
		}
		kernel[name] = id
	}
	var live struct {
		Interfaces []struct {
			Name     string `json:"interface"`
			Device   string `json:"device"`
			L3Device string `json:"l3_device"`
			Up       bool   `json:"up"`
		} `json:"interface"`
	}
	if json.Unmarshal([]byte(interfaces), &live) != nil {
		return nil
	}
	vlans := make(map[string]int)
	for _, network := range live.Interfaces {
		if id := kernel[network.Device]; network.Up && id != 0 &&
			(network.L3Device == "" || network.L3Device == network.Device) {
			vlans[network.Name] = id
		}
	}
	return vlans
}

func attachmentVLAN(networks []string, vlans map[string]int) *int {
	var id int
	for _, network := range networks {
		vid := vlans[network]
		if vid == 0 || id != 0 && id != vid {
			return nil
		}
		id = vid
	}
	if id == 0 {
		return nil
	}
	return &id
}
