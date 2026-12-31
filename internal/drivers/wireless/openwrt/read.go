package openwrt

import (
	"context"
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

// Both native ubus results can contain credentials. Project only the fields
// used by reads on the device, before sending anything over SSH.
// Keep physical input lines short for the BusyBox interactive shell.
const snapshotCommand = `ucode -e 'import { connect } from "ubus";
let bus = connect();
let config = bus.call("uci", "get", {config: "wireless"});
let status = bus.call("network.wireless", "status", {});
if (type(config?.values) != "object" || type(status) != "object") exit(1);
let configured = {}, running = {};
function credential_summary(id, iface) {
	let existing = id == "` + existing5GHzBSS + `" && iface.device == "radio1" && !iface[".anonymous"];
	if ((!existing && !match(id, /^lanctl_[0-9a-f]{24}_radio1$/)) || iface.mode != "ap" ||
	    iface.encryption != "psk2" || iface.wpa_psk_file || iface.ppsk)
		return null;
	let count = 0, keys = {}, vlans = [];
	let split = iface.dynamic_vlan == "2";
	if (existing && (split ? iface.network : iface.network != "` + primaryNetwork + `"))
		return null;
	for (let name, row in config.values) {
		if (row[".type"] != "wifi-station") continue;
		let scope = type(row.iface) == "string" ? [row.iface] : row.iface;
		if (length(scope) && !(id in scope)) continue;
		let mac = type(row.mac) == "string" ? [row.mac] : row.mac;
		if (index(name, id + "_s") != 0 || length(scope) != 1 || row[".anonymous"] ||
		    length(mac) != 1 || mac[0] != "00:00:00:00:00:00" ||
		    (split ? !match(row.vid ?? "", /^[1-9][0-9]{0,3}$/) || +row.vid > 4094 : row.vid) ||
		    type(row.key) != "string" || length(row.key) < 8 || length(row.key) > 63 || keys[row.key])
			return null;
		keys[row.key] = true;
		count++;
		if (split) push(vlans, +row.vid);
	}
	if (count) return !iface.key && count >= 2 && (!existing || length(filter(vlans, id => id == 1)) == 1) ?
		{count, vlans} : null;
	return type(iface.key) == "string" && length(iface.key) >= 8 && length(iface.key) <= 63 ? {count: 1} : null;
}
for (let id, r in config.values) {
	let kind = r[".type"];
	if (kind == "wifi-device") configured[id] = {type: kind, band: r.band, channel: r.channel,
		htmode: r.htmode, txpower: r.txpower, country: r.country, disabled: r.disabled};
	if (kind == "wifi-iface") {
		let credentials = credential_summary(id, r);
		configured[id] = {type: kind, device: r.device, mode: r.mode, ssid: r.ssid,
			encryption: r.encryption, network: type(r.network) == "string" ? [r.network] : r.network,
			credential_count: credentials?.count, credential_vlans: credentials?.vlans};
	}
}
for (let id, r in status) {
	let interfaces = [];
	for (let bss in r.interfaces ?? []) {
		let network = bss.config?.network;
		let vlans = [];
		for (let vlan in bss.vlans ?? []) {
			let vid = vlan.config?.vid;
			push(vlans, {ifname: vlan.ifname, vid: match(vid ?? "", /^[0-9]{1,4}$/) ? +vid : null});
		}
		push(interfaces, {section: bss.section, ifname: bss.ifname, ssid: bss.config?.ssid,
			network: type(network) == "string" ? [network] : network, vlans});
	}
	running[id] = {up: r.up, interfaces};
}
printf("%J\n", {config: configured, status: running});'`

var interfaceNamePattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,14}$`)
var countryCodePattern = regexp.MustCompile(`^[A-Z]{2}$`)

type configuredSection struct {
	Type            string   `json:"type"`
	Band            string   `json:"band"`
	Channel         string   `json:"channel"`
	Width           string   `json:"htmode"`
	TxPower         string   `json:"txpower"`
	Country         string   `json:"country"`
	Disabled        string   `json:"disabled"`
	Device          string   `json:"device"`
	Mode            string   `json:"mode"`
	SSID            string   `json:"ssid"`
	Encryption      string   `json:"encryption"`
	Networks        []string `json:"network"`
	CredentialCount *int     `json:"credential_count"`
	CredentialVLANs []int    `json:"credential_vlans"`
}

type runningRadio struct {
	Up         *bool              `json:"up"`
	Interfaces []runningInterface `json:"interfaces"`
}

type runningInterface struct {
	Section  string        `json:"section"`
	Name     string        `json:"ifname"`
	SSID     string        `json:"ssid"`
	Networks []string      `json:"network"`
	VLANs    []runningVLAN `json:"vlans"`
}

type runningVLAN struct {
	Name string `json:"ifname"`
	VID  int    `json:"vid"`
}

type wirelessSnapshot struct {
	radios     map[string]configuredSection
	interfaces map[string]configuredSection
	status     map[string]runningRadio
}

var wlanInventorySnapshot = readsnapshot.NewKey[wirelessSnapshot]("wireless-inventory", "wireless")

func (d *Device) readSnapshot(ctx context.Context) (wirelessSnapshot, error) {
	return readsnapshot.Get(ctx, &d.snapshots, wlanInventorySnapshot, 0, d.loadSnapshot)
}

func (d *Device) loadSnapshot(ctx context.Context) (wirelessSnapshot, error) {
	text, err := d.read(ctx, "Read WLAN inventory", snapshotCommand)
	if err != nil {
		return wirelessSnapshot{}, wireless.OperationFailed("could not read OpenWrt wireless inventory")
	}
	var body struct {
		Config map[string]configuredSection `json:"config"`
		Status map[string]runningRadio      `json:"status"`
	}
	if json.Unmarshal([]byte(text), &body) != nil || body.Config == nil || body.Status == nil {
		return wirelessSnapshot{}, wireless.OperationFailed("invalid OpenWrt wireless inventory")
	}
	snapshot := wirelessSnapshot{
		radios:     make(map[string]configuredSection),
		interfaces: make(map[string]configuredSection),
		status:     body.Status,
	}
	for id, section := range body.Config {
		switch section.Type {
		case "wifi-device":
			snapshot.radios[id] = section
		case "wifi-iface":
			snapshot.interfaces[id] = section
		}
	}
	names := make(map[string]bool)
	for _, radio := range body.Status {
		for _, iface := range radio.Interfaces {
			if iface.Name == "" {
				continue
			}
			if !interfaceNamePattern.MatchString(iface.Name) {
				return wirelessSnapshot{}, wireless.OperationFailed("invalid OpenWrt wireless interface name")
			}
			names[iface.Name] = true
		}
	}
	for _, radio := range body.Status {
		for _, iface := range radio.Interfaces {
			for _, vlan := range iface.VLANs {
				if vlan.Name == "" {
					continue
				}
				if !interfaceNamePattern.MatchString(vlan.Name) || names[vlan.Name] {
					return wirelessSnapshot{}, wireless.OperationFailed("invalid or duplicate OpenWrt wireless VLAN interface name")
				}
				names[vlan.Name] = true
			}
		}
	}
	return snapshot, nil
}

func (s wirelessSnapshot) country() string {
	var country string
	for _, radio := range s.radios {
		if !countryCodePattern.MatchString(radio.Country) || (country != "" && country != radio.Country) {
			return ""
		}
		country = radio.Country
	}
	return country
}

func (s wirelessSnapshot) bands() []wireless.Band {
	var bands []wireless.Band
	for _, radio := range s.radios {
		if band := bandFor(radio.Band); band != "" && !slices.Contains(bands, band) {
			bands = append(bands, band)
		}
	}
	slices.Sort(bands)
	return bands
}

func bandFor(native string) wireless.Band {
	switch native {
	case "2g":
		return wireless.Band2GHz
	case "5g":
		return wireless.Band5GHz
	case "6g":
		return wireless.Band6GHz
	default:
		return ""
	}
}

func securityFor(native string) wireless.Security {
	// OpenWrt parses the cipher suffix separately from the authentication
	// mode. Only normalize modes and suffixes supported by its generator.
	mode, cipher, hasCipher := strings.Cut(native, "+")
	if hasCipher {
		switch cipher {
		case "aes", "ccmp", "ccmp256", "tkip", "gcmp", "gcmp256",
			"tkip+aes", "tkip+ccmp", "aes+tkip", "ccmp+tkip":
		default:
			return ""
		}
	}
	switch mode {
	case "psk2":
		return wireless.WPA2
	case "sae", "psk3":
		return wireless.WPA3
	case "sae-mixed", "psk3-mixed":
		return wireless.Transition
	default:
		return ""
	}
}

func (d *Device) WLANs(ctx context.Context) ([]wireless.WLANState, error) {
	snapshot, err := d.readSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	info, err := d.displayInterfaceInfo(ctx)
	if err != nil {
		return nil, err
	}
	vlans := d.observedVLANs(ctx)
	type aggregate struct {
		state         wireless.WLANState
		firstSecurity wireless.Security
		firstNative   string
		firstNetworks []string
	}
	groups := make(map[string]*aggregate)
	for _, id := range slices.Sorted(maps.Keys(snapshot.interfaces)) {
		iface := snapshot.interfaces[id]
		if iface.Mode != "ap" || iface.SSID == "" {
			continue
		}
		band := bandFor(snapshot.radios[iface.Device].Band)
		networks := append([]string{}, iface.Networks...)
		slices.Sort(networks)
		instance := wireless.Instance{RadioID: iface.Device, Band: band, Networks: slices.Compact(networks)}
		native, security := iface.Encryption, securityFor(iface.Encryption)
		state := groups[iface.SSID]
		var count *int
		if iface.CredentialCount != nil && *iface.CredentialCount >= 1 && security == wireless.WPA2 {
			count = new(*iface.CredentialCount)
		}
		instance.Security, instance.NativeSecurity, instance.CredentialCount = security, native, count
		if state == nil {
			state = &aggregate{
				state: wireless.WLANState{
					SSID: iface.SSID, Security: security, NativeSecurity: native,
					Bands: []wireless.Band{}, CredentialCount: count,
				},
				firstSecurity: security, firstNative: native, firstNetworks: instance.Networks,
			}
			groups[iface.SSID] = state
		} else {
			state.state.CredentialCount = agreedValue(state.state.CredentialCount, count)
		}
		if state.firstSecurity != security || (security == "" && state.firstNative != native) {
			state.state.Inconsistent = true
			state.state.Security = ""
		}
		if state.firstNative != native {
			state.state.NativeSecurity = ""
		}
		if !slices.Equal(state.firstNetworks, instance.Networks) {
			// The network attachment differs. A logical network name alone
			// does not establish which VLAN the BSS serves.
			state.state.Inconsistent = true
		}
		for _, previous := range state.state.Instances {
			if previous.RadioID == instance.RadioID || band != "" && previous.Band == band {
				state.state.Inconsistent = true
				break
			}
		}
		if band != "" && !slices.Contains(state.state.Bands, band) {
			state.state.Bands = append(state.state.Bands, band)
		}
		running := snapshot.status[iface.Device]
		for _, observed := range running.Interfaces {
			if observed.Section != id || observed.Name == "" {
				continue
			}
			if observed.SSID != "" && observed.SSID != iface.SSID {
				state.state.Inconsistent = true
				continue
			}
			instance.Interface = observed.Name
			if live := info[observed.Name]; live.mode == "AP" {
				instance.BSSID = live.mac
				instance.FrequencyMHz, instance.WidthMHz = copyObservation(live.frequency), copyObservation(live.width)
				if running.Up != nil && *running.Up && observed.Networks != nil {
					networks := slices.Clone(observed.Networks)
					slices.Sort(networks)
					if slices.Equal(instance.Networks, slices.Compact(networks)) {
						instance.VLAN = attachmentVLAN(instance.Networks, vlans)
					} else {
						state.state.Inconsistent = true
					}
				}
			}
			break
		}
		instance.VLANDestinations = wlanVLANDestinations(instance, iface.CredentialVLANs, vlans)
		state.state.Instances = append(state.state.Instances, instance)
	}
	wlans := make([]wireless.WLANState, 0, len(groups))
	for _, ssid := range slices.Sorted(maps.Keys(groups)) {
		state := groups[ssid].state
		slices.Sort(state.Bands)
		state.VLAN = state.Instances[0].VLAN
		for _, instance := range state.Instances[1:] {
			state.VLAN = agreedValue(state.VLAN, instance.VLAN)
		}
		wlans = append(wlans, state)
	}
	return wlans, nil
}

func (d *Device) Radios(ctx context.Context) ([]wireless.Radio, error) {
	snapshot, err := d.readSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	info, err := d.displayInterfaceInfo(ctx)
	if err != nil {
		return nil, err
	}
	radios := make([]wireless.Radio, 0, len(snapshot.radios))
	observationsByPHY := make(map[string]phyObservation)
	for _, id := range slices.Sorted(maps.Keys(snapshot.radios)) {
		config := snapshot.radios[id]
		running := snapshot.status[id]
		var enabled *bool
		switch config.Disabled {
		case "", "0":
			enabled = new(true)
		case "1":
			enabled = new(false)
		}
		radio := wireless.Radio{
			ID: id, Band: bandFor(config.Band), Enabled: enabled,
		}
		if running.Up != nil {
			radio.Up = new(*running.Up)
		}
		if countryCodePattern.MatchString(config.Country) {
			radio.Country = config.Country
		}
		radio.Config.Channel, radio.Config.Width = config.Channel, config.Width
		radio.Config.TxPowerDBm = intValue(config.TxPower)
		var observed *interfaceObservation
		for _, iface := range running.Interfaces {
			live, ok := info[iface.Name]
			if !ok {
				continue
			}
			if observed == nil {
				observed = &live
				continue
			}
			observed.agreeWith(live)
		}
		if observed != nil {
			radio.PHY, radio.NativeWidth = observed.phy, observed.nativeWidth
			radio.Channel = copyObservation(observed.channel)
			radio.FrequencyMHz = copyObservation(observed.frequency)
			radio.WidthMHz = copyObservation(observed.width)
			radio.TxPowerDBm = copyObservation(observed.txPower)
		}
		if radio.PHY != "" {
			phy, read := observationsByPHY[radio.PHY]
			if !read {
				phy = d.phyInfo(ctx, radio.PHY)
				observationsByPHY[radio.PHY] = phy
			}
			radio.MAC, radio.Channels = phy.mac, slices.Clone(phy.channels)
		}
		radios = append(radios, radio)
	}
	return radios, nil
}

func intValue(text string) *int {
	if value, err := strconv.Atoi(text); err == nil {
		return &value
	}
	return nil
}
