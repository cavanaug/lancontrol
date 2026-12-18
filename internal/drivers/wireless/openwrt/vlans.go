package openwrt

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/switchctl/internal/wireless"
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

func wlanVLANDestinations(instance wireless.Instance, credentialVLANs []int, vlans map[string]int) []wireless.VLANDestination {
	if instance.CredentialCount != nil && *instance.CredentialCount > 1 {
		if credentialVLANs == nil {
			return nil
		}
		if len(credentialVLANs) != 0 {
			if len(credentialVLANs) != *instance.CredentialCount {
				return nil
			}
			var destinations []wireless.VLANDestination
			ids := slices.Clone(credentialVLANs)
			slices.Sort(ids)
			for _, id := range slices.Compact(ids) {
				if id < 1 || id > 4094 {
					return nil
				}
				dest := wireless.VLANDestination{ID: id}
				for name, vlan := range vlans {
					if vlan == id {
						if dest.Name != "" {
							dest.Name = "" // Multiple netifd names are ambiguous.
							break
						}
						dest.Name = name
					}
				}
				destinations = append(destinations, dest)
			}
			return destinations
		}
	}
	if instance.VLAN == nil {
		return nil
	}
	dest := wireless.VLANDestination{ID: *instance.VLAN}
	if len(instance.Networks) == 1 {
		dest.Name = instance.Networks[0]
	}
	return []wireless.VLANDestination{dest}
}
