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

const (
	wlanSectionPrefix = "wifictl_"
	existing5GHzBSS   = "default_radio1"
)

type sensitiveMutationRunner interface {
	RunTransaction(context.Context, string, string, string, func(context.Context, string)) (string, error)
}

const wlanMutationVerification = "saved_configuration_and_runtime_wlan_metadata"

func (d *Device) addWriteCapabilities(caps *wireless.Capabilities) {
	_, private := d.session.(sensitiveMutationRunner)
	if private && d.identity.Board == qualifiedBoard && d.identity.Firmware == qualifiedFirmware {
		caps.WLANWrite = true
		caps.ChangeSetWrite = true
		caps.PPSK = d.ppskCapable
		caps.CredentialVLAN = d.credentialVLANCapable
		caps.RegulatoryWrite = len(d.radioWriteRadios) == 2
		caps.ClientDisconnect = true
	}
	d.addRadioWriteCapability(caps)
}

type mutationOptions map[string]any

func (o mutationOptions) value(name string) string {
	value, _ := o[name].(string)
	return value
}

type wlanInstance struct {
	section    string
	radio      string
	network    string
	key        string
	encryption string              // Empty for the existing managed WPA2 path.
	keys       []stationCredential // PPSK credentials; mutually exclusive with key.
	vlans      map[int]string      // Per-credential existing AP network attachments.
}

// SSID and Radio identify a conventional AP when editing it in place.
// Option is empty when creating or deleting the section itself.
type wlanEdit struct {
	Section string `json:"section"`
	Option  string `json:"option,omitempty"`
	Value   string `json:"value,omitempty"`
	Delete  bool   `json:"delete,omitempty"`
	SSID    string `json:"ssid,omitempty"`
	Radio   string `json:"radio,omitempty"`
}

type wlanBaseline struct {
	config        mutationConfigState
	runtime       mutationRuntimeState
	runtimeDigest string
}

type wlanCandidate struct {
	wlanBaseline
	ssid         string
	nativeWLAN   bool
	stationFiles map[string]string
	attachments  map[string]vlanAttachment
	current      map[string]wlanInstance // keyed by radio
	desired      map[string]wlanInstance
	edits        []wlanEdit
	change       wireless.Change
}

func (d *Device) checkMutation(req wireless.Mutation) error {
	if err := req.Validate(); err != nil {
		return err
	}
	caps := wireless.Capabilities{Bands: []wireless.Band{wireless.Band5GHz}}
	if req.Operation == wireless.UpdateWLAN {
		caps.Bands = append(caps.Bands, wireless.Band2GHz)
	}
	d.addWriteCapabilities(&caps)
	return req.CheckCapabilities(caps)
}

func (d *Device) Mutate(ctx context.Context, req wireless.Mutation, apply bool) (wireless.Change, error) {
	if err := d.checkMutation(req); err != nil {
		return wireless.Change{}, err
	}
	if req.Operation == wireless.UpdateRadio {
		return d.mutateRadio(ctx, *req.Radio, apply)
	}
	if req.Operation == wireless.UpdateRegulatory {
		return d.mutateRegulatory(ctx, *req.Regulatory, apply)
	}
	if req.Operation == wireless.DisconnectClient {
		return d.disconnectClient(ctx, *req.Client, apply)
	}
	ssid, err := mutationSSID(req)
	if err != nil {
		return wireless.Change{}, err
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
		return wireless.Change{}, wireless.Conflict("state_changed", "OpenWrt WLAN state changed while planning; read the device and try again")
	}
	// The device-side transaction also compares persisted files and live
	// attachment evidence while holding a lock shared by all SSH clients.
	return d.applyWLAN(ctx, candidate)
}

func mutationSSID(req wireless.Mutation) (string, error) {
	ssid := req.SSID
	if req.WLAN != nil {
		ssid = req.WLAN.SSID
		if req.Operation == wireless.CreateWLAN && req.WLAN.Security != wireless.WPA2 {
			return "", wireless.Unsupported("creating OpenWrt WLANs requires WPA2-Personal")
		}
	}
	if strings.ContainsFunc(ssid, unicode.IsControl) {
		return "", &wireless.Failure{Code: "invalid_request", Message: "OpenWrt WLAN mutations do not support control characters in the SSID"}
	}
	return ssid, nil
}

func wlanConflict(message string) error {
	return &wireless.Failure{Code: "conflict", Message: message}
}

func ownedWLANSection(ssid, radio string) string {
	digest := sha256.Sum256([]byte(ssid))
	return wlanSectionPrefix + hex.EncodeToString(digest[:12]) + "_" + radio
}

func (d *Device) readWLANBaseline(ctx context.Context, existingSSID string) (wlanBaseline, error) {
	config, err := d.readMutationConfig(ctx, existingSSID)
	if err != nil {
		return wlanBaseline{}, err
	}
	runtime, runtimeDigest, err := d.readMutationRuntime(ctx)
	if err != nil {
		return wlanBaseline{}, err
	}
	return wlanBaseline{config: config, runtime: runtime, runtimeDigest: runtimeDigest}, nil
}

func (d *Device) planWLAN(ctx context.Context, req wireless.Mutation, ssid string) (wlanCandidate, error) {
	var existingSSID string
	if req.Operation == wireless.UpdateWLAN || req.Operation == wireless.DeleteWLAN {
		existingSSID = ssid
	}
	baseline, err := d.readWLANBaseline(ctx, existingSSID)
	if err != nil {
		return wlanCandidate{}, err
	}
	return d.planWLANFrom(ctx, req, ssid, baseline)
}

func (d *Device) planWLANFrom(ctx context.Context, req wireless.Mutation, ssid string, baseline wlanBaseline) (wlanCandidate, error) {
	current, err := currentWLANInstances(baseline.config.Wireless, req.Operation, ssid)
	if (req.Operation == wireless.UpdateWLAN || req.Operation == wireless.DeleteWLAN) &&
		baseline.config.Wireless[existing5GHzBSS].value("ssid") != ssid &&
		(err != nil || req.WLAN != nil && req.WLAN.Security != wireless.WPA2) {
		return d.planNativeWLAN(ctx, req, ssid, baseline)
	}
	if err != nil {
		return wlanCandidate{}, err
	}
	return d.planWLANWithCurrent(ctx, req, ssid, baseline, current)
}

func currentWLANInstances(config map[string]mutationOptions, operation, ssid string) (map[string]wlanInstance, error) {
	current := make(map[string]wlanInstance)
	for name, section := range config {
		if section.value(".type") != "wifi-iface" || section.value("ssid") != ssid {
			continue
		}
		instance, err := qualifiedWLANInstance(name, section, ssid, config, operation == wireless.UpdateWLAN)
		if err != nil {
			return nil, err
		}
		if _, exists := current[instance.radio]; exists {
			return nil, wlanConflict("more than one WLAN section on the same radio has this exact SSID")
		}
		current[instance.radio] = instance
	}
	if operation == wireless.CreateWLAN && len(current) != 0 {
		return nil, wireless.Conflict("ssid_already_exists", "a WLAN with this exact SSID already exists")
	}
	if operation != wireless.CreateWLAN && len(current) == 0 {
		return nil, &wireless.Failure{Code: "not_found", Message: "no managed WLAN has this exact SSID"}
	}
	return current, nil
}

func (d *Device) planWLANWithCurrent(ctx context.Context, req wireless.Mutation, ssid string, baseline wlanBaseline, current map[string]wlanInstance) (wlanCandidate, error) {
	if req.WLAN != nil && req.WLAN.Security != wireless.WPA2 {
		return wlanCandidate{}, wireless.Unsupported("the managed PPSK and default WLAN write scope requires WPA2-Personal")
	}
	config, runtime := baseline.config, baseline.runtime
	section := ownedWLANSection(ssid, qualified5GHzRadio)
	for radio, state := range runtime {
		for _, iface := range state.Interfaces {
			instance, managed := current[radio]
			if (iface.SSID == ssid || iface.Section == section) &&
				(!managed || instance.section != iface.Section || iface.SSID != ssid) {
				return wlanCandidate{}, wlanConflict("the requested WLAN overlaps an unexpected runtime interface")
			}
		}
	}
	candidate := wlanCandidate{
		wlanBaseline: baseline, ssid: ssid, current: current,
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
		existing := prior.section == existing5GHzBSS
		if len(prior.vlans) != 0 && !d.credentialVLANCapable {
			return wlanCandidate{}, wireless.Unsupported("per-credential VLANs are not qualified for this profile")
		}
		if len(prior.vlans) == 0 {
			attachment, err := d.resolveExistingWLANAttachment(ctx, config.Network, prior.network, 0, existing)
			if err != nil {
				return wlanCandidate{}, err
			}
			candidate.attachments[attachment.network] = attachment
		}
		for vid, network := range prior.vlans {
			attachment, err := d.resolveExistingWLANAttachment(ctx, config.Network, network, vid, existing && vid == primaryVLAN)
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
	return qualifiedWLANInstance(name, section, ssid, config, false)
}

func qualifiedWLANInstance(name string, section mutationOptions, ssid string, config map[string]mutationOptions, allowExisting bool) (wlanInstance, error) {
	instance := wlanInstance{section: name, radio: section.value("device"), network: section.value("network"), key: section.value("key")}
	existing := allowExisting && name == existing5GHzBSS
	if section[".anonymous"] != false || instance.radio != qualified5GHzRadio ||
		!mutationSectionName.MatchString(name) || !existing && name != ownedWLANSection(ssid, instance.radio) {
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
	if existing {
		if len(vlans) == 0 && (instance.network != primaryNetwork || len(keys) != 0) ||
			len(vlans) != 0 && (vlans[primaryVLAN] != primaryNetwork || countPrimaryKeys(keys) != 1) {
			return wlanInstance{}, wlanConflict("the existing 5 GHz WLAN must retain one key on its qualified Primary VLAN attachment")
		}
	}
	return instance, nil
}

func countPrimaryKeys(keys []stationCredential) int {
	var count int
	for _, key := range keys {
		if key.vid == primaryVLAN {
			count++
		}
	}
	return count
}

func qualifiedWLANKey(key string) bool {
	return len(key) >= 8 && len(key) <= 63 &&
		!strings.ContainsFunc(key, func(r rune) bool { return r < ' ' || r > '~' })
}

func (d *Device) planDesiredWLAN(ctx context.Context, candidate *wlanCandidate, desired wireless.WLAN, prior wlanInstance) error {
	existing := prior.section == existing5GHzBSS
	if existing {
		if err := checkExistingWLANPolicy(desired, prior); err != nil {
			return err
		}
	}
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
				vlans, err = d.planCredentialVLANs(ctx, candidate, desired, existing)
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
	} else if existing {
		network = primaryNetwork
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
		if current := candidate.current[radio]; current.section != "" {
			name = current.section
		}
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

func (d *Device) resolveExistingWLANAttachment(ctx context.Context, network map[string]mutationOptions, name string, vid int, primary bool) (vlanAttachment, error) {
	if primary {
		return d.resolvePrimaryVLAN(ctx, network)
	}
	return d.resolveVLAN(ctx, network, name, vid)
}

func checkExistingWLANPolicy(desired wireless.WLAN, prior wlanInstance) error {
	if len(desired.Credentials) == 0 {
		if desired.VLAN != nil && *desired.VLAN != primaryVLAN {
			return wlanConflict("the existing WLAN's Primary VLAN cannot be reassigned")
		}
		return nil
	}
	var primary, other bool
	for _, credential := range desired.Credentials {
		if *desired.EffectiveVLAN(credential) != primaryVLAN {
			other = true
			continue
		}
		if primary || credential.Passphrase != prior.key &&
			!slices.Contains(prior.keys, stationCredential{key: credential.Passphrase, vid: primaryVLAN}) {
			return wlanConflict("only the existing Primary key may be assigned to VLAN 1 on this WLAN")
		}
		primary = true
	}
	if !primary || len(desired.Credentials) > 1 && !other {
		return wlanConflict("the existing WLAN requires its current Primary key on VLAN 1, with other keys assigned to their VLANs")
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
		if current.encryption != desired.encryption {
			c.edits = append(c.edits, wlanEdit{Section: desired.section, Option: "encryption", Value: desired.encryption})
			c.change.Steps = append(c.change.Steps, "Set the WLAN security mode to "+string(securityFor(desired.encryption)))
		}
		if current.network != desired.network {
			c.edits = append(c.edits, wlanEdit{Section: desired.section, Option: "network", Value: desired.network, Delete: desired.network == ""})
			c.change.Steps = append(c.change.Steps, "Set the WLAN's existing VLAN attachment")
		}
		if current.key != desired.key {
			c.edits = append(c.edits, wlanEdit{Section: desired.section, Option: "key", Value: desired.key, Delete: desired.key == ""})
			c.change.Steps = append(c.change.Steps, "Set the WLAN credential")
		}
		c.planStationEdits(current, desired)
		if len(current.vlans) == 0 && len(desired.vlans) != 0 {
			c.edits = append(c.edits, wlanEdit{Section: desired.section, Option: "dynamic_vlan", Value: "2"})
		} else if len(current.vlans) != 0 && len(desired.vlans) == 0 {
			c.edits = append(c.edits, wlanEdit{Section: desired.section, Option: "dynamic_vlan", Delete: true})
		}
		c.planCredentialVLANEdits(current, desired)
	}
	for _, radio := range slices.Sorted(maps.Keys(c.current)) {
		if _, keep := c.desired[radio]; !keep {
			c.planStationEdits(c.current[radio], wlanInstance{})
			c.planCredentialVLANEdits(c.current[radio], wlanInstance{})
			c.edits = append(c.edits, wlanEdit{Section: c.current[radio].section, Delete: true})
			c.change.Steps = append(c.change.Steps, "Remove an access point for the selected SSID")
		}
	}
	if c.nativeWLAN {
		for i, edit := range c.edits {
			c.edits[i].SSID = ssid
			c.edits[i].Radio = c.config.Wireless[edit.Section].value("device")
		}
	}
	c.change.Changed = len(c.edits) != 0
	if c.change.Changed {
		c.change.Steps = append(c.change.Steps, "Commit wireless configuration and request a netifd reload; wireless clients may be interrupted")
	}
}

func (d *Device) applyWLAN(ctx context.Context, candidate wlanCandidate) (wireless.Change, error) {
	command, err := candidate.writeCommand()
	if err != nil {
		return wireless.Change{}, err
	}
	outcome, err := d.applyWLANPlan(ctx, candidate, []wlanCandidate{candidate}, command)
	if !outcome.attempted {
		return wireless.Change{}, err
	}
	change := candidate.change
	change.SavedConfigurationVerified = outcome.saved
	change.Applied = err == nil
	change.Verification = wlanMutationVerification
	if err != nil {
		change.Verification = "uncertain"
	}
	return change, err
}

type wlanApplyOutcome struct {
	attempted bool
	saved     bool
}

func (d *Device) applyWLANPlan(ctx context.Context, native wlanCandidate, targets []wlanCandidate, command string) (wlanApplyOutcome, error) {
	var outcome wlanApplyOutcome
	if ctx.Err() != nil {
		return outcome, wireless.Unavailable("OpenWrt WLAN mutation was canceled before apply")
	}
	// The base64 stream is reversible; send it only through the private
	// stdin-only SSH channel, without a PTY or command-line arguments.
	runner, ok := d.session.(sensitiveMutationRunner)
	if !ok {
		return outcome, wireless.Unsupported("OpenWrt WLAN apply requires a session that protects sensitive commands")
	}
	verified := false
	status, err := runner.RunTransaction(ctx, "WLAN mutation apply", native.config.bootID, command, func(ctx context.Context, status string) {
		if status != "committed" && status != "reload_failed" {
			return
		}
		readback, err := d.readMutationConfig(ctx, native.ssid)
		if err == nil && persistedWLANMatches(native.config, targets, readback) {
			outcome.saved = true
			verified = status == "committed" && d.verifyWLANRuntime(ctx, native, targets)
		}
	})
	if status == "not_started" {
		return outcome, wireless.Unavailable("could not open a verified OpenWrt WLAN write channel")
	}
	needsAcknowledgement := slices.ContainsFunc(targets, wlanCandidate.needsCredentialReloadAcknowledgement)
	if err == nil {
		switch status {
		case "busy":
			return outcome, wireless.Conflict("apply_in_progress", "another wifictl apply holds the device lock")
		case "stale":
			return outcome, wireless.Conflict("state_changed", "OpenWrt device boot, configuration, or VLAN attachment changed before commit")
		case "stage_failed":
			return outcome, wireless.Unavailable("could not stage the OpenWrt WLAN changes before commit")
		case "committed":
			if verified && !needsAcknowledgement {
				outcome.attempted = true
				return outcome, nil
			}
		}
	}
	outcome.attempted = true
	message := "OpenWrt WLAN apply was attempted; configuration or reload could not be verified"
	if outcome.saved {
		message = "OpenWrt saved the requested WLAN configuration, but running WLAN status could not be verified"
	}
	if verified && needsAcknowledgement {
		message = "OpenWrt saved the requested credentials, but did not confirm that hostapd loaded them"
	}
	return outcome, &wireless.Failure{Code: "apply_uncertain", Message: message}
}

func persistedWLANMatches(baseline mutationConfigState, targets []wlanCandidate, readback mutationConfigState) bool {
	if readback.bootID != baseline.bootID || readback.networkHash != baseline.networkHash ||
		!reflect.DeepEqual(readback.Network, baseline.Network) {
		return false
	}
	ssids := make(map[string]bool, len(targets))
	stationSections := make(map[string]bool)
	for _, target := range targets {
		ssids[target.ssid] = true
		if !persistedWLANSectionsMatch(target, readback.Wireless, stationSections) {
			return false
		}
	}
	// Ignoring the section index permits ordinary index shifts after a delete.
	// The native transaction independently checks the full staged/committed UCI.
	unrelated := func(config map[string]mutationOptions) map[string]mutationOptions {
		out := make(map[string]mutationOptions)
		for name, options := range config {
			if !stationSections[name] && (options.value(".type") != "wifi-iface" || !ssids[options.value("ssid")]) {
				copy := maps.Clone(options)
				delete(copy, ".index")
				out[name] = copy
			}
		}
		return out
	}
	return reflect.DeepEqual(unrelated(baseline.Wireless), unrelated(readback.Wireless))
}

func persistedWLANSectionsMatch(candidate wlanCandidate, readback map[string]mutationOptions, stationSections map[string]bool) bool {
	persisted := make(map[string]wlanInstance)
	allowExisting := candidate.current[qualified5GHzRadio].section == existing5GHzBSS
	for name, section := range readback {
		if section.value(".type") == "wifi-iface" && section.value("ssid") == candidate.ssid {
			var instance wlanInstance
			var err error
			if candidate.nativeWLAN {
				instance, err = nativeWLANInstance(name, section, readback)
			} else {
				instance, err = qualifiedWLANInstance(name, section, candidate.ssid, readback, allowExisting)
			}
			if err != nil {
				return false
			}
			if _, exists := persisted[instance.radio]; exists {
				return false
			}
			persisted[instance.radio] = instance
		}
	}
	if !reflect.DeepEqual(candidate.desired, persisted) {
		return false
	}
	for _, current := range candidate.current {
		for vid := range current.vlans {
			name := credentialVLANSection(current.section, vid)
			stationSections[name] = true
			if candidate.desired[current.radio].vlans[vid] == "" {
				if _, exists := readback[name]; exists {
					return false
				}
			}
		}
		for i := range current.keys {
			name := stationSection(current.section, i)
			stationSections[name] = true
			if i >= len(candidate.desired[current.radio].keys) {
				if _, exists := readback[name]; exists {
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
			if _, exists := readback[current.section]; exists {
				return false
			}
		}
	}
	return true
}

func (d *Device) verifyWLANRuntime(ctx context.Context, native wlanCandidate, targets []wlanCandidate) bool {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	ticker := time.NewTicker(400 * time.Millisecond)
	defer ticker.Stop()
	for ctx.Err() == nil {
		runtime, _, err := d.readMutationRuntime(ctx)
		if err != nil {
			return false
		}
		if d.runtimeWLANsMatch(ctx, native.runtime, runtime, targets) {
			for _, before := range native.attachments {
				now, err := d.resolveExistingWLANAttachment(ctx, native.config.Network, before.network, before.vlan, before.proto == "dhcp")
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

func (d *Device) runtimeWLANsMatch(ctx context.Context, baseline, runtime mutationRuntimeState, targets []wlanCandidate) bool {
	ssids := make(map[string]bool, len(targets))
	for _, target := range targets {
		ssids[target.ssid] = true
		if !runtimeHasWLAN(runtime, target.desired, target.ssid) ||
			!runtimeRemovedWLANsAbsent(target, runtime) ||
			!d.verifyRuntimeStationFiles(ctx, runtime, target) {
			return false
		}
	}
	// For grouped changes, also reject unrelated WLANs that became active
	// during the reload.
	return runtimePreserved(baseline, runtime, ssids) &&
		(len(targets) == 1 || runtimePreserved(runtime, baseline, ssids))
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
			if candidate.nativeWLAN && iface.SSID == candidate.ssid && !d.hostapdBSSEnabled(ctx, iface.IfName) {
				return false
			}
		}
	}
	return true
}
