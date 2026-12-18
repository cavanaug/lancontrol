package openwrt

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/cavanaug/switchctl/internal/wireless"
)

var mutationSectionName = regexp.MustCompile(`^[a-zA-Z0-9_]{1,63}$`)

const wlanSectionPrefix = "wifictl_"

type sensitiveMutationRunner interface {
	RunTransaction(context.Context, string, string, string, func(context.Context, string)) (string, error)
}

const wlanMutationVerification = "saved_configuration_and_runtime_wlan_metadata"

func (d *Device) addWriteCapabilities(caps *wireless.Capabilities) {
	_, private := d.session.(sensitiveMutationRunner)
	if private && d.identity.Board == qualifiedBoard && d.identity.Firmware == qualifiedFirmware {
		caps.WLANWrite = true
		caps.PPSK = d.ppskCapable
		caps.CredentialVLAN = d.credentialVLANCapable
	}
	d.addRadioWriteCapability(caps)
}

type mutationOptions map[string]any

func (o mutationOptions) value(name string) string {
	value, _ := o[name].(string)
	return value
}

type wlanInstance struct {
	section string
	radio   string
	network string
	key     string
	keys    []stationCredential // PPSK credentials; mutually exclusive with key.
	vlans   map[int]string      // Per-credential existing AP network attachments.
}

// The native transaction accepts only managed wifi-iface, wifi-station and wifi-vlan
// sections. Option is empty when creating or deleting the section itself.
type wlanEdit struct {
	Section string `json:"section"`
	Option  string `json:"option,omitempty"`
	Value   string `json:"value,omitempty"`
	Delete  bool   `json:"delete,omitempty"`
}

type wlanCandidate struct {
	config        mutationConfigState
	runtime       mutationRuntimeState
	runtimeDigest string
	stationFiles  map[string]string
	attachments   map[string]vlanAttachment
	current       map[string]wlanInstance // keyed by radio
	desired       map[string]wlanInstance
	edits         []wlanEdit
	change        wireless.Change
}

func (d *Device) Mutate(ctx context.Context, req wireless.Mutation, apply bool) (wireless.Change, error) {
	if err := req.Validate(); err != nil {
		return wireless.Change{}, err
	}
	caps := wireless.Capabilities{Bands: []wireless.Band{wireless.Band5GHz}}
	d.addWriteCapabilities(&caps)
	if err := req.CheckCapabilities(caps); err != nil {
		return wireless.Change{}, err
	}
	if req.Operation == wireless.UpdateRadio {
		return d.mutateRadio(ctx, *req.Radio, apply)
	}
	ssid := req.SSID
	if req.WLAN != nil {
		ssid = req.WLAN.SSID
		if req.WLAN.Security != wireless.WPA2 {
			return wireless.Change{}, wireless.Unsupported("OpenWrt WLAN writes require WPA2-Personal")
		}
	}
	if strings.ContainsFunc(ssid, unicode.IsControl) {
		return wireless.Change{}, &wireless.Failure{Code: "invalid_request", Message: "OpenWrt WLAN mutations do not support control characters in the SSID"}
	}

	candidate, err := d.planWLAN(ctx, req, ssid)
	if err != nil || !candidate.change.Changed {
		return candidate.change, err
	}
	if !apply {
		if _, err := candidate.writeCommand(); err != nil {
			return wireless.Change{}, err
		}
		return candidate.change, nil
	}
	fresh, err := d.planWLAN(ctx, req, ssid)
	if err != nil {
		return wireless.Change{}, err
	}
	if !reflect.DeepEqual(candidate, fresh) {
		return wireless.Change{}, wlanConflict("OpenWrt WLAN state changed while planning; read the device and try again")
	}
	// The device-side transaction also compares persisted files and live
	// attachment evidence while holding a lock shared by all SSH clients.
	return d.applyWLAN(ctx, candidate, ssid)
}

func wlanConflict(message string) error {
	return &wireless.Failure{Code: "conflict", Message: message}
}

func ownedWLANSection(ssid, radio string) string {
	digest := sha256.Sum256([]byte(ssid))
	return wlanSectionPrefix + hex.EncodeToString(digest[:12]) + "_" + radio
}

func (d *Device) planWLAN(ctx context.Context, req wireless.Mutation, ssid string) (wlanCandidate, error) {
	config, err := d.readMutationConfig(ctx)
	if err != nil {
		return wlanCandidate{}, err
	}
	current := make(map[string]wlanInstance)
	for name, section := range config.Wireless {
		if section.value(".type") != "wifi-iface" || section.value("ssid") != ssid {
			continue
		}
		instance, err := managedWLANInstance(name, section, ssid, config.Wireless)
		if err != nil {
			return wlanCandidate{}, err
		}
		current[instance.radio] = instance
	}
	if req.Operation == wireless.CreateWLAN && len(current) != 0 {
		return wlanCandidate{}, wlanConflict("a WLAN with this exact SSID already exists")
	}
	if req.Operation != wireless.CreateWLAN && len(current) == 0 {
		return wlanCandidate{}, &wireless.Failure{Code: "not_found", Message: "no managed WLAN has this exact SSID"}
	}
	runtime, runtimeDigest, err := d.readMutationRuntime(ctx)
	if err != nil {
		return wlanCandidate{}, err
	}
	for radio, state := range runtime {
		for _, iface := range state.Interfaces {
			instance, managed := current[radio]
			if iface.SSID == ssid && (!managed || instance.section != iface.Section) {
				return wlanCandidate{}, wlanConflict("the exact SSID is already present in an unexpected runtime interface")
			}
		}
	}
	candidate := wlanCandidate{
		config: config, runtime: runtime, runtimeDigest: runtimeDigest, current: current,
		desired: make(map[string]wlanInstance), attachments: make(map[string]vlanAttachment),
		change: wireless.Change{Resource: "wlan", Steps: []string{}},
	}
	var prior wlanInstance
	for _, instance := range current {
		if prior.section != "" && (prior.key != instance.key || !slices.Equal(prior.keys, instance.keys) ||
			prior.network != instance.network || !maps.Equal(prior.vlans, instance.vlans)) {
			return wlanCandidate{}, wlanConflict("the same SSID has inconsistent credentials or network attachments")
		}
		prior = instance
	}
	if prior.section != "" {
		if len(prior.vlans) != 0 && !d.credentialVLANCapable {
			return wlanCandidate{}, wireless.Unsupported("per-credential VLANs are not qualified for this profile")
		}
		if len(prior.vlans) == 0 {
			attachment, err := d.resolveVLAN(ctx, config.Network, prior.network, 0)
			if err != nil {
				return wlanCandidate{}, err
			}
			candidate.attachments[attachment.network] = attachment
		}
		for vid, network := range prior.vlans {
			attachment, err := d.resolveVLAN(ctx, config.Network, network, vid)
			if err != nil {
				return wlanCandidate{}, err
			}
			candidate.attachments[network] = attachment
		}
		if !runtimeHasWLAN(runtime, current, ssid) {
			return wlanCandidate{}, wlanConflict("saved and running configurations of the managed WLAN differ")
		}
		files, ok := d.stationKeyDigests(ctx, runtime, current, nil)
		if !ok {
			return wlanCandidate{}, wlanConflict("saved and running configurations of the managed WLAN differ")
		}
		candidate.stationFiles = files
	}
	if req.WLAN != nil {
		if err := d.planDesiredWLAN(ctx, &candidate, *req.WLAN, prior); err != nil {
			return wlanCandidate{}, err
		}
	}
	candidate.planEdits(ssid)
	if !candidate.change.Changed {
		candidate.change.Verification = wlanMutationVerification
	}
	return candidate, nil
}

func managedWLANInstance(name string, section mutationOptions, ssid string, config map[string]mutationOptions) (wlanInstance, error) {
	instance := wlanInstance{section: name, radio: section.value("device"), network: section.value("network"), key: section.value("key")}
	if section[".anonymous"] != false || instance.radio != qualified5GHzRadio ||
		!mutationSectionName.MatchString(name) || name != ownedWLANSection(ssid, instance.radio) {
		return wlanInstance{}, wlanConflict("the exact SSID includes a WLAN section that is not managed by wifictl")
	}
	if section.value("mode") != "ap" || section.value("encryption") != "psk2" {
		return wlanInstance{}, wlanConflict("the exact SSID is outside the managed WPA2 scope")
	}
	for option := range section {
		switch option {
		case ".name", ".type", ".anonymous", ".index", "device", "network", "mode", "encryption", "ssid", "key", "dynamic_vlan":
		default:
			return wlanInstance{}, wlanConflict("the managed WLAN contains options outside the qualified write scope")
		}
	}
	keys, err := managedStationKeys(config, name)
	if err != nil {
		return wlanInstance{}, err
	}
	vlans, err := managedCredentialVLANs(config, name)
	if err != nil {
		return wlanInstance{}, err
	}
	if !credentialVLANsMatch(keys, vlans) {
		return wlanInstance{}, wlanConflict("saved station VLANs do not match the WLAN's attachments")
	}
	if len(vlans) != 0 {
		if section.value("dynamic_vlan") != "2" || section["network"] != nil {
			return wlanInstance{}, wlanConflict("per-credential VLANs require a BSS with no fallback network")
		}
	} else if section["dynamic_vlan"] != nil || !mutationSectionName.MatchString(instance.network) {
		return wlanInstance{}, wlanConflict("the exact SSID is outside the managed WPA2 scope")
	}
	if len(keys) == 0 && !qualifiedWLANKey(instance.key) || len(keys) > 0 && (len(keys) < 2 || section["key"] != nil) {
		return wlanInstance{}, wlanConflict("the managed WLAN has incomplete or conflicting credentials")
	}
	instance.keys, instance.vlans = keys, vlans
	return instance, nil
}

func qualifiedWLANKey(key string) bool {
	return len(key) >= 8 && len(key) <= 63 &&
		!strings.ContainsFunc(key, func(r rune) bool { return r < ' ' || r > '~' })
}

func (d *Device) planDesiredWLAN(ctx context.Context, candidate *wlanCandidate, desired wireless.WLAN, prior wlanInstance) error {
	key, keys, network, vlans := prior.key, prior.keys, prior.network, prior.vlans
	vlan := desired.VLAN
	if len(desired.Credentials) != 0 {
		vlan = desired.EffectiveVLAN(desired.Credentials[0])
		key, keys, vlans = desired.Credentials[0].Passphrase, nil, nil
		if len(desired.Credentials) > 1 {
			key = ""
			split := slices.ContainsFunc(desired.Credentials, func(credential wireless.Credential) bool {
				return *desired.EffectiveVLAN(credential) != *vlan
			})
			if split {
				var err error
				vlans, err = d.planCredentialVLANs(ctx, candidate, desired)
				if err != nil {
					return err
				}
			}
			for _, credential := range desired.Credentials {
				station := stationCredential{key: credential.Passphrase}
				if split {
					station.vid = *desired.EffectiveVLAN(credential)
				}
				keys = append(keys, station)
			}
			slices.SortFunc(keys, func(a, b stationCredential) int { return strings.Compare(a.key, b.key) })
		}
	} else if len(vlans) != 0 && vlan != nil {
		return wireless.Unsupported("changing the VLAN default on a per-credential WLAN requires the replacement credential array")
	}
	if len(keys) > 0 && !d.ppskCapable {
		return wireless.Unsupported("OpenWrt multiple credentials are not qualified for this profile")
	}
	if len(vlans) != 0 {
		network = ""
	} else if vlan != nil && candidate.attachments[network].vlan != *vlan {
		attachment, err := d.resolveVLAN(ctx, candidate.config.Network, "", *vlan)
		if err != nil {
			return err
		}
		network = attachment.network
		candidate.attachments[network] = attachment
	}
	for _, band := range desired.Bands {
		radio, err := wlanMutationRadio(candidate.config.Wireless, band)
		if err != nil {
			return err
		}
		state := candidate.runtime[radio]
		if state.Up == nil || !*state.Up || state.Pending == nil || *state.Pending {
			return wlanConflict("a requested WLAN radio is not running on the device")
		}
		name := ownedWLANSection(desired.SSID, radio)
		if _, exists := candidate.config.Wireless[name]; exists && candidate.current[radio].section != name {
			return wlanConflict("the named WLAN section is occupied by another resource")
		}
		if current := candidate.current[radio]; current.section == "" {
			keys, err := managedStationKeys(candidate.config.Wireless, name)
			if err != nil {
				return err
			}
			bindings, err := managedCredentialVLANs(candidate.config.Wireless, name)
			if err != nil {
				return err
			}
			if len(keys) > 0 || len(bindings) > 0 {
				return wlanConflict("credential or VLAN sections already reference the requested WLAN")
			}
		}
		candidate.desired[radio] = wlanInstance{section: name, radio: radio, network: network, key: key, keys: keys, vlans: vlans}
	}
	return nil
}

func wlanMutationRadio(config map[string]mutationOptions, band wireless.Band) (string, error) {
	var radio string
	for name, section := range config {
		if section.value(".type") != "wifi-device" || bandFor(section.value("band")) != band {
			continue
		}
		if radio != "" {
			return "", wlanConflict("more than one radio matches a requested band")
		}
		if section[".anonymous"] != false || name != qualified5GHzRadio ||
			section.value("type") != "mac80211" || !enabledMutationRadio(section) {
			return "", wireless.Unsupported("a requested band does not have a qualified, enabled mac80211 radio")
		}
		radio = name
	}
	if radio == "" {
		return "", wireless.Unsupported("a requested band does not have a qualified radio")
	}
	return radio, nil
}

func enabledMutationRadio(section mutationOptions) bool {
	disabled, exists := section["disabled"]
	return !exists || disabled == "0"
}

func (c *wlanCandidate) planEdits(ssid string) {
	for _, radio := range slices.Sorted(maps.Keys(c.desired)) {
		desired, current := c.desired[radio], c.current[radio]
		if current.section == "" {
			c.edits = append(c.edits,
				wlanEdit{Section: desired.section, Value: "wifi-iface"},
				wlanEdit{Section: desired.section, Option: "device", Value: radio},
				wlanEdit{Section: desired.section, Option: "mode", Value: "ap"},
				wlanEdit{Section: desired.section, Option: "ssid", Value: ssid},
				wlanEdit{Section: desired.section, Option: "encryption", Value: "psk2"},
			)
			c.change.Steps = append(c.change.Steps, "Add a named WPA2 access point on a requested radio")
		}
		if current.network != desired.network {
			c.edits = append(c.edits, wlanEdit{Section: desired.section, Option: "network", Value: desired.network, Delete: desired.network == ""})
			c.change.Steps = append(c.change.Steps, "Set the existing tagged VLAN attachment")
		}
		if current.key != desired.key {
			c.edits = append(c.edits, wlanEdit{Section: desired.section, Option: "key", Value: desired.key, Delete: desired.key == ""})
			c.change.Steps = append(c.change.Steps, "Set the WLAN credential")
		}
		c.planStationEdits(current, desired)
		if (len(current.vlans) != 0) != (len(desired.vlans) != 0) {
			c.edits = append(c.edits, wlanEdit{Section: desired.section, Option: "dynamic_vlan", Value: "2", Delete: len(desired.vlans) == 0})
		}
		c.planCredentialVLANEdits(current, desired)
	}
	for _, radio := range slices.Sorted(maps.Keys(c.current)) {
		if _, keep := c.desired[radio]; !keep {
			c.planStationEdits(c.current[radio], wlanInstance{})
			c.planCredentialVLANEdits(c.current[radio], wlanInstance{})
			c.edits = append(c.edits, wlanEdit{Section: c.current[radio].section, Delete: true})
			c.change.Steps = append(c.change.Steps, "Remove a managed access point for the selected SSID")
		}
	}
	c.change.Changed = len(c.edits) != 0
	if c.change.Changed {
		c.change.Steps = append(c.change.Steps, "Commit wireless configuration and request a netifd reload; wireless clients may be interrupted")
	}
}

func (d *Device) applyWLAN(ctx context.Context, candidate wlanCandidate, ssid string) (wireless.Change, error) {
	change := candidate.change
	command, err := candidate.writeCommand()
	if err != nil {
		return wireless.Change{}, err
	}
	if ctx.Err() != nil {
		return wireless.Change{}, wireless.Unavailable("OpenWrt WLAN mutation was canceled before apply")
	}
	// The base64 stream is reversible; send it only through the private
	// stdin-only SSH channel, without a PTY or command-line arguments.
	runner, ok := d.session.(sensitiveMutationRunner)
	if !ok {
		return wireless.Change{}, wireless.Unsupported("OpenWrt WLAN apply requires a session that protects sensitive commands")
	}
	verified := false
	status, err := runner.RunTransaction(ctx, "WLAN mutation apply", candidate.config.bootID, command, func(ctx context.Context, status string) {
		if status != "committed" && status != "reload_failed" {
			return
		}
		readback, err := d.readMutationConfig(ctx)
		if err == nil && persistedWLANMatches(candidate, readback, ssid) {
			change.SavedConfigurationVerified = true
			verified = status == "committed" && d.verifyWLANRuntime(ctx, candidate, ssid)
		}
	})
	if status == "not_started" {
		return wireless.Change{}, wireless.Unavailable("could not open a verified OpenWrt WLAN write channel")
	}
	needsAcknowledgement := candidate.needsPPSKReloadAcknowledgement()
	if err == nil {
		switch status {
		case "busy":
			return wireless.Change{}, wlanConflict("another wifictl apply holds the device lock")
		case "stale":
			return wireless.Change{}, wlanConflict("OpenWrt device boot, configuration, or VLAN attachment changed before staging")
		case "committed":
			if verified && !needsAcknowledgement {
				change.Applied = true
				change.Verification = wlanMutationVerification
				return change, nil
			}
		}
	}
	message := "OpenWrt WLAN apply was attempted; configuration or reload could not be verified"
	if change.SavedConfigurationVerified {
		message = "OpenWrt saved the requested WLAN configuration, but running WLAN status could not be verified"
	}
	if verified && needsAcknowledgement {
		message = "OpenWrt saved and generated the requested credentials, but did not confirm that hostapd loaded them"
	}
	change.Verification = "uncertain"
	return change, &wireless.Failure{Code: "apply_uncertain", Message: message}
}

func persistedWLANMatches(candidate wlanCandidate, readback mutationConfigState, ssid string) bool {
	if readback.bootID != candidate.config.bootID || readback.networkHash != candidate.config.networkHash ||
		!reflect.DeepEqual(readback.Network, candidate.config.Network) {
		return false
	}
	persisted := make(map[string]wlanInstance)
	for name, section := range readback.Wireless {
		if section.value(".type") == "wifi-iface" && section.value("ssid") == ssid {
			instance, err := managedWLANInstance(name, section, ssid, readback.Wireless)
			if err != nil {
				return false
			}
			persisted[instance.radio] = instance
		}
	}
	if !reflect.DeepEqual(candidate.desired, persisted) {
		return false
	}
	stationSections := make(map[string]bool)
	for _, current := range candidate.current {
		for vid := range current.vlans {
			name := credentialVLANSection(current.section, vid)
			stationSections[name] = true
			if candidate.desired[current.radio].vlans[vid] == "" {
				if _, exists := readback.Wireless[name]; exists {
					return false
				}
			}
		}
		for i := range current.keys {
			name := stationSection(current.section, i)
			stationSections[name] = true
			if i >= len(candidate.desired[current.radio].keys) {
				if _, exists := readback.Wireless[name]; exists {
					return false
				}
			}
		}
	}
	for _, desired := range candidate.desired {
		for vid := range desired.vlans {
			stationSections[credentialVLANSection(desired.section, vid)] = true
		}
		for i := range desired.keys {
			stationSections[stationSection(desired.section, i)] = true
		}
	}
	for radio, current := range candidate.current {
		if _, keep := candidate.desired[radio]; !keep {
			if _, exists := readback.Wireless[current.section]; exists {
				return false
			}
		}
	}
	// Ignoring the section index permits ordinary index shifts after a delete.
	// The native transaction independently checks the full staged/committed UCI.
	unrelated := func(config map[string]mutationOptions) map[string]mutationOptions {
		out := make(map[string]mutationOptions)
		for name, options := range config {
			if !stationSections[name] && (options.value(".type") != "wifi-iface" || options.value("ssid") != ssid) {
				copy := maps.Clone(options)
				delete(copy, ".index")
				out[name] = copy
			}
		}
		return out
	}
	return reflect.DeepEqual(unrelated(candidate.config.Wireless), unrelated(readback.Wireless))
}

func (d *Device) verifyWLANRuntime(ctx context.Context, candidate wlanCandidate, ssid string) bool {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	ticker := time.NewTicker(400 * time.Millisecond)
	defer ticker.Stop()
	for ctx.Err() == nil {
		runtime, _, err := d.readMutationRuntime(ctx)
		if err != nil {
			return false
		}
		if runtimeHasWLAN(runtime, candidate.desired, ssid) && runtimePreserved(candidate, runtime, ssid) &&
			d.verifyRuntimeStationFiles(ctx, runtime, candidate) {
			for _, before := range candidate.attachments {
				now, err := d.resolveVLAN(ctx, candidate.config.Network, before.network, before.vlan)
				if err != nil || now != before {
					return false
				}
			}
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-ticker.C:
		}
	}
	return false
}

func (d *Device) verifyRuntimeStationFiles(ctx context.Context, runtime mutationRuntimeState, candidate wlanCandidate) bool {
	files, ok := d.stationKeyDigests(ctx, runtime, candidate.desired, candidate.current)
	if !ok {
		return false
	}
	for _, radio := range runtime {
		for _, iface := range radio.Interfaces {
			if _, check := files[hostapdFile(iface.IfName, "psk")]; check && !d.hostapdBSSEnabled(ctx, iface.IfName) {
				return false
			}
		}
	}
	return true
}
