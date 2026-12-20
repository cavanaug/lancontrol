package openwrt

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cavanaug/switchctl/internal/wireless"
)

const radioMutationVerification = "saved_configuration_and_runtime_status"
const lowerChannelRows = `awk '$1=="*" && $3=="MHz" && ($4=="[36]" || $4=="[40]" || $4=="[44]" || $4=="[48]")'`

func (d *Device) addRadioWriteCapability(caps *wireless.Capabilities) {
	_, private := d.session.(sensitiveMutationRunner)
	caps.RadioWrite = private && d.identity.Board == qualifiedBoard &&
		d.identity.Firmware == qualifiedFirmware && d.radioWriteCapable
}

// Read only radio options. The surrounding hashes cover the full saved
// wireless and network files, including options not returned to the caller.
const radioMutationConfigCommand = `clean_uci() { ` + wlanPendingCheck + `; }
read_baseline() { ` + wlanBaselineCommand + `; }
clean_uci || { printf '%s' stale; exit 0; }
before=$(read_baseline) || exit 1
config=$(ucode -e '
  import { cursor } from "uci";
  let c = cursor("/etc/config", "/tmp/.uci", "");
  let wireless = c.get_all("wireless"), radios = {};
  if (type(wireless) != "object") exit(1);
  for (let name, s in wireless) {
    if (s[".type"] != "wifi-device") continue;
    radios[name] = {type: s[".type"], anonymous: s[".anonymous"], driver: s.type, band: s.band,
      country: s.country, disabled: s.disabled, channel: s.channel, htmode: s.htmode, txpower: s.txpower};
  }
  print(sprintf("%J", radios));
' 2>/dev/null) || exit 1
after=$(read_baseline) || exit 1
if ! clean_uci || [ "$before" != "$after" ]; then printf '%s' stale; exit 0; fi
printf '%s\n%s' "$before" "$config"`

type radioMutationSettings struct {
	Type      string `json:"type"`
	Anonymous *bool  `json:"anonymous"`
	Driver    string `json:"driver"`
	Band      string `json:"band"`
	Country   string `json:"country"`
	Disabled  string `json:"disabled"`
	Channel   string `json:"channel"`
	HTMode    string `json:"htmode"`
	TxPower   string `json:"txpower"`
}

type radioMutationConfig struct {
	baseline [3]string // wireless hash, network hash, boot ID
	radios   map[string]radioMutationSettings
}

func (d *Device) readRadioMutationConfig(ctx context.Context) (radioMutationConfig, error) {
	out, err := d.read(ctx, "radio mutation configuration", radioMutationConfigCommand)
	if err != nil {
		return radioMutationConfig{}, err
	}
	if strings.TrimSpace(out) == "stale" {
		return radioMutationConfig{}, wlanConflict("OpenWrt wireless or network configuration changed or has pending UCI changes or overrides")
	}
	header, body, complete := strings.Cut(out, "\n")
	fields := strings.Fields(header)
	var config radioMutationConfig
	if !complete || len(fields) != 3 || !mutationHash.MatchString(fields[0]) ||
		!mutationHash.MatchString(fields[1]) || !mutationBootIDPattern.MatchString(fields[2]) ||
		json.Unmarshal([]byte(body), &config.radios) != nil || len(config.radios) == 0 {
		return radioMutationConfig{}, wireless.Unavailable("OpenWrt returned incomplete radio mutation configuration")
	}
	copy(config.baseline[:], fields)
	return config, nil
}

type radioMutationEdit struct {
	option, value string
}

type radioCandidate struct {
	config        radioMutationConfig
	desired       radioMutationSettings
	runtime       mutationRuntimeState
	runtimeDigest string
	interfaces    map[string]interfaceObservation
	names         []string
	phy           string
	channelDigest [sha256.Size]byte
	edits         []radioMutationEdit
	change        wireless.Change
}

func (d *Device) mutateRadio(ctx context.Context, req wireless.RadioUpdate, apply bool) (wireless.Change, error) {
	if req.ID != qualified5GHzRadio || req.Channel != nil && !qualifiedRadioChannel(*req.Channel) ||
		req.WidthMHz != nil && *req.WidthMHz != 20 && *req.WidthMHz != 40 && *req.WidthMHz != 80 ||
		req.TxPowerDBm != nil && *req.TxPowerDBm == 0 {
		return wireless.Change{}, wireless.Unsupported("OpenWrt radio writes require radio1, channels 36/40/44/48, 20/40/80 MHz width and positive fixed power")
	}
	candidate, err := d.planRadio(ctx, req)
	if err != nil || !apply || !candidate.change.Changed {
		return candidate.change, err
	}
	fresh, err := d.planRadio(ctx, req)
	if err != nil {
		return wireless.Change{}, err
	}
	if !reflect.DeepEqual(candidate, fresh) {
		return wireless.Change{}, wlanConflict("OpenWrt radio state changed while planning; read the device and try again")
	}
	return d.applyRadio(ctx, candidate, req)
}

func qualifiedRadioChannel(channel int) bool {
	return channel == 36 || channel == 40 || channel == 44 || channel == 48
}

func (d *Device) planRadio(ctx context.Context, req wireless.RadioUpdate) (radioCandidate, error) {
	config, err := d.readRadioMutationConfig(ctx)
	if err != nil {
		return radioCandidate{}, err
	}
	saved := config.radios[qualified5GHzRadio]
	channel, _ := strconv.Atoi(saved.Channel)
	width := radioMutationWidth(saved.HTMode)
	if saved.Type != "wifi-device" || saved.Anonymous == nil || *saved.Anonymous ||
		saved.Driver != "mac80211" || saved.Band != "5g" || saved.Country != "" ||
		saved.Disabled != "" && saved.Disabled != "0" || !qualifiedRadioChannel(channel) ||
		saved.Channel != strconv.Itoa(channel) || width == 0 {
		return radioCandidate{}, wireless.Unsupported("OpenWrt radio1 is outside the qualified country-unset, fixed-channel HE scope")
	}
	runtime, digest, err := d.readMutationRuntime(ctx)
	if err != nil {
		return radioCandidate{}, err
	}
	interfaces, err := d.interfaceInfo(ctx)
	if err != nil {
		return radioCandidate{}, err
	}
	names, phy, ok := radioMutationInterfaces(runtime[qualified5GHzRadio], interfaces, channel, width)
	if !ok {
		return radioCandidate{}, wlanConflict("OpenWrt radio1 does not have a stable access-point topology with the saved operating channel and width")
	}
	channelRows, err := d.read(ctx, "regulatory channel restrictions", "radio=$(LC_ALL=C iw phy "+phy+" info) || exit 1\n"+
		`printf '%s\n' "$radio" | `+lowerChannelRows)
	if err != nil {
		return radioCandidate{}, wireless.Unavailable("could not read OpenWrt radio1 channel restrictions")
	}
	options := parseChannelOptions(channelRows)
	if !radioOptionsAllow(options, channel, width, nil) {
		return radioCandidate{}, wireless.Unsupported("OpenWrt radio1 is operating outside the qualified non-DFS channel block")
	}
	desired := saved
	if req.Channel != nil {
		channel = *req.Channel
		desired.Channel = strconv.Itoa(channel)
	}
	if req.WidthMHz != nil {
		width = *req.WidthMHz
		desired.HTMode = "HE" + strconv.Itoa(width)
	}
	if req.TxPowerDBm != nil {
		desired.TxPower = strconv.Itoa(*req.TxPowerDBm)
	}
	var power *int
	if desired.TxPower != "" {
		value, err := strconv.Atoi(desired.TxPower)
		if err != nil || value < 0 || strconv.Itoa(value) != desired.TxPower {
			return radioCandidate{}, wireless.Unsupported("OpenWrt radio1 transmit power is outside the qualified integer dBm scope")
		}
		power = &value
	}
	if !radioOptionsAllow(options, channel, width, power) {
		return radioCandidate{}, wireless.Unsupported("the requested OpenWrt radio channel block or power is outside the kernel-reported limits")
	}
	for _, name := range names {
		out, err := d.read(ctx, "radio mutation station check", "LC_ALL=C iw dev "+name+" station dump")
		if err != nil {
			return radioCandidate{}, err
		}
		if strings.TrimSpace(out) != "" {
			return radioCandidate{}, wireless.Conflict("radio_not_idle", "OpenWrt radio1 has active stations or its idle state could not be established")
		}
	}
	candidate := radioCandidate{
		config: config, desired: desired, runtime: runtime, runtimeDigest: digest, interfaces: interfaces,
		names: names, phy: phy, channelDigest: sha256.Sum256([]byte(strings.TrimRight(channelRows, "\n"))),
		change: wireless.Change{Resource: "radio", Steps: []string{}},
	}
	candidate.planEdits(saved)
	if !candidate.change.Changed {
		if req.TxPowerDBm != nil && !d.radioPowerMatches(ctx, names, *req.TxPowerDBm) {
			return radioCandidate{}, wlanConflict("saved and actual OpenWrt radio1 transmit power differ")
		}
		candidate.change.Verification = radioMutationVerification
	}
	return candidate, nil
}

func radioMutationWidth(mode string) int {
	switch mode {
	case "HE20":
		return 20
	case "HE40":
		return 40
	case "HE80":
		return 80
	default:
		return 0
	}
}

func radioOptionsAllow(options []wireless.Channel, channel, width int, power *int) bool {
	first, last := channel, channel
	switch width {
	case 40:
		// The lower 40 MHz block is 36/40; the upper one is 44/48.
		first = 36 + (channel-36)/8*8
		last = first + 4
	case 80:
		first, last = 36, 48
	}
	for n := first; n <= last; n += 4 {
		var matches int
		for _, option := range options {
			if option.Number != n {
				continue
			}
			if option.FrequencyMHz != 5000+5*n || option.Disabled || option.NoIR || option.DFS ||
				option.MaxTxPowerDBm == nil || power != nil && float64(*power) > *option.MaxTxPowerDBm {
				return false
			}
			matches++
		}
		if matches != 1 {
			return false
		}
	}
	return true
}

func radioMutationInterfaces(state mutationRuntimeRadio, interfaces map[string]interfaceObservation, channel, width int) ([]string, string, bool) {
	if state.Up == nil || !*state.Up || state.Pending == nil || *state.Pending || len(state.Interfaces) == 0 {
		return nil, "", false
	}
	var names []string
	var phy string
	for _, iface := range state.Interfaces {
		name := iface.IfName
		observed := interfaces[name]
		if !interfaceNamePattern.MatchString(name) || iface.Mode != "ap" || observed.mode != "AP" ||
			!phyNamePattern.MatchString(observed.phy) || phy != "" && observed.phy != phy ||
			slices.Contains(names, name) || observed.channel == nil || *observed.channel != channel ||
			observed.width == nil || *observed.width != width ||
			observed.frequency == nil || *observed.frequency != 5000+5*channel {
			return nil, "", false
		}
		names = append(names, name)
		phy = observed.phy
	}
	for name, observed := range interfaces {
		if observed.phy == phy && !slices.Contains(names, name) {
			return nil, "", false
		}
	}
	slices.Sort(names)
	return names, phy, true
}

func (c *radioCandidate) planEdits(saved radioMutationSettings) {
	for _, field := range []struct{ option, old, value, label string }{
		{"channel", saved.Channel, c.desired.Channel, "Set the fixed 5 GHz channel"},
		{"htmode", saved.HTMode, c.desired.HTMode, "Set the 5 GHz HE channel width"},
		{"txpower", saved.TxPower, c.desired.TxPower, "Set the 5 GHz transmit power"},
	} {
		if field.old != field.value {
			c.edits = append(c.edits, radioMutationEdit{field.option, field.value})
			c.change.Steps = append(c.change.Steps, field.label)
		}
	}
	c.change.Changed = len(c.edits) != 0
	if c.change.Changed {
		c.change.Steps = append(c.change.Steps, "Commit wireless configuration and request a netifd reload")
	}
}

func (c radioCandidate) writeCommand() string {
	saved := c.config.radios[qualified5GHzRadio]
	channel, _ := strconv.Atoi(saved.Channel)
	frequency := strconv.Itoa(5000 + 5*channel)
	width := strconv.Itoa(radioMutationWidth(saved.HTMode))
	var script strings.Builder
	script.WriteString(transactionStart + `read_baseline() { ` + wlanBaselineCommand + `; }
guard() {
  ` + wlanPendingCheck + ` || return 1
  h=$(read_baseline) || return 1
  [ "$h" = "` + strings.Join(c.config.baseline[:], " ") + `" ] || return 1
  status=$(
` + wlanMutationRuntimeCommand + `
  ) || return 1
  h=$(printf '%s' "$status" | sha256sum) || return 1
  [ "${h%% *}" = "` + c.runtimeDigest + `" ] || return 1
  live=$(LC_ALL=C iw dev 2>/dev/null) || return 1
  printf '%s\n' "$live" | awk -v phy='phy#` + strings.TrimPrefix(c.phy, "phy") + `' \
    -v names='` + strings.Join(c.names, " ") + `' -v channel='` + saved.Channel + `' -v freq='(` + frequency + `' -v width='` + width + `' '
    BEGIN {
      n = split(names, list, " ")
      for (i = 1; i <= n; i++) expected[list[i]] = 1
    }
    /^phy#/ { target = $1 == phy; name = "" }
    target && $1 == "Unnamed/non-netdev" { invalid = 1; name = "" }
    target && $1 == "Interface" {
      name = $2
      if (!expected[name] || ++seen[name] != 1) invalid = 1
    }
    target && $1 == "type" {
      if ($2 != "AP" || NF != 2 || ++modes[name] != 1) invalid = 1
    }
    target && $1 == "channel" {
      if ($2 != channel || $3 != freq || $4 != "MHz)," || $5 != "width:" ||
          $6 != width || $7 !~ /^MHz,?$/ || ++channels[name] != 1) invalid = 1
    }
    END {
      for (name in expected)
        if (!seen[name] || !modes[name] || !channels[name]) invalid = 1
      exit invalid
    }
  ' || return 1
  radio=$(LC_ALL=C iw phy ` + c.phy + ` info) || return 1
  rows=$(printf '%s\n' "$radio" | ` + lowerChannelRows + `) || return 1
  h=$(printf '%s' "$rows" | sha256sum) || return 1
  [ "${h%% *}" = "` + fmt.Sprintf("%x", c.channelDigest) + `" ]
}
quiet() {
`)
	// Names passed both the kernel/netifd cross-check and the interface name
	// allowlist. Never pass station output back over SSH.
	for _, name := range c.names {
		fmt.Fprintf(&script, "  stations=$(LC_ALL=C iw dev %s station dump 2>/dev/null) || return 1\n", name)
		script.WriteString("  [ -z \"$stations\" ] || return 1\n")
	}
	script.WriteString(`}
guard || { report stale; exit 0; }
quiet || { report stations; exit 0; }
ucode -e '
  import { cursor } from "uci";
  let c = cursor("/etc/config", "/var/lock/wifictl-wireless", "");
  if (!c.load("wireless") || c.get("wireless", "radio1") != "wifi-device") exit(1);
`)
	// Section and option names are fixed. Values are canonical, bounded
	// integers or HE modes derived by the planner.
	for _, edit := range c.edits {
		fmt.Fprintf(&script, "  if (!c.set(\"wireless\", \"radio1\", %q, %q)) exit(1);\n", edit.option, edit.value)
	}
	script.WriteString(`  if (!c.save("wireless")) exit(1);
' 2>/dev/null || exit 1
expected=$(uci -q -C "" -t "$lock" -X show wireless) || exit 1
guard || exit 1
quiet || exit 1
uci -q -C "" -t "$lock" commit wireless || exit 1
persisted=$(uci -q -C "" -X show wireless) || exit 1
[ "$persisted" = "$expected" ] || exit 1
quiet || exit 1
/sbin/wifi reload >/dev/null 2>&1 || finish reload_failed
finish committed`)
	return script.String()
}

func (d *Device) applyRadio(ctx context.Context, candidate radioCandidate, req wireless.RadioUpdate) (wireless.Change, error) {
	if ctx.Err() != nil {
		return wireless.Change{}, wireless.Unavailable("OpenWrt radio mutation was canceled before apply")
	}
	runner, ok := d.session.(sensitiveMutationRunner)
	if !ok {
		return wireless.Change{}, wireless.Unsupported("OpenWrt radio apply requires a protected session")
	}
	change := candidate.change
	verified := false
	status, err := runner.RunTransaction(ctx, "radio mutation apply", candidate.config.baseline[2], candidate.writeCommand(), func(ctx context.Context, status string) {
		if status != "committed" && status != "reload_failed" {
			return
		}
		saved, err := d.readRadioMutationConfig(ctx)
		expected := maps.Clone(candidate.config.radios)
		expected[qualified5GHzRadio] = candidate.desired
		change.SavedConfigurationVerified = err == nil && saved.baseline[1] == candidate.config.baseline[1] &&
			saved.baseline[2] == candidate.config.baseline[2] && reflect.DeepEqual(saved.radios, expected)
		verified = change.SavedConfigurationVerified && status == "committed" &&
			d.verifyRadioRuntime(ctx, candidate, req)
	})
	if status == "not_started" {
		return wireless.Change{}, wireless.Unavailable("could not open a verified OpenWrt radio write channel")
	}
	if err == nil {
		switch status {
		case "busy":
			return wireless.Change{}, wireless.Conflict("apply_in_progress", "another wifictl apply holds the device lock")
		case "stale":
			return wireless.Change{}, wireless.Conflict("state_changed", "OpenWrt configuration, radio topology, or channel restrictions changed before staging")
		case "stations":
			return wireless.Change{}, wireless.Conflict("radio_not_idle", "OpenWrt radio1 is no longer provably idle")
		case "committed":
			if verified {
				change.Applied = true
				change.Verification = radioMutationVerification
				return change, nil
			}
		}
	}
	change.Verification = "uncertain"
	return change, &wireless.Failure{Code: "apply_uncertain", Message: "OpenWrt radio apply was attempted; saved configuration or operating RF settings could not be verified"}
}

func (d *Device) verifyRadioRuntime(ctx context.Context, candidate radioCandidate, req wireless.RadioUpdate) bool {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	ticker := time.NewTicker(400 * time.Millisecond)
	defer ticker.Stop()
	channel, _ := strconv.Atoi(candidate.desired.Channel)
	width := radioMutationWidth(candidate.desired.HTMode)
	for ctx.Err() == nil {
		runtime, _, err := d.readMutationRuntime(ctx)
		if err != nil {
			return false
		}
		interfaces, err := d.interfaceInfo(ctx)
		if err != nil {
			return false
		}
		names, phy, ok := radioMutationInterfaces(runtime[qualified5GHzRadio], interfaces, channel, width)
		if ok && phy == candidate.phy && reflect.DeepEqual(runtime, candidate.runtime) &&
			radioOtherInterfacesMatch(candidate.interfaces, interfaces, phy) &&
			(req.TxPowerDBm == nil || d.radioPowerMatches(ctx, names, *req.TxPowerDBm)) {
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

func radioOtherInterfacesMatch(before, after map[string]interfaceObservation, targetPHY string) bool {
	if len(before) != len(after) {
		return false
	}
	for name, observed := range before {
		if observed.phy != targetPHY && !reflect.DeepEqual(observed, after[name]) {
			return false
		}
	}
	return true
}

func (d *Device) radioPowerMatches(ctx context.Context, names []string, power int) bool {
	for _, name := range names {
		out, err := d.read(ctx, "radio mutation transmit power", "LC_ALL=C iw dev "+name+" info")
		if err != nil {
			return false
		}
		var matches int
		for line := range strings.SplitSeq(out, "\n") {
			fields := strings.Fields(line)
			if len(fields) == 3 && fields[0] == "txpower" && fields[2] == "dBm" {
				value, err := strconv.ParseFloat(fields[1], 64)
				if err != nil || value != float64(power) {
					return false
				}
				matches++
			}
		}
		if matches != 1 {
			return false
		}
	}
	return true
}
