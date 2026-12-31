package openwrt

import (
	"context"
	"slices"
	"strings"

	"github.com/cavanaug/lancontrol/internal/wireless"
)

func nativePersonalEncryption(security wireless.Security) string {
	switch security {
	case wireless.WPA2:
		return "psk2"
	case wireless.WPA3:
		return "sae"
	case wireless.Transition:
		return "sae-mixed"
	}
	return ""
}

func nativeWLANInstance(name string, section mutationOptions, config map[string]mutationOptions) (wlanInstance, error) {
	instance := wlanInstance{
		section: name, radio: section.value("device"), encryption: section.value("encryption"), key: section.value("key"),
	}
	radio := config[instance.radio]
	if name == existing5GHzBSS || !mutationSectionName.MatchString(name) || section[".anonymous"] != false ||
		section.value("mode") != "ap" || radio[".anonymous"] != false || radio.value("type") != "mac80211" ||
		radioMutationBand(instance.radio) == "" || radioMutationBand(instance.radio) != radio.value("band") ||
		!enabledMutationRadio(radio) || !enabledMutationRadio(section) {
		return wlanInstance{}, wlanConflict("the exact SSID is not a named, enabled AP on a qualified OpenWrt radio")
	}
	if !slices.Contains([]string{"psk2", "sae", "sae-mixed"}, instance.encryption) || !qualifiedWLANKey(instance.key) {
		return wlanInstance{}, wireless.Unsupported("the OpenWrt WLAN is outside the qualified single-credential personal security modes")
	}
	networks, valid := stationValues(section["network"])
	if !valid || len(networks) != 1 || !mutationSectionName.MatchString(networks[0]) {
		return wlanInstance{}, wlanConflict("the OpenWrt WLAN does not have one named network attachment")
	}
	instance.network = networks[0]
	options, valid := stationValues(section[".option_names"])
	if !valid {
		return wlanInstance{}, wireless.OperationFailed("OpenWrt did not identify the WLAN's configured options")
	}
	for option := range section {
		options = append(options, option)
	}
	for _, option := range options {
		switch option {
		case ".option_names", ".name", ".type", ".anonymous", ".index", "device", "mode", "ssid", "encryption", "network", "key",
			"disabled", "ieee80211w", "ocv", "isolate", "hidden", "wmm", "macfilter", "maclist", "dtim_period", "maxassoc",
			"multicast_to_unicast", "short_preamble":
		default:
			return wlanInstance{}, wireless.Unsupported("the OpenWrt WLAN has native options outside the qualified write scope")
		}
	}
	for _, row := range config {
		if row.value(".type") != "wifi-station" && row.value(".type") != "wifi-vlan" {
			continue
		}
		ifaces, valid := stationValues(row["iface"])
		if !valid || len(ifaces) == 0 || slices.Contains(ifaces, name) {
			return wlanInstance{}, wlanConflict("a wireless credential or VLAN section may depend on the selected WLAN")
		}
	}
	return instance, nil
}

func (d *Device) planNativeWLAN(ctx context.Context, req wireless.Mutation, ssid string, baseline wlanBaseline, restore bool) (wlanCandidate, error) {
	current := make(map[string]wlanInstance)
	for name, section := range baseline.config.Wireless {
		if section.value(".type") != "wifi-iface" || section.value("ssid") != ssid {
			continue
		}
		instance, err := nativeWLANInstance(name, section, baseline.config.Wireless)
		if err != nil {
			return wlanCandidate{}, err
		}
		if _, exists := current[instance.radio]; exists {
			return wlanCandidate{}, wlanConflict("more than one WLAN section on the same radio has this exact SSID")
		}
		current[instance.radio] = instance
	}
	if len(current) == 0 {
		return wlanCandidate{}, &wireless.Failure{Code: "not_found", Message: "no WLAN has this exact SSID"}
	}
	if !runtimeHasWLAN(baseline.runtime, current, ssid) {
		return wlanCandidate{}, wlanConflict("saved and running configurations of the OpenWrt WLAN differ")
	}
	candidate := wlanCandidate{
		wlanBaseline: baseline, ssid: ssid, nativeWLAN: true, current: current,
		desired: make(map[string]wlanInstance), attachments: make(map[string]vlanAttachment),
		change: wireless.Change{Resource: "wlan", Steps: []string{}},
	}
	if req.WLAN != nil {
		if err := d.planNativeWLANUpdate(ctx, &candidate, *req.WLAN, restore); err != nil {
			return wlanCandidate{}, err
		}
	}
	candidate.planEdits(ssid)
	return candidate, nil
}

func (d *Device) planNativeWLANUpdate(ctx context.Context, candidate *wlanCandidate, request wireless.WLAN, restore bool) error {
	if len(request.Credentials) > 1 {
		return wireless.Unsupported("multiple credentials are outside the qualified native WLAN write scope")
	}
	if len(request.Bands) != len(candidate.current) {
		return wireless.Unsupported("updating native WLANs in place requires keeping their existing bands")
	}
	vid := request.VLAN
	if len(request.Credentials) != 0 {
		vid = request.EffectiveVLAN(request.Credentials[0])
	}
	for radio, prior := range candidate.current {
		band := bandFor(radioMutationBand(radio))
		if !slices.Contains(request.Bands, band) {
			return wireless.Unsupported("updating native WLANs in place requires keeping their existing bands")
		}
		desired := prior
		desired.encryption = nativePersonalEncryption(request.Security)
		if desired.encryption != prior.encryption {
			options := candidate.config.Wireless[prior.section]
			if options["ieee80211w"] != nil || options["ocv"] != nil && options.value("ocv") != "0" {
				return wireless.Unsupported("changing security is not qualified with explicit management frame protection or OCV settings")
			}
		}
		if len(request.Credentials) != 0 {
			desired.key = request.Credentials[0].Passphrase
		}
		// Restore promises a numeric VLAN even when it preserves the UCI
		// network. Pin that exact attachment without selecting an alias.
		sameVLAN := vid != nil && *vid == configuredNativeVLAN(candidate.config.Network, prior.network)
		if vid != nil && (restore || !sameVLAN) {
			network := ""
			if sameVLAN {
				network = prior.network
			}
			attachment, err := d.resolveVLAN(ctx, candidate.config.Network, network, *vid)
			if err != nil {
				return err
			}
			desired.network = attachment.network
			candidate.attachments[attachment.network] = attachment
		}
		candidate.desired[radio] = desired
	}
	return nil
}

func configuredNativeVLAN(network map[string]mutationOptions, name string) int {
	section := network[name]
	device, id, found := strings.Cut(section.value("device"), ".")
	if !found || section.value(".type") != "interface" {
		return 0
	}
	for _, bridge := range network {
		if bridge.value(".type") == "bridge-vlan" && bridge.value("device") == device && bridge.value("vlan") == id {
			return nativeVLANID(id)
		}
	}
	return 0
}
