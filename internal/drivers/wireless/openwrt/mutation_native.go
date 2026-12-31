package openwrt

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/cavanaug/lancontrol/internal/wireless"
)

const (
	wlanPendingCheck = `[ ! -s /tmp/.uci/wireless ] && [ ! -s /tmp/.uci/network ] &&
[ ! -e /var/run/uci/wireless ] && [ ! -e /var/run/uci/network ]`
	// The boot ID ties the separate exec connection to the device and boot
	// observed on the interactive read connection.
	wlanBaselineCommand = `w=$(sha256sum /etc/config/wireless) && n=$(sha256sum /etc/config/network) &&
 b=$(cat /proc/sys/kernel/random/boot_id) &&
 printf '%s %s %s' "${w%% *}" "${n%% *}" "$b"`
	transactionStart = `set +x
umask 077
lock=/var/lock/lanctl-wireless
mkdir "$lock" 2>/dev/null || { report busy; exit 0; }
trap 'rm -f "$lock/wireless"; rmdir "$lock"' EXIT
trap 'exit 1' HUP INT TERM
finish() {
  report "$1"
  # Keep the lock held until the CLI finishes live verification.
  IFS= read -r result || :
  exit 0
}
`
)

// Return only section identities and exact SSIDs for unrelated wifi-ifaces.
// For a selected native BSS, project typed fields and the names of its options.
const wlanMutationConfigCommand = `clean_uci() { ` + wlanPendingCheck + `; }
read_baseline() { ` + wlanBaselineCommand + `; }
clean_uci || { printf '%s' stale; exit 0; }
before=$(read_baseline) || exit 1
 config=$(LANCTL_SSID="$lanctl_ssid" ucode -e '
  import { cursor } from "uci";
  let c = cursor("/etc/config", "/tmp/.uci", "");
   let w = c.get_all("wireless"), n = c.get_all("network");
   if (type(w) != "object" || type(n) != "object") exit(1);
   let ssid = b64dec(getenv("LANCTL_SSID"));
   let existing = w["` + existing5GHzBSS + `"];
   let has_ssid = type(ssid) == "string" && ssid != "";
   let scoped = has_ssid && type(existing) == "object" && !existing[".anonymous"] && existing.ssid == ssid;
   for (let name, s in w) {
    if (s[".type"] == "wifi-device") {
      w[name] = { ".type": s[".type"], ".anonymous": s[".anonymous"],
        type: s.type, band: s.band };
      if ("disabled" in s) w[name].disabled = s.disabled;
    } else if (s[".type"] == "wifi-station") {
      if (s[".anonymous"] || (!match(name, /^lanctl_[0-9a-f]{24}_radio1_s[1-9][0-9]*$/) &&
                              !(scoped && match(name, /^` + existing5GHzBSS + `_s[1-9][0-9]*$/))))
        w[name] = { ".type": s[".type"], iface: s.iface };
    } else if (s[".type"] == "wifi-vlan") {
      if (s[".anonymous"] || (!match(name, /^lanctl_[0-9a-f]{24}_radio1_v[1-9][0-9]*$/) &&
                              !(scoped && match(name, /^` + existing5GHzBSS + `_v[1-9][0-9]*$/))))
        w[name] = { ".type": s[".type"], iface: s.iface };
     } else if (s[".type"] == "wifi-iface" && has_ssid && s.ssid == ssid && !s[".anonymous"] &&
                name != "` + existing5GHzBSS + `" && !match(name, /^lanctl_[0-9a-f]{24}_radio1$/)) {
       w[name] = { ".type": s[".type"], ".anonymous": s[".anonymous"], ".option_names": keys(s),
         ssid: s.ssid, device: s.device, mode: s.mode, encryption: s.encryption, key: s.key, network: s.network };
       for (let opt in ["disabled", "ieee80211w", "ocv"])
         if (opt in s) w[name][opt] = s[opt];
     } else if (s[".type"] != "wifi-iface" || s[".anonymous"] ||
               (!match(name, /^lanctl_[0-9a-f]{24}_[a-zA-Z0-9_]+$/) &&
                !(scoped && name == "` + existing5GHzBSS + `"))) {
      w[name] = { ".type": s[".type"], ssid: s.ssid };
    }
  }
  for (let name, s in n) {
    if (s[".type"] == "interface") {
      n[name] = { ".type": s[".type"], ".anonymous": s[".anonymous"],
        device: s.device, proto: s.proto };
    } else if (s[".type"] == "device") {
      n[name] = { ".type": s[".type"], name: s.name, type: s.type, ifname: s.ifname, vid: s.vid };
    } else if (s[".type"] == "bridge-vlan") {
      n[name] = { ".type": s[".type"], device: s.device, vlan: s.vlan, ports: s.ports };
      if ("local" in s) n[name].local = s.local;
    } else {
      delete n[name];
    }
  }
  print(sprintf("%J", { wireless: w, network: n }));
' 2>/dev/null) || exit 1
after=$(read_baseline) || exit 1
if ! clean_uci || [ "$before" != "$after" ]; then printf '%s' stale; exit 0; fi
printf '%s\n%s' "$before" "$config"`

type mutationConfigState struct {
	wirelessHash string
	networkHash  string
	bootID       string
	Wireless     map[string]mutationOptions `json:"wireless"`
	Network      map[string]mutationOptions `json:"network"`
}

var (
	mutationHash          = regexp.MustCompile(`^[0-9a-f]{64}$`)
	mutationBootIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

func (d *Device) readMutationConfig(ctx context.Context, existingSSID string) (mutationConfigState, error) {
	var state mutationConfigState
	scope := "lanctl_ssid='" + base64.StdEncoding.EncodeToString([]byte(existingSSID)) + "'\n"
	out, err := d.session.Command(ctx, "Read WLAN config", scope+wlanMutationConfigCommand)
	if err != nil {
		return state, wireless.OperationFailed("could not read the OpenWrt WLAN mutation configuration")
	}
	if strings.TrimSpace(out) == "stale" {
		return state, wlanConflict("OpenWrt wireless or network configuration changed or has pending UCI changes or overrides")
	}
	header, body, complete := strings.Cut(out, "\n")
	baseline := strings.Fields(header)
	if !complete || len(baseline) != 3 || !mutationHash.MatchString(baseline[0]) ||
		!mutationHash.MatchString(baseline[1]) || !mutationBootIDPattern.MatchString(baseline[2]) || !utf8.ValidString(body) ||
		json.Unmarshal([]byte(body), &state) != nil || state.Wireless == nil || state.Network == nil {
		return mutationConfigState{}, wireless.OperationFailed("OpenWrt returned incomplete WLAN mutation configuration")
	}
	state.wirelessHash, state.networkHash, state.bootID = baseline[0], baseline[1], baseline[2]
	return state, nil
}

// netifd's full status may include key material. Filter on the AP before
// returning only the running interface identity and the relevant settings.
const wlanMutationRuntimeCommand = `status=$(ubus call network.wireless status 2>/dev/null) || exit 1
printf '%s' "$status" | ucode -e '
  import { stdin } from "fs";
  let status = json(stdin), out = {};
  if (type(status) != "object") exit(1);
  for (let id, radio in status) {
    let interfaces = [];
    if (type(radio.interfaces) != "array") exit(1);
    for (let vif in radio.interfaces) push(interfaces, {
      section: vif.section, ifname: vif.ifname, ssid: vif.config?.ssid,
      mode: vif.config?.mode, encryption: vif.config?.encryption, network: vif.config?.network,
      dynamic_vlan: vif.config?.dynamic_vlan == null ? null : "" + vif.config.dynamic_vlan,
      vlans: map(vif.vlans ?? [], a => ({
        section: a.section, ifname: a.ifname, vid: "" + a.config?.vid, network: a.config?.network,
      }))
    });
    out[id] = { up: radio.up, pending: radio.pending, interfaces };
  }
  print(sprintf("%J", out));
' 2>/dev/null`

type mutationRuntimeState map[string]mutationRuntimeRadio

type mutationRuntimeRadio struct {
	Up         *bool                      `json:"up"`
	Pending    *bool                      `json:"pending"`
	Interfaces []mutationRuntimeInterface `json:"interfaces"`
}

type mutationRuntimeInterface struct {
	Section     string                `json:"section"`
	IfName      string                `json:"ifname"`
	SSID        string                `json:"ssid"`
	Mode        string                `json:"mode"`
	Encryption  string                `json:"encryption"`
	Network     any                   `json:"network"`
	DynamicVLAN string                `json:"dynamic_vlan"`
	VLANs       []mutationRuntimeVLAN `json:"vlans"`
}

type mutationRuntimeVLAN struct {
	Section string `json:"section"`
	IfName  string `json:"ifname"`
	VID     string `json:"vid"`
	Network any    `json:"network"`
}

func (d *Device) readMutationRuntime(ctx context.Context) (mutationRuntimeState, string, error) {
	out, err := d.session.Command(ctx, "Read active WLANs", wlanMutationRuntimeCommand)
	var state mutationRuntimeState
	if err != nil || !utf8.ValidString(out) || json.Unmarshal([]byte(out), &state) != nil || len(state) == 0 {
		return nil, "", wireless.OperationFailed("could not read OpenWrt running WLAN status")
	}
	for _, radio := range state {
		if radio.Up == nil || radio.Pending == nil || radio.Interfaces == nil {
			return nil, "", wireless.OperationFailed("OpenWrt returned incomplete radio status")
		}
	}
	digest := sha256.Sum256([]byte(strings.TrimRight(out, "\n")))
	return state, hex.EncodeToString(digest[:]), nil
}

func runtimeHasWLAN(state mutationRuntimeState, expected map[string]wlanInstance, ssid string) bool {
	var seen int
	sections := map[string]bool{ownedWLANSection(ssid, qualified5GHzRadio): true}
	for _, target := range expected {
		sections[target.section] = true
	}
	for radio, status := range state {
		target, wanted := expected[radio]
		encryption := target.encryption
		if encryption == "" {
			encryption = "psk2"
		}
		for _, iface := range status.Interfaces {
			if iface.SSID != ssid && !sections[iface.Section] {
				continue
			}
			if !wanted || iface.Section != target.section || iface.SSID != ssid ||
				!interfaceNamePattern.MatchString(iface.IfName) || iface.Mode != "ap" || iface.Encryption != encryption ||
				!runtimeWLANAttachmentsMatch(iface, target) || !*status.Up || *status.Pending {
				return false
			}
			wanted = false // A second match on the same radio is ambiguous.
			seen++
		}
	}
	return seen == len(expected)
}

func runtimeWLANAttachmentsMatch(iface mutationRuntimeInterface, target wlanInstance) bool {
	if len(target.vlans) == 0 {
		return iface.DynamicVLAN == "" && len(iface.VLANs) == 0 && singleRuntimeNetwork(iface.Network, target.network)
	}
	if iface.DynamicVLAN != "2" || len(iface.VLANs) != len(target.vlans) ||
		(iface.Network != nil && !singleRuntimeNetwork(iface.Network, "")) {
		return false
	}
	seen := make(map[int]bool)
	for _, vlan := range iface.VLANs {
		vid := nativeVLANID(vlan.VID)
		network := target.vlans[vid]
		if network == "" || seen[vid] || vlan.Section != credentialVLANSection(target.section, vid) ||
			vlan.IfName != iface.IfName+"-"+credentialVLANName(vid) || !interfaceNamePattern.MatchString(vlan.IfName) ||
			!singleRuntimeNetwork(vlan.Network, network) {
			return false
		}
		seen[vid] = true
	}
	return true
}

func singleRuntimeNetwork(native any, network string) bool {
	switch value := native.(type) {
	case string:
		return value == network
	case []any:
		return len(value) == 0 && network == "" || len(value) == 1 && value[0] == network
	default:
		return false
	}
}

func runtimePreserved(before, state mutationRuntimeState, ssids map[string]bool) bool {
	for radio, baseline := range before {
		now, exists := state[radio]
		if !exists {
			return false
		}
		for _, iface := range baseline.Interfaces {
			if ssids[iface.SSID] || iface.IfName == "" || !*baseline.Up || *baseline.Pending {
				continue
			}
			if !*now.Up || *now.Pending || !slices.ContainsFunc(now.Interfaces, func(observed mutationRuntimeInterface) bool {
				return observed.Section == iface.Section && observed.SSID == iface.SSID &&
					observed.Mode == iface.Mode && observed.Encryption == iface.Encryption &&
					reflect.DeepEqual(observed.Network, iface.Network) && observed.DynamicVLAN == iface.DynamicVLAN &&
					reflect.DeepEqual(observed.VLANs, iface.VLANs) && interfaceNamePattern.MatchString(observed.IfName)
			}) {
				return false
			}
		}
	}
	return true
}

func runtimeRemovedWLANsAbsent(candidate wlanCandidate, state mutationRuntimeState) bool {
	// Look for removed sections even if the runtime SSID field was lost or
	// changed, including instances removed from only one of several radios.
	for radio, prior := range candidate.current {
		if _, keep := candidate.desired[radio]; !keep {
			for _, status := range state {
				if slices.ContainsFunc(status.Interfaces, func(iface mutationRuntimeInterface) bool {
					return iface.Section == prior.section
				}) {
					return false
				}
			}
		}
	}
	return true
}

// UCI's CLI batch does not report individual command failures reliably. Abort
// staging at the first failed typed operation and save only to the private
// lock directory. Only the wireless package may be committed.
const wlanStageScript = `
  import { stdin } from "fs";
  import { cursor } from "uci";
  let payload = b64dec(stdin.read("all"));
  if (type(payload) != "string") exit(1);
  let ops = json(payload);
  if (type(ops) != "array" || !length(ops)) exit(1);
  let c = cursor("/etc/config", "/var/lock/lanctl-wireless", "");
  if (!c.load("wireless")) exit(1);
  for (let op in ops) {
    if (op.ssid) {
      if (!match(op.section, /^[a-zA-Z0-9_]{1,63}$/) || op.section == "` + existing5GHzBSS + `" ||
          !(op.radio in ["radio0", "radio1"])) exit(1);
      let target = c.get_all("wireless", op.section);
      if (type(target) != "object" || target[".type"] != "wifi-iface" || target[".anonymous"] ||
          target.mode != "ap" || target.device != op.radio || target.ssid != op.ssid ||
          !(target.encryption in ["psk2", "sae", "sae-mixed"])) exit(1);
      if (op.delete) {
        if (op.option || !c.delete("wireless", op.section)) exit(1);
        continue;
      }
      if (!(op.option in ["encryption", "network", "key"]) ||
          (op.option == "encryption" && !(op.value in ["psk2", "sae", "sae-mixed"])) ||
          (op.option == "network" && !match(op.value, /^[a-zA-Z0-9_]{1,63}$/))) exit(1);
      let value = op.option == "network" && type(target.network) == "array" ? [op.value] : op.value;
      if (!c.set("wireless", op.section, op.option, value)) exit(1);
      continue;
    }
    if (!match(op.section, /^(lanctl_[0-9a-f]{24}_radio1|` + existing5GHzBSS + `)(_[sv][1-9][0-9]*)?$/)) exit(1);
    if (op.section == "` + existing5GHzBSS + `") {
      if (!(op.option in ["network", "key", "dynamic_vlan"])) exit(1);
      if (!op.delete && ((op.option == "network" && op.value != "` + primaryNetwork + `") ||
                        (op.option == "dynamic_vlan" && op.value != "2"))) exit(1);
    }
    let station = match(op.section, /_s[1-9][0-9]*$/);
    let vlan = match(op.section, /_v[1-9][0-9]*$/);
    let kind = station ? "wifi-station" : vlan ? "wifi-vlan" : "wifi-iface";
    if (op.option) {
      let options = station ? ["iface", "mac", "key", "vid"] : vlan ?
        ["iface", "name", "vid", "network"] : ["device", "mode", "ssid", "encryption", "network", "key", "dynamic_vlan"];
      if (!(op.option in options) || c.get("wireless", op.section) != kind) exit(1);
      if (op.delete) {
        let removable = station ? ["vid"] : vlan ? [] : ["key", "network", "dynamic_vlan"];
        if (!(op.option in removable) || !c.delete("wireless", op.section, op.option)) exit(1);
      } else {
        let value = op.option in ["iface", "mac"] || (vlan && op.option == "network") ? [op.value] : op.value;
        if (!c.set("wireless", op.section, op.option, value)) exit(1);
      }
    } else if (op.delete) {
      if (c.get("wireless", op.section) != kind || !c.delete("wireless", op.section)) exit(1);
    } else {
      if (op.value != kind || !c.set("wireless", op.section, kind)) exit(1);
    }
  }
  if (!c.save("wireless")) exit(1);
`

func (c wlanCandidate) writeCommand() (string, error) {
	payload, err := json.Marshal(c.edits)
	if err != nil {
		return "", wireless.OperationFailed("could not encode the scoped WLAN change")
	}
	var script strings.Builder
	script.WriteString(transactionStart)
	if len(c.attachments) != 0 {
		script.WriteString(wlanKernelVLANProbe)
	}
	script.WriteString(`read_baseline() { ` + wlanBaselineCommand + `; }
guard() {
  ` + wlanPendingCheck + ` || return 1
  h=$(read_baseline) || return 1
  [ "$h" = "` + c.config.wirelessHash + ` ` + c.config.networkHash + ` ` + c.config.bootID + `" ] || return 1
  baseline=$h
  status=$(
` + wlanMutationRuntimeCommand + `
  ) || return 1
  h=$(printf '%s' "$status" | sha256sum) || return 1
  [ "${h%% *}" = "` + c.runtimeDigest + `" ] || return 1
`)
	for _, path := range slices.Sorted(maps.Keys(c.stationFiles)) {
		if c.stationFiles[path] == "" {
			script.WriteString("  [ ! -s " + path + " ] || return 1\n")
			continue
		}
		script.WriteString("  h=$(sha256sum " + path + ") || return 1\n" +
			"  [ \"${h%% *}\" = \"" + c.stationFiles[path] + "\" ] || return 1\n")
	}
	for _, name := range slices.Sorted(maps.Keys(c.attachments)) {
		c.attachments[name].writeGuard(&script)
	}
	maxScriptBytes := 12 * 1024
	if c.restore != nil {
		// Under the shared lock, require both saved/loaded parity and the
		// same non-secret running projection before staging and commit.
		guard := "  projection=$(\n" + restoreParityProbe + "\n  ) || return 1\n" +
			"  h=$(printf '%s' \"$projection\" | sha256sum) || return 1\n" +
			"  [ \"${h%% *}\" = \"" + c.restore.digest + "\" ] || return 1\n" +
			"  [ \"$(read_baseline)\" = \"$baseline\" ] || return 1\n" +
			"  " + wlanPendingCheck + " || return 1\n"
		script.WriteString(guard)
		maxScriptBytes += len(guard) // Do not widen the budget for variable input.
	}
	script.WriteString(`}
guard || { report stale; exit 0; }
ucode -e '` + wlanStageScript + `' <<'LANCTL_PAYLOAD' 2>/dev/null || { report stage_failed; exit 0; }
`)
	// Keep each physical line short for the BusyBox shell editor. The quoted
	// here-document feeds stdin; the encoded payload never enters process argv.
	encoded := base64.StdEncoding.EncodeToString(payload)
	const chunkSize = 384
	for len(encoded) > chunkSize {
		script.WriteString(encoded[:chunkSize] + "\n")
		encoded = encoded[chunkSize:]
	}
	script.WriteString(encoded + `
LANCTL_PAYLOAD
expected=$(uci -q -C "" -t "$lock" -X show wireless) || { report stage_failed; exit 0; }
guard || { report stale; exit 0; }
uci -q -C "" -t "$lock" commit wireless || exit 1
persisted=$(uci -q -C "" -X show wireless) || exit 1
[ "$persisted" = "$expected" ] || exit 1
/sbin/wifi reload >/dev/null 2>&1 || finish reload_failed
finish committed`)
	if script.Len() > maxScriptBytes {
		return "", wireless.Unsupported("scoped WLAN change exceeds the safe command size")
	}
	for line := range strings.SplitSeq(script.String(), "\n") {
		if len(line) > 448 {
			return "", wireless.Unsupported("scoped WLAN change exceeds the safe shell line size")
		}
	}
	return script.String(), nil
}
