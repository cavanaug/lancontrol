// Package omada normalizes standalone Omada emulator snapshots.
package omada

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/cavanaug/lancontrol/internal/wireless"
)

const (
	deviceSample = "status.device.json"
	wlanSample   = "status.wireless.ssid.json"
	radioSample  = "status.wireless.radio.json"
	maxSample    = 1 << 20
	eap773Build  = "1.0.0 Build 20251203 Rel. 57193(5553)"
)

type replay struct {
	device wireless.Device
	wlans  []wireless.WLANState
}

type radioReplay struct {
	*replay
	radio wireless.Radio
}

// OpenReplay loads only local samples from the EAP773 v2 standalone emulator
// profile. A radio-status sample is optional.
func OpenReplay(dir string) (wireless.Backend, error) {
	var identity struct {
		Model    string `json:"deviceModel"`
		Hardware string `json:"hardwareVersion"`
		Firmware string `json:"firmwareVersion"`
	}
	if _, err := readSample(dir, deviceSample, &identity, false); err != nil {
		return nil, err
	}
	if identity.Model != "EAP773" || identity.Hardware != "2.0" || identity.Firmware != eap773Build {
		return nil, wireless.Unsupported("the Omada replay requires the EAP773 v2 emulator build")
	}
	r := &replay{device: wireless.Device{
		Vendor: "TP-Link", Model: identity.Model, Board: identity.Hardware, Firmware: identity.Firmware,
	}}
	var native []nativeWLAN
	if _, err := readSample(dir, wlanSample, &native, false); err != nil {
		return nil, err
	}
	wlans, err := replayWLANs(native)
	if err != nil {
		return nil, err
	}
	r.wlans = wlans
	var status nativeRadio
	present, err := readSample(dir, radioSample, &status, true)
	if err != nil {
		return nil, err
	}
	if !present {
		return r, nil
	}
	radio, err := status.observation()
	if err != nil {
		return nil, err
	}
	return &radioReplay{replay: r, radio: radio}, nil
}

func (r *replay) Close() {}

func (r *replay) Device(context.Context) (wireless.Device, error) { return r.device, nil }

func (*replay) Capabilities(context.Context) (wireless.Capabilities, error) {
	return wireless.Capabilities{
		Bands: []wireless.Band{wireless.Band2GHz, wireless.Band5GHz, wireless.Band6GHz}, WLANs: true,
	}, nil
}

// The replay is already a single immutable in-memory snapshot: opening the
// fixture decodes it once, and neither reads nor Close reload its files.
func (r *replay) WLANs(ctx context.Context) ([]wireless.WLANState, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	rows := slices.Clone(r.wlans)
	for i := range rows {
		row := &rows[i]
		row.Bands = slices.Clone(row.Bands)
		row.VLAN = clonePointer(row.VLAN)
		row.Instances = slices.Clone(row.Instances)
		for j := range row.Instances {
			instance := &row.Instances[j]
			instance.Networks = slices.Clone(instance.Networks)
			instance.VLAN = clonePointer(instance.VLAN)
		}
	}
	return rows, nil
}

func clonePointer[T any](p *T) *T {
	if p == nil {
		return nil
	}
	return new(*p)
}

func (r *radioReplay) Capabilities(ctx context.Context) (wireless.Capabilities, error) {
	caps, err := r.replay.Capabilities(ctx)
	caps.Radios = true
	caps.RadioCapabilities = map[string]wireless.RadioCapability{r.radio.ID: {}}
	return caps, err
}

func (r *radioReplay) Radios(ctx context.Context) ([]wireless.Radio, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	radio := r.radio
	radio.Enabled = clonePointer(radio.Enabled)
	radio.Channel = clonePointer(radio.Channel)
	radio.FrequencyMHz = clonePointer(radio.FrequencyMHz)
	radio.WidthMHz = clonePointer(radio.WidthMHz)
	radio.TxPowerDBm = clonePointer(radio.TxPowerDBm)
	return []wireless.Radio{radio}, nil
}

func readSample(dir, name string, dst any, optional bool) (bool, error) {
	failure := wireless.OperationFailed("missing or invalid Omada replay sample: " + name)
	path := filepath.Join(dir, name)
	info, err := os.Stat(path)
	if optional && errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxSample {
		return false, failure
	}
	f, err := os.Open(path)
	if err != nil {
		return false, failure
	}
	defer f.Close()
	body, err := io.ReadAll(io.LimitReader(f, maxSample+1))
	if err != nil || len(body) > maxSample || !utf8.Valid(body) {
		return false, failure
	}
	var envelope struct {
		Error   int             `json:"error"`
		Success bool            `json:"success"`
		Timeout json.RawMessage `json:"timeout"`
		Data    json.RawMessage `json:"data"`
	}
	if json.Unmarshal(body, &envelope) != nil || !uniqueMembers(json.NewDecoder(bytes.NewReader(body)), 0) ||
		envelope.Error != 0 || !envelope.Success || (string(envelope.Timeout) != "false" && string(envelope.Timeout) != `"false"`) ||
		len(envelope.Data) == 0 || bytes.Equal(envelope.Data, []byte("null")) || json.Unmarshal(envelope.Data, dst) != nil {
		return false, failure
	}
	return true, nil
}

func uniqueMembers(decoder *json.Decoder, depth int) bool {
	token, err := decoder.Token()
	if err != nil || depth > 32 {
		return false
	}
	container, ok := token.(json.Delim)
	if !ok {
		return true
	}
	keys := make(map[string]bool)
	for decoder.More() {
		if container == '{' {
			token, err := decoder.Token()
			key, ok := token.(string)
			key = strings.ToLower(key)
			if err != nil || !ok || keys[key] {
				return false
			}
			keys[key] = true
		}
		if !uniqueMembers(decoder, depth+1) {
			return false
		}
	}
	_, err = decoder.Token()
	return err == nil
}

type nativeWLAN struct {
	SSID     string `json:"SSID"`
	Radio    *int   `json:"Radio"`
	Security *int   `json:"security"`
	VLAN     *int   `json:"vlan"`
}

func replayWLANs(native []nativeWLAN) ([]wireless.WLANState, error) {
	bands := map[int]wireless.Band{0: wireless.Band2GHz, 1: wireless.Band5GHz, 3: wireless.Band6GHz}
	groups := make(map[string]*wireless.WLANState)
	for _, row := range native {
		if row.SSID == "" || len(row.SSID) > 32 || row.Radio == nil || bands[*row.Radio] == "" ||
			row.VLAN != nil && (*row.VLAN < 0 || *row.VLAN > 4094) {
			return nil, wireless.OperationFailed("invalid WLAN row in the Omada replay")
		}
		band := bands[*row.Radio]
		instance := wireless.Instance{RadioID: strconv.Itoa(*row.Radio), Band: band, Networks: []string{}}
		// The status table uses zero when no tagged VLAN is displayed.
		if row.VLAN != nil && *row.VLAN != 0 {
			instance.VLAN = row.VLAN
		}
		nativeSecurity, security := "", wireless.Security("")
		if row.Security != nil {
			nativeSecurity, security = securityObservation(*row.Security)
		}
		instance.NativeSecurity, instance.Security = nativeSecurity, security
		wlan := groups[row.SSID]
		if wlan == nil {
			wlan = &wireless.WLANState{SSID: row.SSID, VLAN: instance.VLAN, NativeSecurity: nativeSecurity, Security: security}
			groups[row.SSID] = wlan
		}
		if !reflect.DeepEqual(wlan.VLAN, instance.VLAN) {
			wlan.Inconsistent, wlan.VLAN = true, nil
		}
		if wlan.NativeSecurity != nativeSecurity {
			wlan.Inconsistent, wlan.NativeSecurity, wlan.Security = true, "", ""
		}
		if slices.Contains(wlan.Bands, band) {
			wlan.Inconsistent = true
		} else {
			wlan.Bands = append(wlan.Bands, band)
		}
		wlan.Instances = append(wlan.Instances, instance)
	}
	wlans := make([]wireless.WLANState, 0, len(groups))
	for _, wlan := range groups {
		slices.Sort(wlan.Bands)
		slices.SortStableFunc(wlan.Instances, func(a, b wireless.Instance) int { return strings.Compare(a.RadioID, b.RadioID) })
		wlans = append(wlans, *wlan)
	}
	slices.SortFunc(wlans, func(a, b wireless.WLANState) int { return strings.Compare(a.SSID, b.SSID) })
	return wlans, nil
}

func securityObservation(code int) (string, wireless.Security) {
	// These labels are from this emulator build's Status > Wireless table.
	// Display labels for PPSK do not establish standalone PPSK support.
	switch code {
	case 0:
		return "None", ""
	case 1:
		return "WEP", ""
	case 2:
		return "WPA-Enterprise", ""
	case 3:
		return "WPA-Personal", ""
	case 4:
		return "PPSK without RADIUS", ""
	case 5:
		return "PPSK with RADIUS", ""
	case 6:
		return "Enhanced Open", ""
	case 7:
		return "WPA3-Personal", wireless.WPA3
	case 8:
		return "WPA3-Enterprise", ""
	case 9:
		return "OWE", ""
	default:
		return strconv.Itoa(code), ""
	}
}

type nativeRadio struct {
	ID      *int   `json:"radioID"`
	Enable  string `json:"enable"`
	Channel string `json:"channel"`
	Power   string `json:"power"`
	Width   string `json:"chanWidth"`
	Region  *int   `json:"region"`
}

var channelStatus = regexp.MustCompile(`^([0-9]+)\s*/\s*([0-9]+)MHz$`)

func (n nativeRadio) observation() (wireless.Radio, error) {
	radio := wireless.Radio{ID: "0", Band: wireless.Band2GHz, NativeWidth: n.Width}
	switch n.Enable {
	case "Enable":
		radio.Enabled = new(true)
	case "Disable":
		radio.Enabled = new(false)
	}
	match := channelStatus.FindStringSubmatch(n.Channel)
	if match == nil {
		return wireless.Radio{}, wireless.OperationFailed("missing or invalid channel in the Omada radio replay")
	}
	channel, _ := strconv.Atoi(match[1])
	frequency, _ := strconv.Atoi(match[2])
	if n.ID != nil && *n.ID != 0 ||
		!(channel >= 1 && channel <= 13 && frequency == 2407+5*channel || channel == 14 && frequency == 2484) {
		return wireless.Radio{}, wireless.OperationFailed("the Omada radio sample is not from the qualified 2.4 GHz radio")
	}
	radio.Channel, radio.FrequencyMHz = &channel, &frequency
	if n.Region != nil && *n.Region == 841 {
		// c841 is the United States in this emulator's region dictionary.
		radio.Country = "US"
	}
	switch n.Width {
	case "20MHz":
		radio.WidthMHz = new(20)
	case "40MHz":
		radio.WidthMHz = new(40)
	}
	if text, ok := strings.CutSuffix(n.Power, "dBm"); ok {
		if power, err := strconv.Atoi(strings.TrimSpace(text)); err == nil {
			radio.TxPowerDBm = &power
		}
	}
	return radio, nil
}
