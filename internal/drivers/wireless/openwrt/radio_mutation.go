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
const dfsCACPending = "dfs_cac_pending"

func mutationChannelRows(band string) string {
	if band == "2g" {
		return `awk '$1=="*" && $3=="MHz" && $2+0>=2412 && $2+0<=2484'`
	}
	// Omit the changing elapsed time from the guard digest.
	return `awk '$1=="*" && $3=="MHz" { selected=($2+0>=5000 && $2+0<5925); if(selected) print; next }
 selected && $1=="DFS" && $2=="state:" { print $1, $2, $3 }'`
}

func (d *Device) addRadioWriteCapability(caps *wireless.Capabilities) {
	_, private := d.session.(sensitiveMutationRunner)
	caps.RadioWrite = private && d.identity.Board == qualifiedBoard &&
		d.identity.Firmware == qualifiedFirmware && len(d.radioWriteRadios) > 0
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
	id, option, value string
}

type radioCandidate struct {
	id            string
	operating     radioOperating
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
	dfs           bool
}

func (d *Device) mutateRadio(ctx context.Context, req wireless.RadioUpdate, apply bool) (wireless.Change, error) {
	band := radioMutationBand(req.ID)
	if !d.radioWriteRadios[req.ID] || req.Channel != nil && radioMutationFrequency(band, *req.Channel) == 0 ||
		req.WidthMHz != nil && !radioMutationWidthAllowed(band, *req.WidthMHz) ||
		req.TxPowerDBm != nil && *req.TxPowerDBm == 0 {
		return wireless.Change{}, wireless.Unsupported("requested OpenWrt radio, channel, width, or power mode is outside the supported write scope")
	}
	candidate, err := d.planRadio(ctx, req)
	if err != nil || !candidate.change.Changed {
		return candidate.change, err
	}
	if !apply {
		candidate.change.AssociatedStations = d.radioStationCount(ctx, candidate.names)
		return candidate.change, nil
	}
	fresh, err := d.planRadio(ctx, req)
	if err != nil {
		return wireless.Change{}, err
	}
	if !reflect.DeepEqual(candidate, fresh) {
		return wireless.Change{}, wlanConflict("OpenWrt radio state changed while planning; read the device and try again")
	}
	fresh.change.AssociatedStations = d.radioStationCount(ctx, fresh.names)
	return d.applyRadio(ctx, fresh, req)
}

func radioMutationBand(id string) string {
	switch id {
	case qualified2GHzRadio:
		return "2g"
	case qualified5GHzRadio:
		return "5g"
	default:
		return ""
	}
}

func radioMutationFrequency(band string, channel int) int {
	if band == "2g" && channel >= 1 && channel <= 13 {
		// Channel 14 is outside the HT/HE write scope.
		return 2407 + 5*channel
	}
	if band == "5g" && channel >= 1 && channel <= 184 {
		return 5000 + 5*channel
	}
	return 0
}

func radioMutationWidthAllowed(band string, width int) bool {
	return width == 20 || width == 40 || band == "5g" && (width == 80 || width == 160)
}

func (d *Device) planRadio(ctx context.Context, req wireless.RadioUpdate) (radioCandidate, error) {
	config, err := d.readRadioMutationConfig(ctx)
	if err != nil {
		return radioCandidate{}, err
	}
	saved := config.radios[req.ID]
	band := radioMutationBand(req.ID)
	configured := radioOperation(saved)
	if saved.Type != "wifi-device" || saved.Anonymous == nil || *saved.Anonymous ||
		saved.Driver != "mac80211" || saved.Band != band ||
		band == "5g" && !strings.HasPrefix(saved.HTMode, "HE") ||
		saved.Disabled != "" && saved.Disabled != "0" || configured.frequency == 0 ||
		saved.Channel != strconv.Itoa(configured.channel) || !radioMutationWidthAllowed(band, configured.width) {
		return radioCandidate{}, wireless.Unsupported("OpenWrt radio writes require a supported active, fixed-channel HT or HE configuration")
	}
	runtime, digest, err := d.readMutationRuntime(ctx)
	if err != nil {
		return radioCandidate{}, err
	}
	interfaces, err := d.interfaceInfo(ctx)
	if err != nil {
		return radioCandidate{}, err
	}
	// A previous apply or a native channel switch can leave saved and
	// operating settings different. Guard each observed baseline separately.
	operating, names, phy, ok := observedRadioOperation(runtime[req.ID], interfaces, band)
	if !ok {
		return radioCandidate{}, wlanConflict("OpenWrt radio does not have a stable access-point topology on one observed channel")
	}
	if operating.channel != configured.channel && req.Channel == nil {
		return radioCandidate{}, wlanConflict(fmt.Sprintf("saved channel is %d but the radio is operating on %d; specify the intended channel explicitly",
			configured.channel, operating.channel))
	}
	channelRows, err := d.read(ctx, "regulatory channel restrictions", "radio=$(LC_ALL=C iw phy "+phy+" info) || exit 1\n"+
		`printf '%s\n' "$radio" | `+mutationChannelRows(band))
	if err != nil {
		return radioCandidate{}, wireless.Unavailable("could not read OpenWrt radio channel restrictions")
	}
	options := parseChannelOptions(channelRows)
	desired := saved
	if req.Channel != nil {
		desired.Channel = strconv.Itoa(*req.Channel)
	}
	if req.WidthMHz != nil && *req.WidthMHz != configured.width {
		desired.HTMode = saved.HTMode[:2] + strconv.Itoa(*req.WidthMHz)
	}
	if req.TxPowerDBm != nil {
		desired.TxPower = strconv.Itoa(*req.TxPowerDBm)
	}
	var power *int
	if desired.TxPower != "" {
		value, err := strconv.Atoi(desired.TxPower)
		if err != nil || value < 0 || strconv.Itoa(value) != desired.TxPower {
			return radioCandidate{}, wireless.Unsupported("OpenWrt radio transmit power is outside the qualified integer dBm scope")
		}
		power = &value
	}
	dfs, cac, err := radioOptionsAllow(options, desired, power)
	if err != nil {
		return radioCandidate{}, err
	}
	proposed := radioOperation(desired)
	candidate := radioCandidate{
		id: req.ID, operating: operating, dfs: dfs,
		config: config, desired: desired, runtime: runtime, runtimeDigest: digest, interfaces: interfaces,
		names: names, phy: phy, channelDigest: sha256.Sum256([]byte(strings.TrimRight(channelRows, "\n"))),
		change: wireless.Change{
			Resource: "radio", Steps: []string{},
			Proposed:        &wireless.RadioUpdate{ID: req.ID, Channel: &proposed.channel, WidthMHz: &proposed.width, TxPowerDBm: power},
			OperatingBefore: operating.observation(),
		},
	}
	candidate.planEdits(saved)
	candidate.change.DFSCACRequired = candidate.change.Changed && cac
	if !candidate.change.Changed {
		if operating.channel != proposed.channel {
			return radioCandidate{}, wlanConflict(fmt.Sprintf("the requested channel %d is already saved, but the radio is operating on %d",
				proposed.channel, operating.channel))
		}
		if req.TxPowerDBm != nil && !d.radioPowerMatches(ctx, names, *req.TxPowerDBm) {
			return radioCandidate{}, wlanConflict("saved and actual OpenWrt radio transmit power differ")
		}
		if req.WidthMHz == nil || *req.WidthMHz == operating.width {
			candidate.change.Verification = radioMutationVerification
		}
	}
	return candidate, nil
}

// radioStationCount is advisory. The topology, regulatory and readback
// guards establish whether the write can be made and verified.
func (d *Device) radioStationCount(ctx context.Context, names []string) *int {
	var count int
	for _, name := range names {
		out, err := d.read(ctx, "radio mutation station count", "LC_ALL=C iw dev "+name+" station dump")
		if err != nil {
			return nil
		}
		var observed bool
		for line := range strings.SplitSeq(out, "\n") {
			if line == "" || observed && strings.HasPrefix(line, "\t") {
				continue
			}
			address, ok := strings.CutPrefix(line, "Station ")
			if !ok || macValue(firstField(address)) == "" {
				return nil
			}
			observed = true
			count++
		}
	}
	return &count
}

func radioMutationWidth(mode string) int {
	switch mode {
	case "HT20", "HE20":
		return 20
	case "HT40", "HT40+", "HT40-", "HE40":
		return 40
	case "HE80":
		return 80
	case "HE160":
		return 160
	default:
		return 0
	}
}

type radioOperating struct {
	channel, width, frequency, center int
}

func (o radioOperating) observation() *wireless.RadioOperating {
	return &wireless.RadioOperating{
		Channel: o.channel, FrequencyMHz: o.frequency, WidthMHz: o.width, CenterFrequencyMHz: o.center,
	}
}

func observedRadioOperation(state mutationRuntimeRadio, interfaces map[string]interfaceObservation, band string) (radioOperating, []string, string, bool) {
	var operating radioOperating
	if len(state.Interfaces) == 0 {
		return operating, nil, "", false
	}
	first := interfaces[state.Interfaces[0].IfName]
	if first.channel == nil || first.frequency == nil || *first.frequency <= 0 || first.width == nil ||
		radioMutationFrequency(band, *first.channel) != *first.frequency || !radioMutationWidthAllowed(band, *first.width) {
		return operating, nil, "", false
	}
	operating = radioOperating{channel: *first.channel, width: *first.width, frequency: *first.frequency}
	if operating.width > 20 {
		if first.center == nil {
			return operating, nil, "", false
		}
		operating.center = *first.center
		// A primary must be a 20 MHz slot within the observed contiguous block.
		offset := operating.frequency - (operating.center - operating.width/2 + 10)
		if offset < 0 || offset >= operating.width || offset%20 != 0 {
			return operating, nil, "", false
		}
	}
	names, phy, ok := radioMutationInterfaces(state, interfaces, operating)
	return operating, names, phy, ok
}

func radioOperation(settings radioMutationSettings) radioOperating {
	channel, _ := strconv.Atoi(settings.Channel)
	width := radioMutationWidth(settings.HTMode)
	frequency := radioMutationFrequency(settings.Band, channel)
	operating := radioOperating{channel: channel, width: width, frequency: frequency}
	if settings.Band == "2g" && width == 40 {
		// Stock netifd/hostapd honors explicit HT40+/-; otherwise it
		// uses the upper secondary below channel 7 and the lower above.
		operating.center = frequency + 10
		if settings.HTMode == "HT40-" || settings.HTMode != "HT40+" && channel >= 7 {
			operating.center = frequency - 10
		}
	} else if settings.Band == "5g" && width > 20 {
		if block := radio5GHzBlock(channel, width); len(block) != 0 {
			first, last := block[0], block[len(block)-1]
			operating.center = (radioMutationFrequency("5g", first) + radioMutationFrequency("5g", last)) / 2
		}
	}
	return operating
}

func radio5GHzBlock(channel, width int) []int {
	if width == 20 {
		return []int{channel}
	}
	// The stock 5 GHz channel grids use channel 36 in the lower bands
	// and channel 149 in the upper band. Every slot still needs live evidence.
	base := 36
	if channel >= 149 {
		base = 149
	}
	size := width / 20
	if size < 2 || channel < base || (channel-base)%4 != 0 {
		return nil
	}
	first := base + (channel-base)/(4*size)*(4*size)
	if width == 160 && first != 36 && first != 100 && first != 149 {
		// These are the 160 MHz centers implemented by stock hostapd.
		return nil
	}
	channels := make([]int, size)
	for i := range channels {
		channels[i] = first + 4*i
	}
	return channels
}

func radioOptionsAllow(options []wireless.Channel, settings radioMutationSettings, power *int) (dfs, cac bool, err error) {
	operating := radioOperation(settings)
	channels := []int{operating.channel}
	switch {
	case settings.Band == "5g":
		channels = radio5GHzBlock(operating.channel, operating.width)
	case operating.center != 0:
		secondary := operating.channel + (operating.center-operating.frequency)*2/5
		channels = append(channels, secondary)
	}
	reject := func(channel int, reason string) (bool, bool, error) {
		return false, false, wireless.Unsupported(fmt.Sprintf("channel %d: %s", channel, reason))
	}
	if len(channels) == 0 {
		return reject(operating.channel, "not in a supported block at the requested width")
	}
	for _, channel := range channels {
		frequency := radioMutationFrequency(settings.Band, channel)
		if frequency == 0 {
			return reject(channel, "outside the radio band")
		}
		var matches int
		for _, option := range options {
			if option.Number != channel {
				continue
			}
			switch {
			case option.FrequencyMHz != frequency || option.Disabled:
				return reject(channel, "not enabled by the driver")
			case option.NoIR:
				return reject(channel, "the effective regulatory domain does not allow initiating radiation")
			case option.DFSState == "unavailable":
				return reject(channel, "temporarily unavailable due to radar detection")
			case operating.width >= 80 && option.No80MHz || operating.width >= 160 && option.No160MHz:
				return reject(channel, "the driver does not allow the requested channel width")
			case power != nil && (option.MaxTxPowerDBm == nil || float64(*power) > *option.MaxTxPowerDBm):
				return reject(channel, "the requested power exceeds the driver limit or the limit is unknown")
			}
			if operating.width >= 40 {
				// A contiguous block is built from pairs of 20 MHz slots.
				extensionAbove := operating.center > frequency
				if settings.Band == "5g" {
					extensionAbove = (channel-channels[0])%8 == 0
				}
				if extensionAbove && option.NoHT40Plus || !extensionAbove && option.NoHT40Minus {
					return reject(channel, "the driver does not allow the required 40 MHz pairing")
				}
			}
			dfs = dfs || option.DFS
			cac = cac || option.DFS && option.DFSState != "available"
			matches++
		}
		if matches != 1 {
			return reject(channel, "the driver did not report one matching channel")
		}
	}
	return dfs, cac, nil
}

func radioMutationInterfaces(state mutationRuntimeRadio, interfaces map[string]interfaceObservation, operating radioOperating) ([]string, string, bool) {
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
			slices.Contains(names, name) || observed.channel == nil || *observed.channel != operating.channel ||
			observed.width == nil || *observed.width != operating.width ||
			observed.frequency == nil || *observed.frequency != operating.frequency ||
			operating.center != 0 && (observed.center == nil || *observed.center != operating.center) {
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
		{"channel", saved.Channel, c.desired.Channel, "Set the fixed radio channel"},
		{"htmode", saved.HTMode, c.desired.HTMode, "Set the radio channel width"},
		{"txpower", saved.TxPower, c.desired.TxPower, "Set the radio transmit power"},
	} {
		if field.old != field.value {
			c.edits = append(c.edits, radioMutationEdit{c.id, field.option, field.value})
			c.change.Steps = append(c.change.Steps, field.label)
		}
	}
	c.change.Changed = len(c.edits) != 0
	if c.change.Changed {
		c.change.Steps = append(c.change.Steps, "Commit wireless configuration and request a netifd reload")
	}
}

func (c radioCandidate) writeCommand() string {
	channel := strconv.Itoa(c.operating.channel)
	frequency := strconv.Itoa(c.operating.frequency)
	width := strconv.Itoa(c.operating.width)
	center := strconv.Itoa(c.operating.center)
	var script strings.Builder
	script.WriteString(radioSettingsGuard(c.config) + `
  status=$(
` + wlanMutationRuntimeCommand + `
  ) || return 1
  h=$(printf '%s' "$status" | sha256sum) || return 1
  [ "${h%% *}" = "` + c.runtimeDigest + `" ] || return 1
  live=$(LC_ALL=C iw dev 2>/dev/null) || return 1
  printf '%s\n' "$live" | awk -v phy='phy#` + strings.TrimPrefix(c.phy, "phy") + `' \
    -v names='` + strings.Join(c.names, " ") + `' -v channel='` + channel + `' -v freq='(` + frequency + `' -v width='` + width + `' -v center='` + center + `' '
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
          $6 != width || $7 !~ /^MHz,?$/ || ++channels[name] != 1 ||
          (center != 0 && ($8 != "center1:" || $9 != center))) invalid = 1
    }
    END {
      for (name in expected)
        if (!seen[name] || !modes[name] || !channels[name]) invalid = 1
      exit invalid
    }
  ' || return 1
  radio=$(LC_ALL=C iw phy ` + c.phy + ` info) || return 1
  rows=$(printf '%s\n' "$radio" | ` + mutationChannelRows(c.desired.Band) + `) || return 1
  h=$(printf '%s' "$rows" | sha256sum) || return 1
  [ "${h%% *}" = "` + fmt.Sprintf("%x", c.channelDigest) + `" ]
}
`)
	appendRadioSettingsCommit(&script, c.edits)
	return script.String()
}

func radioSettingsGuard(config radioMutationConfig) string {
	return transactionStart + `read_baseline() { ` + wlanBaselineCommand + `; }
guard() {
  ` + wlanPendingCheck + ` || return 1
  h=$(read_baseline) || return 1
  [ "$h" = "` + strings.Join(config.baseline[:], " ") + `" ] || return 1`
}

func appendRadioSettingsCommit(script *strings.Builder, edits []radioMutationEdit) {
	script.WriteString(`guard || { report stale; exit 0; }
ucode -e '
  import { cursor } from "uci";
  let c = cursor("/etc/config", "/var/lock/wifictl-wireless", "");
  if (!c.load("wireless")) exit(1);
`)
	// Section and option names come from the profile and fixed option list.
	// Values are validated country codes, canonical integers, or HT/HE modes.
	for _, edit := range edits {
		fmt.Fprintf(script, "  if (c.get(\"wireless\", %q) != \"wifi-device\" || !c.set(\"wireless\", %q, %q, %q)) exit(1);\n",
			edit.id, edit.id, edit.option, edit.value)
	}
	script.WriteString(`  if (!c.save("wireless")) exit(1);
' 2>/dev/null || exit 1
expected=$(uci -q -C "" -t "$lock" -X show wireless) || exit 1
guard || exit 1
uci -q -C "" -t "$lock" commit wireless || exit 1
persisted=$(uci -q -C "" -X show wireless) || exit 1
[ "$persisted" = "$expected" ] || exit 1
/sbin/wifi reload >/dev/null 2>&1 || finish reload_failed
finish committed`)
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
	verification := ""
	status, err := runner.RunTransaction(ctx, "radio mutation apply", candidate.config.baseline[2], candidate.writeCommand(), func(ctx context.Context, status string) {
		if status != "committed" && status != "reload_failed" {
			return
		}
		saved, err := d.readRadioMutationConfig(ctx)
		expected := maps.Clone(candidate.config.radios)
		expected[candidate.id] = candidate.desired
		change.SavedConfigurationVerified = err == nil && saved.baseline[1] == candidate.config.baseline[1] &&
			saved.baseline[2] == candidate.config.baseline[2] && reflect.DeepEqual(saved.radios, expected)
		if change.SavedConfigurationVerified && status == "committed" {
			verification, change.OperatingAfter = d.verifyRadioRuntime(ctx, candidate, req)
		}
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
		case "committed":
			if verification != "" {
				change.Applied = verification == radioMutationVerification
				change.Verification = verification
				change.DFSCACRequired = change.DFSCACRequired || verification == dfsCACPending
				return change, nil
			}
		}
	}
	change.Verification = "uncertain"
	if after := change.OperatingAfter; change.SavedConfigurationVerified && after != nil && after.Channel != *change.Proposed.Channel {
		return change, &wireless.Failure{Code: "apply_uncertain", Message: fmt.Sprintf(
			"OpenWrt saved channel %d, but the radio is operating on channel %d", *change.Proposed.Channel, after.Channel)}
	}
	return change, &wireless.Failure{Code: "apply_uncertain", Message: "OpenWrt radio apply was attempted; saved configuration or operating RF settings could not be verified"}
}

func (d *Device) verifyRadioRuntime(ctx context.Context, candidate radioCandidate, req wireless.RadioUpdate) (string, *wireless.RadioOperating) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	ticker := time.NewTicker(400 * time.Millisecond)
	defer ticker.Stop()
	operating := radioOperation(candidate.desired)
	var observed *wireless.RadioOperating
	for ctx.Err() == nil {
		runtime, _, err := d.readMutationRuntime(ctx)
		if err != nil {
			return "", observed
		}
		interfaces, err := d.interfaceInfo(ctx)
		if err != nil {
			return "", observed
		}
		live, names, phy, ok := observedRadioOperation(runtime[candidate.id], interfaces, candidate.desired.Band)
		matches := live == operating
		if !matches && candidate.desired.Band == "2g" && operating.width == 40 && req.WidthMHz == nil {
			fallback := operating
			fallback.width, fallback.center = 20, 0
			matches = live == fallback
		}
		if ok && phy == candidate.phy {
			observed = live.observation()
			if matches && reflect.DeepEqual(runtime, candidate.runtime) &&
				radioOtherInterfacesMatch(candidate.interfaces, interfaces, phy) &&
				(req.TxPowerDBm == nil || d.radioPowerMatches(ctx, names, *req.TxPowerDBm)) {
				return radioMutationVerification, observed
			}
		}
		if candidate.dfs && radioOtherInterfacesMatch(candidate.interfaces, interfaces, candidate.phy) &&
			d.radioCACIsPending(ctx, candidate, operating) {
			return dfsCACPending, observed
		}
		select {
		case <-ctx.Done():
			return "", observed
		case <-ticker.C:
		}
	}
	return "", observed
}

func radioOtherInterfacesMatch(before, after map[string]interfaceObservation, targetPHY string) bool {
	for name, observed := range before {
		if observed.phy != targetPHY && !reflect.DeepEqual(observed, after[name]) {
			return false
		}
	}
	for name, observed := range after {
		if observed.phy != targetPHY {
			if previous, ok := before[name]; !ok || previous.phy == targetPHY {
				return false
			}
		}
	}
	return true
}

func (d *Device) radioCACIsPending(ctx context.Context, candidate radioCandidate, operating radioOperating) bool {
	for _, name := range candidate.names {
		text, err := d.read(ctx, "radio radar check", `ucode -e '
import { connect } from "ubus";
let s = connect().call("hostapd.`+name+`", "get_status", {});
if (type(s) != "object") exit(1);
print(sprintf("%J", {phy: s.phy, status: s.status, channel: s.channel, freq: s.freq, active: s.dfs?.cac_active}));
'`)
		if err != nil {
			continue
		}
		var status struct {
			PHY, Status   string
			Channel, Freq int
			Active        bool
		}
		if json.Unmarshal([]byte(text), &status) == nil && status.PHY == candidate.phy && status.Status == "DFS" &&
			status.Active && status.Channel == operating.channel && status.Freq == operating.frequency {
			return true
		}
	}
	return false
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
