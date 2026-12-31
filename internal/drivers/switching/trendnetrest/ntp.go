package trendnetrest

import (
	"context"
	"errors"
	"fmt"
	"reflect"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const ntpTimePath = "/api/system/settings/time"

func (d *device) hasStockNTP() bool {
	p := d.profile
	return d.writeUI && (p.is3102Stock() || p.is3524Stock() || p.is7124Stock())
}

func (d *device) canWriteNTP(ctx context.Context) bool {
	// Hardware evidence is for TEG-3102WS, not the equivalent PoE UI.
	verified := d.profile.model == "TEG-3102WS" && d.stockTopology()
	return d.mac != "" && (verified || d.layer2DraftWrites && !webmgmt.VerifiedOnly(ctx))
}

type nativeNTPTime struct {
	Enabled       *bool  `json:"sntpEnable"`
	Primary       string `json:"sntpServer"`
	PrimaryPort   int    `json:"sntpPort"`
	Secondary     string `json:"sntpServer2"`
	SecondaryPort int    `json:"sntpPort2"`
	Timezone      string `json:"sntpTimeZone"`
	TimezoneState *int   `json:"timezone_state"`
	TimezoneIndex *int   `json:"timezone_idx"`
	Daylight      *bool  `json:"daylightSavingEnable"`
	DaylightStart string `json:"daylightSavingStartTime,omitempty"`
	DaylightEnd   string `json:"daylightSavingEndTime,omitempty"`
}

func (d *device) readNTPTime(ctx context.Context) (nativeNTPTime, error) {
	var reply struct {
		Time nativeNTPTime `json:"timeConfs"`
	}
	err := d.get(ctx, ntpTimePath, &reply)
	return reply.Time, err
}

func (d *device) NTP(ctx context.Context) (switches.NTPConfig, error) {
	if !d.hasStockNTP() {
		return switches.NTPConfig{}, switches.ErrUnsupported
	}
	state, err := d.readNTPTime(ctx)
	if err != nil {
		return switches.NTPConfig{}, err
	}
	return state.public()
}

func (state nativeNTPTime) public() (switches.NTPConfig, error) {
	if state.Enabled == nil {
		return switches.NTPConfig{}, errors.New("missing TRENDnet SNTP mode")
	}
	config := switches.NTPConfig{Mode: "local", Servers: []switches.NTPServer{}}
	if *state.Enabled {
		config.Mode = "unicast"
	}
	for _, row := range []switches.NTPServer{
		{Host: state.Primary, Role: "primary", Port: state.PrimaryPort},
		{Host: state.Secondary, Role: "secondary", Port: state.SecondaryPort},
	} {
		if row.Port < 0 || row.Port > 65535 {
			return switches.NTPConfig{}, errors.New("invalid TRENDnet SNTP port")
		}
		if row.Host == "" {
			continue
		}
		if switches.NTPHostKey(row.Host) == "" {
			return switches.NTPConfig{}, errors.New("invalid TRENDnet SNTP peer")
		}
		row.Port = effectiveNTPPort(row.Port)
		config.Servers = append(config.Servers, row)
	}
	if len(config.Servers) == 2 && switches.NTPHostKey(config.Servers[0].Host) == switches.NTPHostKey(config.Servers[1].Host) {
		return switches.NTPConfig{}, errors.New("duplicate TRENDnet SNTP peers")
	}
	return config, nil
}

func effectiveNTPPort(port int) int {
	if port == 0 {
		return 123 // The stock form substitutes the standard port.
	}
	return port
}

func (state nativeNTPTime) plan(intent switches.NTPIntent, addressOnly bool) (switches.Result, nativeNTPTime, error) {
	before, err := state.public()
	if err != nil {
		return switches.Result{}, nativeNTPTime{}, err
	}
	if intent.Mode != "" {
		return state.planActivation(intent, before, addressOnly)
	}
	role, port := "secondary", state.SecondaryPort
	if state.Primary == "" {
		role, port = "primary", state.PrimaryPort
	}
	if !addressOnly {
		port = 123
	}
	if server := intent.Add; server != nil && (server.Priority != 0 || server.Version != 0 || addressOnly && server.Port != 0) {
		return switches.Result{}, nativeNTPTime{}, switches.ErrUnsupported
	}
	result, err := intent.Plan(before, switches.NTPServer{Role: role, Port: effectiveNTPPort(port)}, 2)
	if err != nil || !result.Changed {
		return result, state, err
	}
	if before.Mode != "unicast" {
		return switches.Result{}, state, switches.NTPClockMode("This TRENDnet form requires active SNTP for peer edits. To start from Local Time, explicitly request mode unicast with the initial peers.")
	}
	after := result.After.(switches.NTPConfig)
	if err := state.checkWritableTime(); err != nil {
		return switches.Result{}, state, err
	}
	next, err := state.withPeers(after.Servers, addressOnly)
	return result, next, err
}

func (state nativeNTPTime) checkWritableTime() error {
	if state.Daylight == nil || state.Timezone == "" || state.TimezoneState == nil || state.TimezoneIndex == nil ||
		*state.TimezoneState < 0 || *state.TimezoneState > 2 ||
		*state.Daylight && (state.DaylightStart == "" || state.DaylightEnd == "") {
		return switches.NTPPrerequisite("The TRENDnet System Time form did not report complete timezone and daylight-saving settings.")
	}
	return nil
}

func (state nativeNTPTime) withPeers(peers []switches.NTPServer, addressOnly bool) (nativeNTPTime, error) {
	if len(peers) == 0 || peers[0].Role != "primary" {
		return state, switches.NTPPrimaryRequired()
	}
	if len(peers) == 2 && peers[1].Role != "secondary" {
		return state, switches.NTPPrerequisite("The primary slot is occupied. Use the secondary slot or change the primary in the native UI.")
	}
	next := state
	next.Primary = peers[0].Host
	if state.Primary == "" && !addressOnly {
		next.PrimaryPort = peers[0].Port
	}
	next.Secondary = ""
	if len(peers) == 2 {
		next.Secondary = peers[1].Host
		if !addressOnly {
			next.SecondaryPort = peers[1].Port
		}
	}
	return next, nil
}

func (state nativeNTPTime) planActivation(intent switches.NTPIntent, before switches.NTPConfig, addressOnly bool) (switches.Result, nativeNTPTime, error) {
	peers := before
	// Reuse the peer planner in the intended mode. This is entirely local;
	// the resulting mode, peer slots and unchanged time settings are sent together.
	peers.Mode = "unicast"
	next := state
	next.Enabled = new(true)
	for index, server := range intent.Servers {
		if server.Role == "" {
			server.Role = "primary"
			if index == 1 {
				server.Role = "secondary"
			}
		}
		result, planned, err := next.plan(switches.NTPIntent{Add: &server}, addressOnly)
		if err != nil {
			return switches.Result{}, state, err
		}
		peers = result.After.(switches.NTPConfig)
		next = planned
	}
	result, err := intent.PlanActivation(before, len(peers.Servers) != 0 && peers.Servers[0].Role == "primary")
	if err != nil {
		return switches.Result{}, state, err
	}
	if len(intent.Servers) != 0 {
		result.After = peers
		result.Changed = !before.SameConfiguration(peers)
	}
	if result.Changed {
		if err := state.checkWritableTime(); err != nil {
			return switches.Result{}, state, err
		}
	}
	return result, next, nil
}

func (state nativeNTPTime) payload(addressOnly bool) map[string]any {
	payload := map[string]any{
		"sntpEnable": *state.Enabled, "sntpServer": state.Primary, "sntpServer2": state.Secondary,
		"sntpTimeZone": state.Timezone, "timezone_state": *state.TimezoneState, "timezone_idx": *state.TimezoneIndex,
	}
	if !addressOnly {
		payload["sntpPort"], payload["sntpPort2"] = effectiveNTPPort(state.PrimaryPort), effectiveNTPPort(state.SecondaryPort)
		payload["daylightSavingEnable"] = *state.Daylight
		if *state.Daylight {
			payload["daylightSavingStartTime"], payload["daylightSavingEndTime"] = state.DaylightStart, state.DaylightEnd
		}
	}
	return payload
}

func (d *device) MutateNTP(ctx context.Context, intent switches.NTPIntent, apply bool) (switches.Result, error) {
	if !d.hasStockNTP() || !d.canWriteNTP(ctx) {
		return switches.Result{}, switches.NTPUnqualified()
	}
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	if apply {
		lock, err := lockApply(d.mac)
		if err != nil {
			return switches.Result{}, err
		}
		defer lock.Close()
		if err := d.checkWriteIdentityWithSerial(ctx, ""); err != nil {
			return switches.Result{}, err
		}
	}
	before, err := d.readNTPTime(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	addressOnly := d.profile.is7124Stock()
	result, desired, err := before.plan(intent, addressOnly)
	if err != nil || !result.Changed || !apply {
		return result, err
	}
	if err := d.patchConfig(ctx, ntpTimePath, desired.payload(addressOnly)); err != nil {
		return switches.Result{}, err
	}
	actual, readErr := d.readNTPTime(ctx)
	config, decodeErr := actual.public()
	if readErr != nil || decodeErr != nil || !config.SameConfiguration(result.After.(switches.NTPConfig)) ||
		!sameNTPTimeSettings(actual, desired) {
		return switches.Result{}, fmt.Errorf("%w: could not verify TRENDnet SNTP changes and preserved time settings", switches.ErrApplyUncertain)
	}
	return result, nil
}

func sameNTPTimeSettings(actual, desired nativeNTPTime) bool {
	return actual.Timezone == desired.Timezone && reflect.DeepEqual(actual.TimezoneState, desired.TimezoneState) &&
		reflect.DeepEqual(actual.TimezoneIndex, desired.TimezoneIndex) && reflect.DeepEqual(actual.Daylight, desired.Daylight) &&
		actual.DaylightStart == desired.DaylightStart && actual.DaylightEnd == desired.DaylightEnd
}
