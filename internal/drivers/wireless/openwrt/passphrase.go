package openwrt

import (
	"context"
	"strings"
	"unicode"

	"github.com/cavanaug/switchctl/internal/wireless"
)

func (d *Device) SupportsWLANPassphrase() bool {
	return d.identity.Board == qualifiedBoard && d.identity.Firmware == qualifiedFirmware
}

// WLANPassphrase returns the saved key for a single managed WPA2 WLAN.
func (d *Device) WLANPassphrase(ctx context.Context, ssid string) (string, error) {
	if !d.SupportsWLANPassphrase() {
		return "", wireless.Unsupported("reading saved WLAN passphrases is not available on this OpenWrt profile")
	}
	if !wireless.ValidSSID(ssid) || strings.ContainsFunc(ssid, unicode.IsControl) {
		return "", &wireless.Failure{Code: "invalid_request", Message: "provide one valid exact SSID"}
	}
	config, err := d.readMutationConfig(ctx, "")
	if err != nil {
		return "", err
	}
	var key string
	for name, section := range config.Wireless {
		if section.value(".type") != "wifi-iface" || section.value("ssid") != ssid {
			continue
		}
		instance, err := managedWLANInstance(name, section, ssid, config.Wireless)
		if err != nil {
			return "", err
		}
		if len(instance.keys) > 0 {
			return "", wireless.Unsupported("this WLAN has multiple credentials; no single passphrase can be displayed")
		}
		if key != "" {
			return "", wlanConflict("more than one WLAN section has this exact SSID")
		}
		key = instance.key
	}
	if key == "" {
		return "", &wireless.Failure{Code: "not_found", Message: "no managed WLAN has this exact SSID"}
	}
	return key, nil
}
