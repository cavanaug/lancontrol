package openwrt

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"unicode"

	"github.com/cavanaug/lancontrol/internal/switches"
)

// The GL-MT6000 DTS labels gmac1, which uses factory MAC index 0.
const systemInfoCommand = `printf '%s\n' "$(cat /proc/sys/kernel/hostname)" "$(. /lib/functions/system.sh; get_mac_label)"; ubus call system info`

func (d *device) SystemInfo(ctx context.Context) (switches.SystemInfo, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	text, err := d.session.Command(ctx, "Read system information", systemInfoCommand)
	if err != nil {
		return switches.SystemInfo{}, err
	}
	return decodeSystemInfo(text, d.identity.Model)
}

func decodeSystemInfo(text, model string) (switches.SystemInfo, error) {
	hostname, data, _ := strings.Cut(text, "\n")
	label, status, found := strings.Cut(data, "\n")
	var native struct {
		Uptime *uint64 `json:"uptime"`
		Memory struct {
			Total     *uint64 `json:"total"`
			Free      *uint64 `json:"free"`
			Available *uint64 `json:"available"`
		} `json:"memory"`
	}
	if !found || json.Unmarshal([]byte(status), &native) != nil || native.Uptime == nil ||
		native.Memory.Total == nil || *native.Memory.Total == 0 || native.Memory.Free == nil ||
		*native.Memory.Free > *native.Memory.Total {
		return switches.SystemInfo{}, errors.New("invalid OpenWrt system uptime or memory")
	}
	out := switches.SystemInfo{
		ProductName: model, UptimeSeconds: native.Uptime,
		TotalMemoryBytes: native.Memory.Total, FreeMemoryBytes: native.Memory.Free,
	}
	if native.Memory.Available != nil && *native.Memory.Available <= *native.Memory.Total {
		out.AvailableMemoryBytes = native.Memory.Available
	}
	if label != "" {
		mac, err := net.ParseMAC(label)
		if err != nil || len(mac) != 6 || mac[0]&1 != 0 || mac.String() == "00:00:00:00:00:00" {
			return switches.SystemInfo{}, errors.New("invalid OpenWrt label MAC")
		}
		out.BaseMAC = mac.String()
	}
	if hostname != "" {
		if strings.ContainsFunc(hostname, unicode.IsControl) {
			return switches.SystemInfo{}, errors.New("invalid OpenWrt hostname")
		}
		out.Settings = &switches.SystemSettings{Name: &hostname}
	}
	return out, nil
}
