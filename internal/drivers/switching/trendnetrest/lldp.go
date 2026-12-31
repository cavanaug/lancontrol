package trendnetrest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const lldpPath = "/api/lldp"

type nativeLLDPIdentity struct {
	Chassis     string          `json:"chassisID"`
	Name        string          `json:"sysName"`
	Description string          `json:"sysDescption"`
	Supported   map[string]bool `json:"capaSupport"`
	Enabled     map[string]bool `json:"capaEnable"`
}

func lldpCapabilities(native map[string]bool) []string {
	var capabilities []string
	for _, bit := range []struct{ wire, name string }{
		{"other", "other"}, {"repeater", "repeater"}, {"bridge", "bridge"},
		{"wlanAccessPoint", "wlan-access-point"}, {"router", "router"}, {"telephone", "telephone"},
		{"docssisCableDevice", "docsis-cable-device"}, {"Station", "station"},
	} {
		if native[bit.wire] {
			capabilities = append(capabilities, bit.name)
		}
	}
	return capabilities
}

func lldpAddresses(raw string) []string {
	address, err := netip.ParseAddr(raw)
	if err != nil || address.IsUnspecified() {
		return nil
	}
	return []string{address.String()}
}

func (d *device) LLDPLocal(ctx context.Context) (switches.LLDPLocal, error) {
	var reply struct {
		Identity nativeLLDPIdentity `json:"lldpLocalInfo"`
	}
	if err := d.get(ctx, "/api/lldp/local", &reply); err != nil {
		return switches.LLDPLocal{}, err
	}
	row := reply.Identity
	if row.Chassis == "" {
		return switches.LLDPLocal{}, errors.New("TRENDnet local LLDP chassis ID is missing")
	}
	return switches.LLDPLocal{
		ChassisID: row.Chassis, SystemName: row.Name, SystemDescription: row.Description,
		SupportedCapabilities: lldpCapabilities(row.Supported), EnabledCapabilities: lldpCapabilities(row.Enabled),
	}, nil
}

type nativeLLDP struct {
	Enabled       *bool `json:"enable"`
	Interval      *int  `json:"transmitInterval"`
	Hold          *int  `json:"holdtime"`
	ReinitDelay   *int  `json:"reinitDelay"`
	TransmitDelay *int  `json:"transmitDelay"`
}

func (p profile) is3102Stock() bool {
	return p.firmware == "v1.00.16" && (p.model == "TEG-3102WS" || p.model == "TPE-3102WS")
}

func (d *device) LLDPConfig(ctx context.Context) (switches.LLDPConfig, error) {
	var reply struct {
		Config nativeLLDP `json:"lldpGlobalConfs"`
	}
	if err := d.get(ctx, lldpPath, &reply); err != nil {
		return switches.LLDPConfig{}, err
	}
	cfg := reply.Config
	if cfg.Enabled == nil || cfg.Interval == nil || cfg.Hold == nil || cfg.ReinitDelay == nil || cfg.TransmitDelay == nil {
		return switches.LLDPConfig{}, errors.New("TRENDnet LLDP configuration is incomplete")
	}
	state := switches.LLDPConfig{
		Enabled: *cfg.Enabled, AdvertisementIntervalSeconds: *cfg.Interval, HoldMultiplier: *cfg.Hold,
		ReinitDelaySeconds: *cfg.ReinitDelay, TransmitDelaySeconds: *cfg.TransmitDelay,
	}
	if !validLLDP(state) {
		return switches.LLDPConfig{}, errors.New("TRENDnet LLDP configuration has unexpected values")
	}
	return state, nil
}

func validLLDP(cfg switches.LLDPConfig) bool {
	interval, hold := cfg.AdvertisementIntervalSeconds, cfg.HoldMultiplier
	reinit, tx := cfg.ReinitDelaySeconds, cfg.TransmitDelaySeconds
	return interval >= 5 && interval <= 32767 && hold >= 2 && hold <= 10 &&
		reinit >= 1 && reinit <= 10 && tx >= 1 && tx <= 8191 && interval >= 4*tx
}

func validateLLDPUpdate(req switches.Mutation) error {
	if req.LLDP == nil || req.Action != "update" {
		return switches.ErrInvalidRequest
	}
	return req.LLDP.Validate()
}

func overlayLLDP(before switches.LLDPConfig, intent *switches.LLDPIntent) (switches.LLDPConfig, error) {
	if intent.Expected != nil && *intent.Expected != before {
		return switches.LLDPConfig{}, fmt.Errorf("%w: staged LLDP configuration changed; abort and restage", switches.ErrConflict)
	}
	after := intent.Overlay(before)
	if !validLLDP(after) {
		return switches.LLDPConfig{}, fmt.Errorf("%w: LLDP requires interval 5–32767 seconds, at least four times the transmit delay, and hold multiplier 2–10", switches.ErrInvalidRequest)
	}
	return after, nil
}

func lldpPayload(cfg switches.LLDPConfig) nativeLLDP {
	return nativeLLDP{
		Enabled: &cfg.Enabled, Interval: &cfg.AdvertisementIntervalSeconds, Hold: &cfg.HoldMultiplier,
		ReinitDelay: &cfg.ReinitDelaySeconds, TransmitDelay: &cfg.TransmitDelaySeconds,
	}
}

func (d *device) mutateLLDP(ctx context.Context, req switches.Mutation, apply bool) (switches.Result, error) {
	if !d.hasStockLayer2Reads() {
		return switches.Result{}, switches.ErrUnsupported
	}
	if err := validateLLDPUpdate(req); err != nil {
		return switches.Result{}, err
	}
	if apply {
		lock, err := lockApply(d.mac)
		if err != nil {
			return switches.Result{}, err
		}
		defer lock.Close()
		if err := d.checkWriteIdentity(ctx); err != nil {
			return switches.Result{}, err
		}
	}
	before, err := d.LLDPConfig(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	after, err := overlayLLDP(before, req.LLDP)
	if err != nil {
		return switches.Result{}, err
	}
	result := switches.Result{Changed: before != after, Before: before, After: after}
	if !apply || !result.Changed {
		return result, nil
	}
	body, err := json.Marshal(lldpPayload(after))
	if err != nil {
		return switches.Result{}, err
	}
	if err := ctx.Err(); err != nil {
		return switches.Result{}, err
	}
	d.mu.RLock()
	if d.token == "" {
		d.mu.RUnlock()
		return switches.Result{}, errors.New("TRENDnet session is closed")
	}
	sendErr := d.rest(ctx, http.MethodPatch, lldpPath, d.token, body, nil)
	d.mu.RUnlock()
	actual, readErr := d.LLDPConfig(ctx)
	if sendErr != nil || readErr != nil || actual != after {
		return switches.Result{}, fmt.Errorf("%w: could not verify TRENDnet LLDP configuration", switches.ErrApplyUncertain)
	}
	return result, nil
}
