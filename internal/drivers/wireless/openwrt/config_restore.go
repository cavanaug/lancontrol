package openwrt

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"slices"
	"strings"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

// Compare committed UCI to settled netifd configuration on the AP. A wifi
// reload can activate changes outside the WLAN being edited. The only output
// is the qualified, non-secret running projection; no key or key hash crosses
// SSH. Unknown or unmatched sections/options fail closed.
//
// OpenWrt 25.12.6 wifi-scripts' wireless.uc converts UCI attributes to the
// handler's types and adds a generated radios list to each BSS. The loaded
// station and VLAN rows retain their native sections (wireless-device.uc).
const restoreParityProbe = `ucode -e '
import { connect } from "ubus";
import { cursor } from "uci";
import { readfile } from "fs";
let bus = connect();
let saved = cursor("/etc/config", "/tmp/.uci", "").get_all("wireless");
let status = bus.call("network.wireless", "status", {});
if (type(saved) != "object" || type(status) != "object" || !length(status)) exit(1);
let includeKeys = false, forBackup = false, targetSSID = null;
function disabled(v) { return v in ["1", "true"]; }
function equal(s, a, opt) {
  switch (type(a)) {
    case "string": return s === a;
    case "int": return s === "" + a;
    case "bool": return a ? disabled(s) : s in ["0", "false"];
    case "array":
      if (type(s) == "string" && opt in ["network", "network_vlan", "radio_macaddr"]) s = split(s, /\s+/);
      if (type(s) != "array" || length(s) != length(a)) return false;
      for (let i = 0; i < length(s); i++) if (s[i] !== a[i]) return false;
      return true;
  }
  return false;
}
function owns(s, iface) { return s === iface || (type(s) == "array" && length(s) == 1 && s[0] === iface); }
let seen = {};
function matches(id, kind, active, generated) {
  let s = saved[id];
  if (id in seen || s?.[".type"] != kind || type(active) != "object") return false;
  for (let k, v in s) {
    if (substr(k, 0, 1) == ".") continue;
    if (kind != "wifi-device" && k == "disabled" && !(k in active) && v in ["0", "false"]) continue;
    if (!(k in active) || !equal(v, active[k], k)) return false;
  }
  for (let k, v in active) {
    if (k in s) continue;
    if (k == "radios" && generated != null && sprintf("%J", generated) == sprintf("%J", v)) continue;
    return false;
  }
  seen[id] = true;
  return true;
}
for (let id, r in status) {
  let c = r.config, radio = saved[id];
  if (!matches(id, "wifi-device", c) || c.type != "mac80211" || r.pending !== false || r.retry_setup_failed !== false ||
      r.disabled !== disabled(radio.disabled) || type(r.interfaces) != "array" ||
      (r.disabled ? length(r.interfaces) != 0 : r.up !== true || r.autostart !== true)) exit(1);
  for (let b in r.interfaces) {
    if (type(b.section) != "string" || type(b.ifname) != "string" || !length(b.ifname) ||
        saved[b.section]?.device !== id || !matches(b.section, "wifi-iface", b.config, radio.radio == null ? [] : [+radio.radio]) ||
        disabled(saved[b.section].mlo) || type(b.stations) != "array" || type(b.vlans) != "array") exit(1);
    for (let s in b.stations)
      if (type(s.section) != "string" || !owns(saved[s.section]?.iface, b.section) || !matches(s.section, "wifi-station", s.config)) exit(1);
    for (let v in b.vlans)
      if (type(v.section) != "string" || !owns(saved[v.section]?.iface, b.section) || !matches(v.section, "wifi-vlan", v.config)) exit(1);
  }
}
for (let id, s in saved) {
  if (id in seen) continue;
  if (s[".type"] in ["wifi-iface", "wifi-station", "wifi-vlan"] && disabled(s.disabled)) continue;
  if (s[".type"] == "wifi-iface" && disabled(saved[s.device]?.disabled)) continue;
  exit(1);
}` + runningConfigProjectionBody + restoreVLANProjection + `
printf("%J\n", {running: out, vlans: observe_vlans()});' 2>/dev/null`

// Match the running reader's live attachment observation, scoped to networks
// of BSSes that can receive a numeric VLAN. Saved network UCI alone does not
// pin whether netifd actually has an active attachment to that VLAN.
const restoreVLANProjection = `
function ifname(name) { return type(name) == "string" && match(name, /^[A-Za-z0-9_][A-Za-z0-9_.-]{0,14}$/)?.[0] === name; }
function observe_vlans() {
  let used = {}, kernel = {}, observed = {};
  for (let id, r in out) {
    if (!r.up || r.disabled) continue;
    for (let b in r.interfaces) {
      let v = b.config;
      if (v.mode != "ap" || !length(v.ssid) || !ifname(b.ifname) || b.has_vlans ||
          !(v.dynamic_vlan in [null, "", "0"]) || length(v.network_vlan)) continue;
      for (let name in v.network ?? []) used[name] = true;
    }
  }
  if (!length(used)) return observed;
  let raw = readfile("/proc/net/vlan/config");
  if (type(raw) != "string") return observed;
  for (let line in split(raw, "\n")) {
    let fields = split(line, "|");
    if (length(fields) != 3) continue;
    let name = trim(fields[0]), text = trim(fields[1]);
    if (!ifname(name) || name in kernel || match(text, /^[0-9]+$/)?.[0] !== text || int(text) > 4094) return {};
    kernel[name] = int(text);
  }
  let live = bus.call("network.interface", "dump", {});
  if (type(live?.interface) != "array") return observed;
  for (let row in live.interface) {
    if (type(row.interface) != "string" || !(row.interface in used) || !ifname(row.device) ||
        row.up !== true || (row.l3_device && row.l3_device !== row.device) || !kernel[row.device]) continue;
    observed[row.interface] = kernel[row.device];
  }
  let ordered = {};
  for (let name in sort(keys(observed))) ordered[name] = observed[name];
  return ordered;
}`

const restoreParityCommand = `clean_uci() { ` + wlanPendingCheck + `; }
read_baseline() { ` + wlanBaselineCommand + `; }
clean_uci || { printf '%s' stale; exit 0; }
before=$(read_baseline) || exit 1
projection=$(
` + restoreParityProbe + `
) || { printf '%s' stale; exit 0; }
after=$(read_baseline) || exit 1
if ! clean_uci || [ "$before" != "$after" ]; then printf '%s' stale; exit 0; fi
printf '%s\n%s' "$before" "$projection"`

type restoreBaseline struct {
	config wireless.RunningConfig
	digest string // Only the non-secret projection, not raw status.
}

func (d *Device) PreviewConfigRestore(ctx context.Context, ops []changeset.Operation[wireless.Mutation], expected wireless.RunningConfig) (changeset.Preview, error) {
	if !d.SupportsRunningConfig() {
		return changeset.Preview{}, wireless.Unsupported("no qualified OpenWrt WLAN restore was requested")
	}
	for _, op := range ops {
		if op.Mutation.Operation != wireless.CreateWLAN && op.Mutation.Operation != wireless.UpdateWLAN {
			return changeset.Preview{}, wireless.Unsupported("OpenWrt backup restore can only create or update WLANs")
		}
	}
	return d.previewWLANChangeSet(ctx, ops, &expected)
}

func (d *Device) CommitConfigRestore(ctx context.Context, ops []changeset.Operation[wireless.Mutation], expected *changeset.Preview) (changeset.Result, error) {
	return d.commitWLANChangeSet(ctx, ops, expected, true)
}

func (d *Device) prepareRestoreChangeSet(ctx context.Context, plan *wlanChangeSetPlan, expected wireless.RunningConfig) error {
	baseline := sanitizedRestoreConfig(expected, nil)
	var config *mutationConfigState
	if len(plan.targets) != 0 {
		config = &plan.native.config
	}
	digest, err := d.verifyRestoreParity(ctx, config, baseline, plan.targets, false)
	if err != nil {
		return err
	}
	plan.native.restore = &restoreBaseline{config: baseline, digest: digest}
	if plan.command != "" {
		plan.command, err = plan.native.writeCommand()
	}
	return err
}

func (d *Device) verifyRestoreParity(ctx context.Context, config *mutationConfigState, expected wireless.RunningConfig, targets []wlanCandidate, readback bool) (string, error) {
	out, err := d.session.Command(ctx, "Check WLAN reload state", restoreParityCommand)
	if err != nil {
		return "", wireless.OperationFailed("could not verify saved and loaded wireless configuration for restore")
	}
	if strings.TrimSpace(out) == "stale" {
		return "", wireless.Conflict("state_changed", "OpenWrt saved and loaded wireless configuration differ or cannot be verified; resolve the drift before restoring")
	}
	header, body, complete := strings.Cut(out, "\n")
	fields := strings.Fields(header)
	if !complete || len(fields) != 3 || !mutationHash.MatchString(fields[0]) || !mutationHash.MatchString(fields[1]) || !mutationBootIDPattern.MatchString(fields[2]) {
		return "", wireless.OperationFailed("could not verify saved and loaded wireless configuration for restore")
	}
	if config != nil && header != config.wirelessHash+" "+config.networkHash+" "+config.bootID {
		return "", staleWLANChangeSet()
	}
	var projection struct {
		Running json.RawMessage `json:"running"`
		VLANs   map[string]int  `json:"vlans"`
	}
	if json.Unmarshal([]byte(body), &projection) != nil || projection.VLANs == nil {
		return "", wireless.OperationFailed("could not decode the OpenWrt comparison baseline for restore")
	}
	current, err := decodeRunningConfig(ctx, projection.Running, false, false, "", func(context.Context) map[string]int { return projection.VLANs })
	if err != nil {
		return "", err
	}
	// A changed WLAN is excluded from baseline comparison after reload, but
	// its effective VLAN must still be visible in this independent sample.
	// Before writing, verify any requested attachment that is already bound.
	for _, target := range targets {
		for radio, desired := range target.desired {
			attachment, bound := target.attachments[desired.network]
			if !bound || (!readback && target.current[radio].network != desired.network) {
				continue
			}
			if !slices.ContainsFunc(current.WLANs, func(wlan wireless.RunningWLANConfig) bool {
				return wlan.ID == desired.section && wlan.RadioID == radio && wlan.SSID == target.ssid &&
					len(wlan.Networks) == 1 && wlan.Networks[0] == attachment.network &&
					wlan.VLAN != nil && *wlan.VLAN == attachment.vlan
			}) {
				return "", wireless.Conflict("state_changed", "OpenWrt could not verify the requested live WLAN VLAN for restore")
			}
		}
	}
	var edits []wlanCandidate
	if readback {
		edits = targets
	}
	if !reflect.DeepEqual(sanitizedRestoreConfig(current, edits), sanitizedRestoreConfig(expected, edits)) {
		return "", staleWLANChangeSet()
	}
	digest := sha256.Sum256([]byte(strings.TrimRight(body, "\n")))
	return hex.EncodeToString(digest[:]), nil
}

// Keep every radio and WLAN from the earlier comparison. Only an actually
// edited WLAN may differ at readback; its own native verification applies.
func sanitizedRestoreConfig(config wireless.RunningConfig, edits []wlanCandidate) wireless.RunningConfig {
	result := wireless.RunningConfig{Radios: slices.Clone(config.Radios)}
	for i := range result.Radios {
		if power := result.Radios[i].TxPowerDBm; power != nil {
			result.Radios[i].TxPowerDBm = new(*power)
		}
	}
	for _, wlan := range config.WLANs {
		if slices.ContainsFunc(edits, func(edit wlanCandidate) bool { return edit.change.Changed && edit.ssid == wlan.SSID }) {
			continue
		}
		wlan.Credentials = nil
		wlan.Networks = slices.Clone(wlan.Networks)
		wlan.CredentialVLANs = slices.Clone(wlan.CredentialVLANs)
		if wlan.VLAN != nil {
			wlan.VLAN = new(*wlan.VLAN)
		}
		if wlan.CredentialCount != nil {
			wlan.CredentialCount = new(*wlan.CredentialCount)
		}
		result.WLANs = append(result.WLANs, wlan)
	}
	slices.SortFunc(result.Radios, func(a, b wireless.RunningRadioConfig) int { return strings.Compare(a.ID, b.ID) })
	slices.SortFunc(result.WLANs, func(a, b wireless.RunningWLANConfig) int { return strings.Compare(a.ID, b.ID) })
	return result
}
