package openwrt

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"regexp"
	"strconv"
	"strings"

	"github.com/cavanaug/switchctl/internal/wireless"
)

type vlanAttachment struct {
	network      string
	device       string
	bridge       string
	proto        string
	vlan         int
	kernelDigest string
}

var qualifiedVLANPort = regexp.MustCompile(`^(lan[1-5])(?::(t|u\*?))?$`)

type bridgePortVLAN struct {
	flags        int
	implicitPVID bool
}

const (
	primaryNetwork = "lan"
	primaryVLAN    = 1
	vlanPVID       = 2 // Linux BRIDGE_VLAN_INFO_PVID.
	vlanUntagged   = 4 // Linux BRIDGE_VLAN_INFO_UNTAGGED.
)

func (d *Device) resolveVLAN(ctx context.Context, network map[string]mutationOptions, name string, vid int) (vlanAttachment, error) {
	return d.resolveWLANAttachment(ctx, network, name, vid, false)
}

// The default BSS already uses this LAN. Allow it only for in-place PPSK
// changes on that BSS, and prove the same live VLAN before using it per key.
func (d *Device) resolvePrimaryVLAN(ctx context.Context, network map[string]mutationOptions) (vlanAttachment, error) {
	return d.resolveWLANAttachment(ctx, network, primaryNetwork, primaryVLAN, true)
}

func (d *Device) resolveWLANAttachment(ctx context.Context, network map[string]mutationOptions, name string, vid int, primary bool) (vlanAttachment, error) {
	var attachment vlanAttachment
	proto := "none"
	if primary {
		proto = "dhcp"
	}
	for section, options := range network {
		if options.value(".type") != "interface" || (name != "" && section != name) {
			continue
		}
		device := options.value("device")
		dot := strings.LastIndexByte(device, '.')
		if dot < 1 || !interfaceNamePattern.MatchString(device) {
			continue
		}
		id, err := strconv.Atoi(device[dot+1:])
		if err != nil || id < 1 || id > 4094 || strconv.Itoa(id) != device[dot+1:] || (vid != 0 && vid != id) {
			continue
		}
		if attachment.network != "" {
			return vlanAttachment{}, wlanConflict("more than one logical network matches the requested VLAN")
		}
		if options[".anonymous"] != false || !mutationSectionName.MatchString(section) ||
			options.value("proto") != proto || primary && device != "br-lan.1" {
			return vlanAttachment{}, wireless.Unsupported("WLAN attachment does not match a qualified AP-side network")
		}
		attachment = vlanAttachment{network: section, device: device, bridge: device[:dot], proto: proto, vlan: id}
	}
	if attachment.network == "" {
		return vlanAttachment{}, wlanConflict("no existing logical network has the requested bridge VLAN attachment")
	}
	for section, options := range network {
		if section != attachment.network && options.value(".type") == "interface" &&
			(options.value("device") == attachment.device || options.value("device") == "@"+attachment.network) {
			return vlanAttachment{}, wlanConflict("the VLAN attachment is shared by another logical network")
		}
	}
	ports, err := configuredBridgePorts(network, attachment, !primary)
	if err != nil {
		return vlanAttachment{}, err
	}
	live, err := d.session.Read(ctx, "WLAN mutation attachment", attachment.runtimeCommand())
	if err != nil {
		return vlanAttachment{}, wireless.Unavailable("could not read OpenWrt VLAN attachment status")
	}
	var status struct {
		Up       *bool  `json:"up"`
		Pending  *bool  `json:"pending"`
		Dynamic  *bool  `json:"dynamic"`
		Proto    string `json:"proto"`
		Device   string `json:"device"`
		L3Device string `json:"l3_device"`
	}
	if json.Unmarshal([]byte(live), &status) != nil || status.Up == nil || !*status.Up ||
		status.Pending == nil || *status.Pending || status.Dynamic == nil || *status.Dynamic ||
		status.Proto != attachment.proto || status.Device != attachment.device || status.L3Device != attachment.device {
		return vlanAttachment{}, wlanConflict("the requested logical network is not running on the expected bridge VLAN device")
	}
	kernel, err := d.session.Read(ctx, "WLAN mutation bridge VLANs", attachment.kernelCommand())
	if err != nil {
		return vlanAttachment{}, wireless.Unavailable("could not read the VLAN-filtering bridge from the OpenWrt kernel")
	}
	if !kernelBridgePortsMatch(kernel, attachment, ports) {
		return vlanAttachment{}, wlanConflict("OpenWrt bridge and wired port membership do not match the existing VLAN")
	}
	digest := sha256.Sum256([]byte(strings.TrimRight(kernel, "\n")))
	attachment.kernelDigest = hex.EncodeToString(digest[:])
	return attachment, nil
}

func configuredBridgePorts(network map[string]mutationOptions, attachment vlanAttachment, requireTagged bool) (map[string]bridgePortVLAN, error) {
	var bridge, upper, vlan, tagged bool
	ports := make(map[string]bridgePortVLAN)
	for _, options := range network {
		switch options.value(".type") {
		case "device":
			switch options.value("name") {
			case attachment.bridge:
				if bridge || options.value("type") != "bridge" {
					return nil, wlanConflict("the AP-side bridge definition is ambiguous")
				}
				bridge = true
			case attachment.device:
				if upper || options.value("type") != "8021q" || options.value("ifname") != attachment.bridge ||
					options.value("vid") != strconv.Itoa(attachment.vlan) {
					return nil, wlanConflict("the VLAN upper device does not match the configured bridge and VLAN ID")
				}
				upper = true
			}
		case "bridge-vlan":
			if options.value("device") != attachment.bridge || options.value("vlan") != strconv.Itoa(attachment.vlan) {
				continue
			}
			if local, exists := options["local"]; vlan || exists && local != "1" {
				return nil, wlanConflict("the bridge VLAN is ambiguous or not enabled on the bridge itself")
			}
			vlan = true
			values, ok := options["ports"].([]any)
			if !ok {
				return nil, wlanConflict("the bridge VLAN has no qualified LAN members")
			}
			for _, value := range values {
				member, _ := value.(string)
				match := qualifiedVLANPort.FindStringSubmatch(member)
				if match == nil {
					return nil, wlanConflict("the bridge VLAN has an unknown LAN member")
				}
				if _, exists := ports[match[1]]; exists {
					return nil, wlanConflict("the bridge VLAN has a duplicate LAN member")
				}
				switch match[2] {
				case "t":
					tagged = true
					ports[match[1]] = bridgePortVLAN{}
				case "u":
					ports[match[1]] = bridgePortVLAN{flags: vlanUntagged}
				case "u*":
					ports[match[1]] = bridgePortVLAN{flags: vlanUntagged | vlanPVID}
				case "":
					// A bare port is untagged; netifd can choose its PVID
					// from the port's other VLAN memberships.
					ports[match[1]] = bridgePortVLAN{flags: vlanUntagged, implicitPVID: true}
				}
			}
		}
	}
	if !bridge || !vlan || len(ports) == 0 {
		return nil, wlanConflict("the logical network lacks a VLAN-aware bridge with existing LAN members")
	}
	if requireTagged && !tagged {
		return nil, wlanConflict("the logical network lacks a VLAN-aware bridge with an existing tagged LAN member")
	}
	return ports, nil
}

func kernelBridgePortsMatch(text string, attachment vlanAttachment, ports map[string]bridgePortVLAN) bool {
	// Require the bridge's local membership and all configured wired
	// memberships, including egress and explicitly configured PVID flags.
	expected := maps.Clone(ports)
	expected[attachment.bridge] = bridgePortVLAN{}
	var rows [][]json.RawMessage
	if json.Unmarshal([]byte(text), &rows) != nil {
		return false
	}
	seen := make(map[string]bool)
	for _, row := range rows {
		var link string
		var entries [][]*int
		if len(row) != 2 || json.Unmarshal(row[0], &link) != nil ||
			!interfaceNamePattern.MatchString(link) || seen[link] ||
			json.Unmarshal(row[1], &entries) != nil || entries == nil {
			return false
		}
		seen[link] = true
		for _, entry := range entries {
			if len(entry) != 3 || entry[0] == nil || entry[1] == nil {
				return false
			}
			if entry[2] != nil && *entry[0] <= attachment.vlan && attachment.vlan <= *entry[2] {
				return false
			}
			if *entry[0] != attachment.vlan {
				continue
			}
			want, found := expected[link]
			flags := *entry[1]
			if want.implicitPVID {
				flags &^= vlanPVID
			}
			if entry[2] != nil || !found || flags != want.flags {
				return false
			}
			delete(expected, link)
		}
	}
	return len(expected) == 0
}

// Share the probe across all attachments in a native transaction. Query the
// kernel rather than treating a dotted device name as VLAN evidence.
const wlanKernelVLANProbe = `read_bridge_vlan() (
 bridge=$1 device=$2 vlan=$3
 [ "$(cat "/sys/class/net/$bridge/bridge/vlan_filtering" 2>/dev/null)" = 1 ] &&
 [ "$(cat "/sys/class/net/$bridge/bridge/vlan_protocol" 2>/dev/null)" = 0x8100 ] &&
 awk -F '|' -v dev="$device" -v vid="$vlan" -v lower="$bridge" '
   { for (i = 1; i <= NF; i++) gsub(/^[ \t]+|[ \t]+$/, "", $i); }
   $1 == dev { seen++; if (NF == 3 && $2 == vid && $3 == lower) matched++; }
   END { exit !(seen == 1 && matched == 1); }
 ' /proc/net/vlan/config 2>/dev/null &&
 WIFICTL_BRIDGE="$bridge" ucode -e '
   import * as r from "rtnl";
   import { stat } from "fs";
   let bridge = getenv("WIFICTL_BRIDGE");
   let rows = r.request(r.const.RTM_GETLINK, r.const.NLM_F_DUMP,
     { family: r.const.AF_BRIDGE, ext_mask: 2 });
  if (type(rows) != "array") exit(1);
  let out = [];
  for (let x in rows) {
     if (x.ifname != bridge && x.master != bridge) continue;
     if (x.ifname != bridge && stat("/sys/class/net/" + x.ifname + "/phy80211")) continue;
    let entries = x.af_spec?.bridge?.bridge_vlan_info;
    push(out, [x.ifname, entries == null ? [] : map(entries, t => [t.vid, t.flags, t.vid_end])]);
  }
  print(sprintf("%J", out));
 ' 2>/dev/null
)
`

func (a vlanAttachment) kernelProbeCall() string {
	// These identifiers have passed the UCI and Linux name allowlists.
	return `read_bridge_vlan '` + a.bridge + `' '` + a.device + `' ` + strconv.Itoa(a.vlan)
}

func (a vlanAttachment) kernelCommand() string {
	return wlanKernelVLANProbe + a.kernelProbeCall()
}

func (a vlanAttachment) runtimeCommand() string {
	return `ubus call network.interface.` + a.network + ` status 2>/dev/null`
}

func (a vlanAttachment) writeGuard(script *strings.Builder) {
	script.WriteString(`  v=$(` + a.kernelProbeCall() + `) || return 1
  h=$(printf '%s' "$v" | sha256sum) || return 1
  [ "${h%% *}" = "` + a.kernelDigest + `" ] || return 1
  s=$(` + a.runtimeCommand() + `) || return 1
  d=$(printf '%s' "$s" | ucode -e '
    import { stdin } from "fs";
    let s = json(stdin);
    if (s.up !== true || s.pending !== false || s.dynamic !== false ||
        s.proto != "` + a.proto + `" || !s.device || s.device != s.l3_device) exit(1);
    print(s.device);
  ' 2>/dev/null) || return 1
  [ "$d" = "` + a.device + `" ] || return 1
`)
}
