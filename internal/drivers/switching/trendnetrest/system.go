package trendnetrest

import (
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"strconv"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const systemSettingsPath = "/api/system/settings"

type nativeSystemSettings struct {
	Name        *string `json:"deviceName"`
	Location    *string `json:"systemLocation"`
	Contact     *string `json:"systemContact"`
	Description string  `json:"systemDescription"`
}

func (d *device) hasStockSystemReads() bool {
	p := d.profile
	return d.writeUI && p.model == "TEG-3102WS" && p.hardware == "v1.0R" &&
		p.firmware == "v1.00.16" && p.protocol == "v3.01.347" &&
		p.portLayout == (portLayout{10, 2, 8})
}

func (d *device) readSystemSettings(ctx context.Context) (nativeSystemSettings, error) {
	var reply struct {
		Settings *nativeSystemSettings `json:"systemConfs"`
	}
	if err := d.get(ctx, systemSettingsPath, &reply); err != nil {
		return nativeSystemSettings{}, err
	}
	if reply.Settings == nil {
		return nativeSystemSettings{}, errors.New("TRENDnet did not report system settings")
	}
	return *reply.Settings, nil
}

func (s nativeSystemSettings) settings() switches.SystemSettings {
	return switches.SystemSettings{Name: s.Name, Location: s.Location, Contact: s.Contact}
}

func (d *device) SystemInfo(ctx context.Context) (switches.SystemInfo, error) {
	if !d.hasStockSystemReads() {
		return switches.SystemInfo{}, switches.ErrUnsupported
	}
	var reply struct {
		Status struct {
			nativeSystemInfo
			Name   *string `json:"deviceName"`
			Uptime *uint64 `json:"upTime"`
		} `json:"systemInfo"`
	}
	if err := d.get(ctx, systemStatusPath, &reply); err != nil {
		return switches.SystemInfo{}, err
	}
	status := reply.Status
	mac := status.deviceMAC()
	if !d.profile.matchesIdentity(status.nativeSystemInfo) || !d.profile.matchesProtocol(status.nativeSystemInfo) ||
		(d.mac != "" && mac != d.mac) {
		return switches.SystemInfo{}, fmt.Errorf("%w: TRENDnet device identity changed", switches.ErrConflict)
	}
	nativeSettings, err := d.readSystemSettings(ctx)
	if err != nil {
		return switches.SystemInfo{}, err
	}
	settings := nativeSettings.settings()
	if settings.Name == nil {
		settings.Name = status.Name
	}
	info := switches.SystemInfo{
		ProductName: status.Model, BaseMAC: mac, SerialNumber: status.Serial,
		ProtocolVersion: d.profile.protocol, UptimeSeconds: status.Uptime,
		Description: nativeSettings.Description,
	}
	if settings.Fields() != 0 {
		info.Settings = &settings
	}
	if err := d.readSystemUtilization(ctx, &info); err != nil {
		return switches.SystemInfo{}, err
	}
	return info, nil
}

func (d *device) readSystemUtilization(ctx context.Context, info *switches.SystemInfo) error {
	var reply struct {
		Utilization *struct {
			CPU struct {
				Idle *string `json:"idle"`
			} `json:"cpuUtil"`
			Memory struct {
				Total *uint64 `json:"total"`
				Free  *uint64 `json:"free"`
			} `json:"memUtil"`
		} `json:"systemUtilization"`
	}
	if err := d.get(ctx, "/api/system/utilization", &reply); err != nil {
		return err
	}
	if reply.Utilization == nil {
		return errors.New("TRENDnet did not report system utilization")
	}
	if idle := reply.Utilization.CPU.Idle; idle != nil {
		pct, err := strconv.ParseFloat(*idle, 64)
		if err != nil || math.IsNaN(pct) || pct < 0 || pct > 100 {
			return errors.New("TRENDnet returned invalid CPU idle utilization")
		}
		used := 100 - pct
		info.CPUUtilizationPercent = &used
	}
	const mib = 1 << 20
	total, free := reply.Utilization.Memory.Total, reply.Utilization.Memory.Free
	if (total != nil && *total > math.MaxUint64/mib) || (free != nil && *free > math.MaxUint64/mib) ||
		(total != nil && free != nil && *free > *total) {
		return errors.New("TRENDnet returned invalid memory utilization")
	}
	if total != nil {
		bytes := *total * mib
		info.TotalMemoryBytes = &bytes
	}
	if free != nil {
		bytes := *free * mib
		info.FreeMemoryBytes = &bytes
	}
	return nil
}

const systemSettingsFields = switches.SystemName | switches.SystemLocation | switches.SystemContact

func (d *device) WritableSystemSettings() switches.SystemSetting {
	if d.systemSettingsWrite {
		return systemSettingsFields
	}
	if d.systemContactWrite {
		return switches.SystemContact
	}
	return 0
}

var systemNamePattern = regexp.MustCompile(`^[A-Za-z0-9-]{1,255}$`)
var systemTextPattern = regexp.MustCompile(`^[A-Za-z0-9 _-]{0,255}$`)

func (d *device) MutateSystemSettings(ctx context.Context, intent switches.SystemSettingsIntent, apply bool) (switches.Result, error) {
	allowed := d.WritableSystemSettings()
	if webmgmt.VerifiedOnly(ctx) {
		allowed &= switches.SystemContact
	}
	if allowed == 0 {
		return switches.Result{}, switches.ErrUnsupported
	}
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	if intent.Fields()&^allowed != 0 {
		return switches.Result{}, switches.ErrUnsupported
	}
	if apply {
		lock, err := lockApply(d.mac)
		if err != nil {
			return switches.Result{}, err
		}
		defer lock.Close()
	}
	if err := d.checkWriteIdentity(ctx); err != nil {
		return switches.Result{}, err
	}
	native, err := d.readSystemSettings(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	before := native.settings()
	if before.Fields() != systemSettingsFields {
		return switches.Result{}, errors.New("TRENDnet did not report all writable system settings")
	}
	if intent.Expected != nil && !reflect.DeepEqual(before, *intent.Expected) {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet system settings changed", switches.ErrConflict)
	}
	after := intent.SystemSettings.Overlay(before)
	patch := make(map[string]string)
	for _, field := range []struct {
		key, label string
		proposed   *string
		current    *string
		pattern    *regexp.Regexp
	}{
		{"deviceName", "name", intent.Name, before.Name, systemNamePattern},
		{"systemLocation", "location", intent.Location, before.Location, systemTextPattern},
		{"systemContact", "contact", intent.Contact, before.Contact, systemTextPattern},
	} {
		if field.proposed == nil {
			continue
		}
		if !field.pattern.MatchString(*field.proposed) {
			msg := fmt.Sprintf("TRENDnet system %s must be 0-255 characters using only letters, digits, spaces, underscores, or hyphens.", field.label)
			if field.label == "name" {
				msg = "TRENDnet system name must be 1-255 characters using only letters, digits, or hyphens."
			}
			return switches.Result{}, &switches.InvalidRequestError{
				Reason:  switches.InvalidSystemSettings,
				Message: msg,
			}
		}
		if *field.proposed == *field.current {
			continue
		}
		if !field.pattern.MatchString(*field.current) {
			return switches.Result{}, fmt.Errorf("%w: current TRENDnet system %s cannot be restored through the stock UI", switches.ErrConflict, field.label)
		}
		patch[field.key] = *field.proposed
	}
	result := switches.Result{Changed: len(patch) != 0, Before: before, After: after}
	if !apply || !result.Changed {
		return result, nil
	}
	if err := d.patchConfig(ctx, systemSettingsPath, patch); err != nil {
		return switches.Result{}, err
	}
	if err := d.checkWriteIdentity(ctx); err != nil {
		return switches.Result{}, fmt.Errorf("%w: could not recheck TRENDnet identity after changing system settings: %v", switches.ErrApplyUncertain, err)
	}
	actual, err := d.readSystemSettings(ctx)
	if err != nil {
		return switches.Result{}, fmt.Errorf("%w: could not read back TRENDnet system settings: %v", switches.ErrApplyUncertain, err)
	}
	if actual.Description != native.Description || !reflect.DeepEqual(actual.settings(), after) {
		return switches.Result{}, fmt.Errorf("%w: running TRENDnet system settings do not match the requested change", switches.ErrApplyUncertain)
	}
	return result, nil
}
