package openwrt

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"
)

const qualifiedPPSKCheck = `apk list --installed wpad-basic-mbedtls 2>/dev/null |
  grep -Fq 'wpad-basic-mbedtls-2025.08.26~ca266cc2-r7 ' &&
  grep -aq 'wpa_psk_file' /usr/sbin/hostapd &&
  grep -Fq 'function iface_wpa_stations' /usr/share/ucode/wifi/ap.uc`

const qualifiedCredentialVLANCheck = `grep -aq 'vlan_file' /usr/sbin/hostapd &&
  grep -Fq 'function iface_vlan' /usr/share/ucode/wifi/ap.uc &&
  grep -Fq 'function get_status_vlans' /lib/netifd/wireless-device.uc`

const anyStationMAC = "00:00:00:00:00:00"

type stationCredential struct {
	key string
	vid int // Zero uses the BSS network; otherwise the VLAN is enforced per station.
}

func (d *Device) probePPSK(ctx context.Context) bool {
	if !d.SupportsWLANPassphrase() {
		return false
	}
	if _, ok := d.session.(sensitiveMutationRunner); !ok {
		return false
	}
	out, err := d.session.Read(ctx, "WLAN multiple credentials support", qualifiedPPSKCheck+` && printf '%s' supported`)
	return err == nil && strings.TrimSpace(out) == "supported"
}

func (d *Device) probeCredentialVLAN(ctx context.Context) bool {
	if !d.ppskCapable {
		return false
	}
	out, err := d.session.Read(ctx, "per-credential WLAN VLAN support", qualifiedCredentialVLANCheck+` && printf '%s' supported`)
	return err == nil && strings.TrimSpace(out) == "supported"
}

func stationSection(bss string, index int) string {
	return bss + "_s" + strconv.Itoa(index+1)
}

func managedStationKeys(config map[string]mutationOptions, bss string) ([]stationCredential, error) {
	prefix := bss + "_s"
	bySlot := make(map[int]stationCredential)
	seen := make(map[string]bool)
	for name, row := range config {
		owned := strings.HasPrefix(name, prefix)
		if row.value(".type") != "wifi-station" {
			if owned {
				return nil, wlanConflict("a managed credential section name is occupied")
			}
			continue
		}
		iface, valid := stationValues(row["iface"])
		if !owned && valid && len(iface) != 0 && !slices.Contains(iface, bss) {
			continue
		}
		slot, err := strconv.Atoi(strings.TrimPrefix(name, prefix))
		mac, macOK := stationValues(row["mac"])
		key := row.value("key")
		if !owned || !valid || !slices.Equal(iface, []string{bss}) ||
			!macOK || !slices.Equal(mac, []string{anyStationMAC}) || row[".anonymous"] != false ||
			err != nil || slot < 1 || name != stationSection(bss, slot-1) ||
			!qualifiedWLANKey(key) || seen[key] {
			return nil, wlanConflict("the WLAN has ambiguous or unsupported station credentials")
		}
		var vid int
		if _, exists := row["vid"]; exists {
			vid = nativeVLANID(row.value("vid"))
			if vid == 0 {
				return nil, wlanConflict("the managed credential has an invalid VLAN ID")
			}
		}
		for option := range row {
			switch option {
			case ".name", ".type", ".anonymous", ".index", "iface", "mac", "key", "vid":
			default:
				return nil, wlanConflict("the managed credential contains options outside the qualified write scope")
			}
		}
		seen[key], bySlot[slot] = true, stationCredential{key: key, vid: vid}
	}
	var keys []stationCredential
	for i := 1; i <= len(bySlot); i++ {
		if bySlot[i].key == "" {
			return nil, wlanConflict("managed station credential sections are incomplete")
		}
		keys = append(keys, bySlot[i])
	}
	return keys, nil
}

func stationValues(value any) ([]string, bool) {
	switch value := value.(type) {
	case nil:
		return nil, true
	case string:
		if value != "" {
			return []string{value}, true
		}
	case []any:
		var values []string
		for _, entry := range value {
			item, valid := entry.(string)
			if !valid || item == "" {
				return nil, false
			}
			values = append(values, item)
		}
		return values, true
	}
	return nil, false
}

func (c *wlanCandidate) planStationEdits(current, desired wlanInstance) {
	if slices.Equal(current.keys, desired.keys) {
		return
	}
	for i, credential := range desired.keys {
		name := stationSection(desired.section, i)
		if i >= len(current.keys) {
			c.edits = append(c.edits,
				wlanEdit{Section: name, Value: "wifi-station"},
				wlanEdit{Section: name, Option: "iface", Value: desired.section},
				wlanEdit{Section: name, Option: "mac", Value: anyStationMAC},
			)
		}
		var prior stationCredential
		if i < len(current.keys) {
			prior = current.keys[i]
		}
		if prior.key != credential.key {
			c.edits = append(c.edits, wlanEdit{Section: name, Option: "key", Value: credential.key})
		}
		if prior.vid != credential.vid {
			c.edits = append(c.edits, wlanEdit{Section: name, Option: "vid", Value: strconv.Itoa(credential.vid), Delete: credential.vid == 0})
		}
	}
	for i := len(desired.keys); i < len(current.keys); i++ {
		c.edits = append(c.edits, wlanEdit{Section: stationSection(current.section, i), Delete: true})
	}
	c.change.Steps = append(c.change.Steps, "Reconcile the WLAN's private credentials")
}

// stationKeyDigests checks the generated lists and identifies the exact files
// the locked transaction must recheck. The digests stay inside the transaction.
func (d *Device) stationKeyDigests(ctx context.Context, runtime mutationRuntimeState, expected, previous map[string]wlanInstance) (map[string]string, bool) {
	files := make(map[string]string)
	for radio, wlan := range expected {
		if len(wlan.keys) == 0 && len(previous[radio].keys) == 0 && wlan.section != existing5GHzBSS {
			continue
		}
		found := false
		for _, iface := range runtime[radio].Interfaces {
			if iface.Section != wlan.section {
				continue
			}
			found = true
			if !interfaceNamePattern.MatchString(iface.IfName) {
				return nil, false
			}
			path := hostapdFile(iface.IfName, "psk")
			command := "cat " + path
			if len(wlan.keys) == 0 {
				// Reverting to a conventional WPA2 key can remove the
				// generated PPSK file instead of leaving it empty.
				command = "if [ -e " + path + " ]; then " + command + "; fi"
			}
			out, err := d.session.Read(ctx, "WLAN running credential list", command)
			if err != nil || !stationKeyFileMatches(out, wlan.keys) {
				return nil, false
			}
			if len(wlan.keys) == 0 {
				files[path] = "" // Require an absent or empty list under the write lock.
				break
			}
			digest := sha256.Sum256([]byte(out))
			files[path] = hex.EncodeToString(digest[:])
			if len(wlan.vlans) != 0 {
				path = hostapdFile(iface.IfName, "vlan")
				out, err := d.session.Read(ctx, "WLAN running VLAN list", "cat "+path)
				if err != nil || !vlanFileMatches(out, iface) {
					return nil, false
				}
				digest = sha256.Sum256([]byte(out))
				files[path] = hex.EncodeToString(digest[:])
			}
			break
		}
		if !found {
			return nil, false
		}
	}
	return files, true
}

func hostapdFile(ifname, kind string) string { return "/var/run/hostapd-" + ifname + "." + kind }

func vlanFileMatches(text string, iface mutationRuntimeInterface) bool {
	rows := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	expected := make([]string, 0, len(iface.VLANs))
	for _, vlan := range iface.VLANs {
		expected = append(expected, vlan.VID+" "+vlan.IfName)
	}
	slices.Sort(rows)
	slices.Sort(expected)
	return slices.Equal(rows, expected)
}

func (d *Device) hostapdBSSEnabled(ctx context.Context, ifname string) bool {
	var state struct {
		Status string `json:"status"`
	}
	out, err := d.session.Read(ctx, "WLAN hostapd status", "ubus call hostapd."+ifname+" get_status")
	return err == nil && json.Unmarshal([]byte(out), &state) == nil && state.Status == "ENABLED"
}

func (c wlanCandidate) needsCredentialReloadAcknowledgement() bool {
	for radio, desired := range c.desired {
		prior := c.current[radio]
		if c.nativeWLAN && prior.key != desired.key {
			return true
		}
		// A running BSS can retain its old credentials after an in-place
		// reload. This OpenWrt build does not propagate every reload result.
		if prior.section != "" && (len(prior.keys) != 0 || len(desired.keys) != 0) &&
			(!slices.Equal(prior.keys, desired.keys) || !maps.Equal(prior.vlans, desired.vlans)) {
			return true
		}
	}
	return false
}

func stationKeyFileMatches(text string, expected []stationCredential) bool {
	if len(expected) == 0 {
		return text == ""
	}
	keys := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	want := make([]string, 0, len(expected))
	for _, credential := range expected {
		line := anyStationMAC + " " + credential.key
		if credential.vid != 0 {
			line = "vlanid=" + strconv.Itoa(credential.vid) + " " + line
		}
		want = append(want, line)
	}
	slices.Sort(keys)
	slices.Sort(want)
	return slices.Equal(keys, want)
}
