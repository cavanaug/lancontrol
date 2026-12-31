package openwrt

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cavanaug/lancontrol/internal/wireless"
)

// Read the configuration loaded by netifd, not saved UCI or iw's operating
// channel/power. OpenWrt v25.12.6 wireless-device.uc reports vif.config and
// the loaded vif.sta/vif.vlan rows as interfaces[].stations/vlans. Validate
// the policy on the AP before allowing keys onto the private exec channel.
const (
	runningConfigCommand        = `ucode -e 'let includeKeys = false; let forBackup = false; let targetSSID = null;` + runningConfigProjection
	runningConfigPrivatePrefix  = `ucode -e 'let includeKeys = true; let forBackup = false;`
	runningConfigPrivateCommand = runningConfigPrivatePrefix + ` let targetSSID = null;` + runningConfigProjection
	runningConfigBackupCommand  = `ucode -e 'let includeKeys = true; let forBackup = true; let targetSSID = null;` + runningConfigProjection
	runningReconfiguring        = `"reconfiguring"`
	runningSSIDNotFound         = `"ssid_not_found"`
)

const runningConfigProjection = `
import { connect } from "ubus";
let bus = connect();
let status = bus.call("network.wireless", "status", {});
if (type(status) != "object" || !length(status)) exit(1);` + runningConfigProjectionBody + `
if (includeKeys && pending) printf("%J\n", "reconfiguring");
else if (includeKeys && unsupported) printf("%J\n", [unsupported.section, unsupported.reason]);
else if (targetSSID != null && !length(out)) printf("%J\n", "ssid_not_found");
else printf("%J\n", out);' 2>/dev/null`

// Also used by the restore parity probe, which projects the same netifd
// sample it has just compared to saved UCI, always without keys.
const runningConfigProjectionBody = `
function scalar(v) { return type(v) == "int" || type(v) == "string" ? "" + v : null; }
function names(v) {
  if (v == null) return null;
  if (type(v) == "string") return [v];
  if (type(v) != "array" || length(filter(v, name => type(name) != "string"))) exit(1);
  return v;
}
function enabled(v) { return v != null && v !== false && v !== 0 && v !== "0" && v !== ""; }
function specified(v) { return v != null && v !== "" && !(type(v) == "array" && !length(v)); }
function section(v) {
  return type(v) == "string" && match(v, /^[A-Za-z0-9_]{1,63}$/)?.[0] === v;
}
function passphrase(v) {
  return type(v) == "string" && match(v, /^[ -~]{8,63}$/)?.[0] === v;
}
function vid(v) {
  let text = scalar(v);
  if (text == null || match(text, /^[1-9][0-9]{0,3}$/)?.[0] !== text || int(text) > 4094) return null;
  return int(text);
}
// ap.uc supports other credential sources and arbitrary raw hostapd options.
// These may override, add to, or make the loaded keys conditional.
function override(r, v) {
  if (enabled(r.retry_setup_failed)) return "setup_failed";
  if (specified(r.config.hostapd_options)) return "hostapd_options";
  for (let option in ["ppsk", "wpa_psk_radius", "eap_server", "wps_pushbutton", "wps_label", "macfilter"])
    if (enabled(v[option])) return option;
  for (let option in ["wpa_psk_file", "sae_password_file", "wpa_psk", "wpa_passphrase", "sae_password",
    "auth_server_addr", "auth_server", "eap_user_file", "ap_pin", "multi_ap_backhaul_key", "hostapd_bss_options",
    "vlan_file", "vlan_tagged_interface", "accept_mac_file", "deny_mac_file"])
    if (specified(v[option])) return option;
  return null;
}
function credential(id, key, vid) {
  return includeKeys ? {id, passphrase: key, vlan: vid} : null;
}
function credential_policy(r, bss, config) {
  let v = bss.config;
  let option = override(r, v);
  if (option) return option;
  if (type(bss.stations) != "array" || type(bss.vlans) != "array") return "missing_policy";
  let encryption = config.encryption ?? "";
  let auth = split(encryption, "+")[0];
  let plus = index(encryption, "+");
  if (forBackup && plus >= 0) return "explicit_cipher";
  if (plus >= 0 && !(substr(encryption, plus + 1) in ["aes", "ccmp", "ccmp256", "tkip", "gcmp", "gcmp256",
    "tkip+aes", "tkip+ccmp", "aes+tkip", "ccmp+tkip"])) return "security_mode";
  let personal = auth in ["psk2", "sae", "psk3", "sae-mixed", "psk3-mixed"];
  let legacy_mixed = encryption == "psk-mixed";
  if (!personal && !legacy_mixed && encryption != "none") return "security_mode";
  if (v.dynamic_vlan != null && !(config.dynamic_vlan in ["0", "2"])) return "vlan_policy";
  let split_vlan = config.dynamic_vlan == "2";
  let shared = v.key != null && v.key !== "";
  if (!length(bss.stations)) {
    if (split_vlan || length(bss.vlans)) return "vlan_policy";
    let needs_key = personal || legacy_mixed;
    if (needs_key && !shared) return "missing_key";
    if (needs_key ? !passphrase(v.key) : shared) return "key_format";
    let result = {count: needs_key ? 1 : 0, ppsk: false, vlans: []};
    if (includeKeys) result.keys = needs_key ? [credential("shared", v.key, null)] : [];
    return result;
  }
  if (shared) return "mixed_keys";
  if (!personal || length(bss.stations) < 2) return "station_policy";
  if (split_vlan ? length(config.network) || length(config.network_vlan) : length(bss.vlans)) return "vlan_policy";
  let bindings = {}, vlan_sections = {};
  for (let vlan in bss.vlans) {
    let vlanid = vid(vlan?.config?.vid), net = names(vlan?.config?.network);
    if (vlanid == null || !section(vlan.section) || vlan.section in vlan_sections ||
      !section(vlan.config.name) || length(net) != 1 || !section(net[0])) return "vlan_policy";
    // ucode object membership requires a string key.
    let id = "" + vlanid;
    if (id in bindings) return "vlan_policy";
    vlan_sections[vlan.section] = true;
    bindings[id] = false;
  }
  let ids = {}, secrets = {}, keys = [], vlans = [];
  for (let station in bss.stations) {
    let id = station?.section, s = station?.config;
    if (!section(id) || id in ids || type(s) != "object" || !passphrase(s.key) || s.key in secrets ||
      type(s.mac) != "array" || length(s.mac) != 1 || s.mac[0] != "00:00:00:00:00:00") return "station_policy";
    // The SAE station-file format uses pipe as a field delimiter.
    if (auth != "psk2" && index(s.key, "|") >= 0) return "station_policy";
    let vlan = vid(s.vid);
    if (split_vlan) {
      let vlanid = "" + vlan;
      if (vlan == null || !(vlanid in bindings)) return "vlan_policy";
      if (!bindings[vlanid]) push(vlans, vlan);
      bindings[vlanid] = true;
    } else if (s.vid != null) return "vlan_policy";
    ids[id] = true;
    secrets[s.key] = true;
    if (includeKeys) push(keys, credential(id, s.key, vlan));
  }
  if (length(vlans) != length(bindings)) return "vlan_policy";
  let result = {count: length(bss.stations), ppsk: true, vlans};
  if (includeKeys) result.keys = keys;
  return result;
}
let out = {}, sections = {}, unsupported = null, pending = false;
for (let id, r in status) {
  let c = r.config;
  if (type(c) != "object" || type(r.interfaces) != "array" || type(r.pending) != "bool") exit(1);
  pending ||= r.pending;
  let interfaces = [];
  for (let bss in r.interfaces) {
    let v = bss.config;
    if (type(v) != "object") exit(1);
    // Select by loaded identity before inspecting policy or collecting keys.
    if (targetSSID != null) {
      if (type(v.mode) != "string" || !length(v.mode)) exit(1);
      if (v.mode !== "ap") continue;
      if (type(v.ssid) != "string" || !length(v.ssid)) exit(1);
      if (v.ssid !== targetSSID) continue;
    }
    if (!section(bss.section) || bss.section in sections) exit(1);
    sections[bss.section] = true;
    let config = {mode: scalar(v.mode), ssid: scalar(v.ssid), encryption: scalar(v.encryption),
      network: names(v.network), dynamic_vlan: scalar(v.dynamic_vlan), network_vlan: names(v.network_vlan)};
    let policy = null, reason = null;
    if (config.mode == "ap") {
      policy = type(v.ssid) == "string" && length(v.ssid) ? credential_policy(r, bss, config) : "missing_identity";
      if (type(policy) == "string") {
        reason = policy;
        policy = null;
      }
    } else if (type(v.mode) != "string" || !length(v.mode)) reason = "missing_identity";
    if (reason && !unsupported) unsupported = {section: bss.section, reason};
    push(interfaces, {section: bss.section, ifname: scalar(bss.ifname), config, policy,
      has_vlans: length(bss.vlans ?? []) > 0});
  }
  if (targetSSID != null && !length(interfaces)) continue;
  out[id] = {up: r.up, pending: r.pending, disabled: r.disabled, interfaces,
    config: {band: scalar(c.band), channel: scalar(c.channel), htmode: scalar(c.htmode),
      txpower: scalar(c.txpower), country: scalar(c.country_code ?? c.country)}};
}`

var runningChannelMode = regexp.MustCompile(`^(NOHT|(HT|VHT|HE|EHT)(20|40[+-]?|80(\+80)?|160|320))$`)

type loadedRadioConfig struct {
	Up         bool               `json:"up"`
	Pending    *bool              `json:"pending"`
	Disabled   bool               `json:"disabled"`
	Config     *configuredSection `json:"config"`
	Interfaces []loadedBSSConfig  `json:"interfaces"`
}

type loadedBSSConfig struct {
	Section  string                  `json:"section"`
	IfName   string                  `json:"ifname"`
	HasVLANs bool                    `json:"has_vlans"`
	Policy   *loadedCredentialPolicy `json:"policy"`
	Config   *struct {
		Mode        string   `json:"mode"`
		SSID        string   `json:"ssid"`
		Encryption  string   `json:"encryption"`
		Networks    []string `json:"network"`
		DynamicVLAN string   `json:"dynamic_vlan"`
		NetworkVLAN []string `json:"network_vlan"`
	} `json:"config"`
}

type loadedCredentialPolicy struct {
	Count *int  `json:"count"`
	PPSK  bool  `json:"ppsk"`
	VLANs []int `json:"vlans"`
	Keys  []struct {
		ID         string `json:"id"`
		Passphrase string `json:"passphrase"`
		VLAN       *int   `json:"vlan"`
	} `json:"keys"`
}

type runningConfigTransfer interface {
	Transfer(context.Context, string, string, string, io.Reader, io.Writer) error
}

const maxRunningConfigPrivateBytes = 2 << 20

type runningConfigPrivateBuffer struct{ body bytes.Buffer }

func (b *runningConfigPrivateBuffer) Write(p []byte) (int, error) {
	if len(p) > maxRunningConfigPrivateBytes-b.body.Len() {
		return 0, io.ErrShortWrite
	}
	return b.body.Write(p)
}

func (d *Device) SupportsRunningConfig() bool {
	// The loaded-configuration read has exact-profile fixture evidence, but
	// not independent hardware qualification for --verified-only yet.
	return !d.verifiedOnly && d.supportsGLMT6000()
}

func (d *Device) RunningConfig(ctx context.Context) (wireless.RunningConfig, error) {
	if !d.SupportsRunningConfig() {
		return wireless.RunningConfig{}, wireless.Unsupported("running configuration is not available on this OpenWrt profile")
	}
	body, err := d.read(ctx, "Read running WLAN config", runningConfigCommand)
	if err != nil {
		return wireless.RunningConfig{}, err
	}
	return decodeRunningConfig(ctx, []byte(body), false, false, "", d.observedVLANs)
}

func (d *Device) RunningConfigWithSecrets(ctx context.Context) (wireless.RunningConfig, error) {
	return d.readRunningConfigWithSecrets(ctx, "", false)
}

// The backup format represents authentication but not OpenWrt's explicit
// cipher selection. Reject it only for file copy, before exporting any keys.
func (d *Device) RunningConfigForBackup(ctx context.Context) (wireless.RunningConfig, error) {
	return d.readRunningConfigWithSecrets(ctx, "", true)
}

// Restore compares native credentials in its guarded plan. The destination
// baseline needs the ordinary configuration projection, not exportable keys.
func (d *Device) RunningConfigForRestore(ctx context.Context) (wireless.RunningConfig, error) {
	return d.RunningConfig(ctx)
}

func (d *Device) SupportsRunningWLANConfigSecrets() bool {
	_, ok := d.session.(runningConfigTransfer)
	return ok && d.SupportsRunningConfig()
}

func (d *Device) RunningWLANConfigWithSecrets(ctx context.Context, ssid string) (wireless.RunningConfig, error) {
	if !wireless.ValidSSID(ssid) {
		return wireless.RunningConfig{}, &wireless.Failure{Code: "invalid_request", Message: "expected an exact WLAN SSID"}
	}
	return d.readRunningConfigWithSecrets(ctx, ssid, false)
}

func (d *Device) readRunningConfigWithSecrets(ctx context.Context, ssid string, forBackup bool) (wireless.RunningConfig, error) {
	if !d.SupportsRunningConfig() {
		return wireless.RunningConfig{}, wireless.Unsupported("running configuration is not available on this OpenWrt profile")
	}
	transfer, ok := d.session.(runningConfigTransfer)
	if !ok {
		return wireless.RunningConfig{}, wireless.Unsupported("private running credential reads are not available on this OpenWrt connection")
	}
	boot, err := d.read(ctx, "Read boot ID", clientBootCommand)
	boot = strings.TrimSpace(boot)
	if err != nil || !mutationBootIDPattern.MatchString(boot) {
		return wireless.RunningConfig{}, wireless.OperationFailed("could not identify the OpenWrt boot for a private running credential read")
	}
	var output runningConfigPrivateBuffer
	defer func() { clear(output.body.Bytes()) }()
	transferCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	script := runningConfigPrivateCommand
	if forBackup {
		script = runningConfigBackupCommand
	} else if ssid != "" {
		// Base64 is only for shell/ucode-safe framing of the exact SSID bytes.
		// A failed decode must never turn this into an unscoped read.
		script = runningConfigPrivatePrefix + ` let targetSSID = b64dec("` + base64.StdEncoding.EncodeToString([]byte(ssid)) + `");
if (type(targetSSID) != "string" || !length(targetSSID)) exit(1);` + runningConfigProjection
	}
	// Transfer binds its non-PTY exec channel to the boot on the qualified
	// interactive connection. Only the private output writer receives keys.
	if err := transfer.Transfer(transferCtx, "Read running WLAN keys", boot, script, nil, &output); err != nil {
		return wireless.RunningConfig{}, wireless.OperationFailed("could not read OpenWrt running wireless credentials over the private channel")
	}
	return decodeRunningConfig(ctx, output.body.Bytes(), true, forBackup, ssid, d.observedVLANs)
}

func decodeRunningConfig(ctx context.Context, body []byte, withKeys, forBackup bool, ssid string, observeVLANs func(context.Context) map[string]int) (wireless.RunningConfig, error) {
	invalid := wireless.OperationFailed("incomplete OpenWrt running wireless configuration")
	unsupported := wireless.Unsupported("an OpenWrt running WLAN has a credential policy that cannot be represented; use show running-config sanitized")
	reconfiguring := wireless.Conflict("wireless_reconfiguring", "OpenWrt wireless is reconfiguring; retry after it settles")
	if withKeys {
		trimmed := bytes.TrimSpace(body)
		if bytes.Equal(trimmed, []byte(runningReconfiguring)) {
			return wireless.RunningConfig{}, reconfiguring
		}
		if ssid != "" && bytes.Equal(trimmed, []byte(runningSSIDNotFound)) {
			return wireless.RunningConfig{}, &wireless.Failure{Code: "not_found", Message: "no running WLAN matches the requested SSID"}
		}
		if len(trimmed) > 0 && trimmed[0] == '[' {
			return wireless.RunningConfig{}, decodeRunningPolicyError(trimmed)
		}
	}
	var native map[string]loadedRadioConfig
	if json.Unmarshal(body, &native) != nil || len(native) == 0 {
		return wireless.RunningConfig{}, invalid
	}
	var config wireless.RunningConfig
	var vlanCandidates []int
	sections := make(map[string]bool)
	for id, radio := range native {
		if id == "" || radio.Config == nil || radio.Pending == nil || radio.Interfaces == nil {
			return wireless.RunningConfig{}, invalid
		}
		if ssid != "" && len(radio.Interfaces) == 0 {
			return wireless.RunningConfig{}, invalid
		}
		if *radio.Pending {
			return wireless.RunningConfig{}, reconfiguring
		}
		config.Radios = append(config.Radios, runningRadioConfig(id, radio))
		for _, bss := range radio.Interfaces {
			if bss.Section == "" || bss.Config == nil || sections[bss.Section] {
				return wireless.RunningConfig{}, invalid
			}
			sections[bss.Section] = true
			v := bss.Config
			if ssid != "" && (v.Mode != "ap" || v.SSID != ssid) {
				return wireless.RunningConfig{}, invalid
			}
			if v.Mode != "ap" || v.SSID == "" {
				if withKeys && (v.Mode == "" || v.Mode == "ap" || bss.Policy != nil) {
					return wireless.RunningConfig{}, invalid
				}
				continue
			}
			if forBackup && strings.Contains(v.Encryption, "+") {
				return wireless.RunningConfig{}, explicitCipherBackupError(bss.Section)
			}
			if radio.Up && !radio.Disabled && interfaceNamePattern.MatchString(bss.IfName) && len(v.Networks) > 0 &&
				!bss.HasVLANs && (v.DynamicVLAN == "" || v.DynamicVLAN == "0") && len(v.NetworkVLAN) == 0 {
				vlanCandidates = append(vlanCandidates, len(config.WLANs))
			}
			wlan := wireless.RunningWLANConfig{
				ID: bss.Section, SSID: v.SSID, RadioID: id, Security: securityFor(v.Encryption), Networks: v.Networks,
			}
			if v.Encryption == "psk-mixed" {
				// Legacy WPA/WPA2 is not WPA2/WPA3 transition mode and has
				// no equivalent in the typed mutation contract.
				wlan.NativeSecurity = v.Encryption
			}
			if bss.Policy == nil {
				if withKeys {
					return wireless.RunningConfig{}, unsupported
				}
			} else if !bss.Policy.apply(&wlan, withKeys) {
				return wireless.RunningConfig{}, invalid
			}
			config.WLANs = append(config.WLANs, wlan)
		}
	}
	if len(vlanCandidates) > 0 {
		vlans := observeVLANs(ctx)
		for _, i := range vlanCandidates {
			wlan := &config.WLANs[i]
			wlan.VLAN = attachmentVLAN(wlan.Networks, vlans)
		}
	}
	if err := ctx.Err(); err != nil {
		return wireless.RunningConfig{}, err
	}
	return config, nil
}

func runningRadioConfig(id string, radio loadedRadioConfig) wireless.RunningRadioConfig {
	c := radio.Config
	entry := wireless.RunningRadioConfig{ID: id, Band: bandFor(c.Band), TxPowerDBm: intValue(c.TxPower), Disabled: radio.Disabled}
	if channel, err := strconv.Atoi(c.Channel); err == nil && channel > 0 {
		entry.Channel = strconv.Itoa(channel)
	} else if c.Channel == "auto" {
		entry.Channel = c.Channel
	}
	if runningChannelMode.MatchString(c.Width) {
		entry.ChannelMode = c.Width
	}
	if c.Country == "00" || countryCodePattern.MatchString(c.Country) {
		entry.Country = c.Country
	}
	return entry
}

func decodeRunningPolicyError(body []byte) error {
	invalid := wireless.OperationFailed("invalid OpenWrt wireless credential policy diagnostic; use show running-config sanitized")
	// Only a native BSS ID and a fixed reason may enter a diagnostic. Do
	// not echo SSIDs, key values, file paths, or native option contents.
	var fields []string
	if json.Unmarshal(body, &fields) != nil || len(fields) != 2 || !mutationSectionName.MatchString(fields[0]) {
		return invalid
	}
	var reason string
	switch fields[1] {
	case "setup_failed":
		reason = "wireless setup has failed"
	case "missing_policy":
		reason = "loaded station or VLAN policy is missing"
	case "security_mode":
		reason = "running security mode is not supported for export"
	case "explicit_cipher":
		return explicitCipherBackupError(fields[0])
	case "vlan_policy":
		reason = "running credential VLAN bindings do not match a supported policy"
	case "missing_key":
		reason = "loaded passphrase is missing"
	case "key_format":
		reason = "running key format does not match a supported ASCII passphrase policy"
	case "mixed_keys":
		reason = "mixes a shared key with station keys"
	case "station_policy":
		reason = "station credentials do not match a supported PPSK policy"
	case "missing_identity":
		reason = "loaded WLAN mode or SSID is missing"
	case "ppsk", "wpa_psk_radius", "eap_server", "wps_pushbutton", "wps_label", "macfilter",
		"wpa_psk_file", "sae_password_file", "wpa_psk", "wpa_passphrase", "sae_password", "auth_server_addr",
		"auth_server", "eap_user_file", "ap_pin", "multi_ap_backhaul_key", "hostapd_options", "hostapd_bss_options",
		"vlan_file", "vlan_tagged_interface", "accept_mac_file", "deny_mac_file":
		reason = "uses " + fields[1] + ", which is not supported for credential export"
	default:
		return invalid
	}
	return wireless.Unsupported(fmt.Sprintf("OpenWrt WLAN section %q: %s; use show running-config sanitized", fields[0], reason))
}

func explicitCipherBackupError(section string) error {
	if !mutationSectionName.MatchString(section) {
		return wireless.OperationFailed("invalid OpenWrt WLAN section in backup cipher policy")
	}
	return wireless.Unsupported(fmt.Sprintf("OpenWrt WLAN section %q: wireless copy cannot restore an explicit cipher selection", section))
}

func (p loadedCredentialPolicy) apply(wlan *wireless.RunningWLANConfig, withKeys bool) bool {
	legacyShared := wlan.NativeSecurity == "psk-mixed" && p.Count != nil && *p.Count == 1 && !p.PPSK
	if p.Count == nil || *p.Count < 0 || (!p.PPSK && (*p.Count > 1 || len(p.VLANs) != 0)) ||
		(p.PPSK && (*p.Count < 2 || len(p.VLANs) > *p.Count)) || (*p.Count > 0 && wlan.Security == "" && !legacyShared) ||
		(wlan.NativeSecurity != "" && !legacyShared) {
		return false
	}
	vlans := make(map[int]bool, len(p.VLANs))
	for _, vid := range p.VLANs {
		if vid < 1 || vid > 4094 || vlans[vid] {
			return false
		}
		vlans[vid] = true
	}
	if withKeys {
		if p.Keys == nil || len(p.Keys) != *p.Count {
			return false
		}
		ids := make(map[string]bool, len(p.Keys))
		secrets := make(map[string]bool, len(p.Keys))
		used := make(map[int]bool, len(p.VLANs))
		for _, key := range p.Keys {
			if !mutationSectionName.MatchString(key.ID) || ids[key.ID] || secrets[key.Passphrase] ||
				!qualifiedWLANKey(key.Passphrase) || (!p.PPSK && key.ID != "shared") {
				return false
			}
			if key.VLAN != nil {
				if !vlans[*key.VLAN] {
					return false
				}
				used[*key.VLAN] = true
			} else if len(vlans) != 0 {
				return false
			}
			ids[key.ID], secrets[key.Passphrase] = true, true
			wlan.Credentials = append(wlan.Credentials, wireless.RunningCredential{
				ID: key.ID, Passphrase: key.Passphrase, VLAN: key.VLAN,
			})
		}
		if len(used) != len(vlans) {
			return false
		}
	} else if p.Keys != nil {
		return false
	}
	wlan.CredentialPolicyKnown, wlan.CredentialCount, wlan.PPSK = true, p.Count, p.PPSK
	slices.Sort(p.VLANs)
	wlan.CredentialVLANs = p.VLANs
	return true
}
