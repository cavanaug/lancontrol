package trendnetrpc

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"reflect"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

type nativeSystemMetadata struct {
	nativeIdentity
	Name     *string `json:"sysInfoSysName"`
	Location *string `json:"sysInfoSysLocation"`
	Contact  *string `json:"sysInfoSysContact"`
}

func (s *session) systemMetadata(ctx context.Context) (nativeSystemMetadata, error) {
	var data nativeSystemMetadata
	if !s.hasMultiGigLayer2() {
		return data, ErrUnsupportedProfile
	}
	if err := s.get(ctx, "sysSystemInfo", &data); err != nil {
		return data, err
	}
	if _, err := s.qualifyIdentity(ctx, data.nativeIdentity); err != nil || !s.hasMultiGigLayer2() {
		return data, fmt.Errorf("%w: TRENDnet system identity changed", ErrConflict)
	}
	return data, nil
}

func (d nativeSystemMetadata) settings() switches.SystemSettings {
	return switches.SystemSettings{Name: d.Name, Location: d.Location, Contact: d.Contact}
}

func (s *session) systemBaseMAC(ctx context.Context) (string, error) {
	var ctrl struct {
		MAC string `json:"systemSwitchBaseMacAddress"`
	}
	if err := s.get(ctx, "sysSystemCtrl", &ctrl); err != nil {
		return "", err
	}
	return decodeBaseMAC(ctrl.MAC)
}

func decodeBaseMAC(text string) (string, error) {
	if text == "" {
		return "", nil
	}
	mac, err := net.ParseMAC(text)
	if err != nil || len(mac) != 6 || mac[0]&1 != 0 || mac.String() == "00:00:00:00:00:00" {
		return "", errors.New("TRENDnet reported an invalid base MAC address")
	}
	return mac.String(), nil
}

func (c *Client) SystemInfo(ctx context.Context) (switches.SystemInfo, error) {
	return readQualified(ctx, c, func(s *session) (switches.SystemInfo, error) {
		native, err := s.systemMetadata(ctx)
		if err != nil {
			return switches.SystemInfo{}, err
		}
		ctrl, err := (readSource{c, s}).systemControl(ctx)
		if err != nil {
			return switches.SystemInfo{}, err
		}
		if ctrl.macErr != nil {
			return switches.SystemInfo{}, ctrl.macErr
		}
		info := switches.SystemInfo{ProductName: s.profile.model, Description: native.Description, ObjectID: native.ObjectID, BaseMAC: ctrl.mac}
		settings := native.settings()
		if settings.Fields() != 0 {
			info.Settings = &settings
		}
		return info, nil
	})
}

const (
	systemSettingsFields = switches.SystemName | switches.SystemLocation | switches.SystemContact
	systemSettingsChunk  = `"chunk-2d0e53b6":"d26d2f84"`
	systemSettingsAsset  = "/static/js/chunk-2d0e53b6.d26d2f84.js"
	systemSettingsDigest = "56793f4d84a0937a6cdeda086d769ebb832d5526aec1ac64866421ddf34a6d0f"
)

func (s *session) checkSystemSettingsUI(ctx context.Context, page []byte) error {
	if !s.hasMultiGigLayer2() || !bytes.Contains(page, []byte(systemSettingsChunk)) {
		return ErrUnsupportedProfile
	}
	asset, err := s.client.request(ctx, "Check system writes", systemSettingsAsset, "", "")
	if err != nil {
		return err
	}
	if fmt.Sprintf("%x", sha256.Sum256(asset)) != systemSettingsDigest {
		return fmt.Errorf("%w: unqualified TRENDnet system settings UI", ErrUnsupportedProfile)
	}
	return nil
}

func (c *Client) WritableSystemSettings() switches.SystemSetting {
	if c.systemSettingsMAC == "" {
		return 0
	}
	if c.verifiedOnly {
		return switches.SystemContact
	}
	return systemSettingsFields
}

func (c *Client) MutateSystemSettings(ctx context.Context, intent switches.SystemSettingsIntent, apply bool) (switches.Result, error) {
	allowed := c.WritableSystemSettings()
	if webmgmt.VerifiedOnly(ctx) {
		allowed &= switches.SystemContact
	}
	if allowed == 0 {
		return switches.Result{}, ErrUnsupportedProfile
	}
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	if intent.Fields()&^allowed != 0 {
		return switches.Result{}, ErrUnsupportedProfile
	}
	if !validSystemSettings(intent.SystemSettings) {
		return switches.Result{}, &switches.InvalidRequestError{
			Reason:  switches.InvalidSystemSettings,
			Message: "TRENDnet system name, location, and contact allow 15, 30, and 30 printable ASCII characters.",
		}
	}
	var result switches.Result
	err := c.withWriteSession(ctx, apply, func(s *session) error {
		page, err := s.webUIPage(ctx)
		if err != nil {
			return err
		}
		if err := s.checkSystemSettingsUI(ctx, page); err != nil {
			return err
		}
		result, err = s.mutateSystemSettings(ctx, intent, apply)
		return err
	})
	return result, err
}

func validSystemSettings(settings switches.SystemSettings) bool {
	return (settings.Name == nil || printable(*settings.Name, 0, 15)) &&
		(settings.Location == nil || printable(*settings.Location, 0, 30)) &&
		(settings.Contact == nil || printable(*settings.Contact, 0, 30))
}

func (s *session) readWritableSystemSettings(ctx context.Context) (switches.SystemSettings, error) {
	data, err := s.systemMetadata(ctx)
	if err != nil {
		return switches.SystemSettings{}, err
	}
	mac, err := s.systemBaseMAC(ctx)
	if err != nil {
		return switches.SystemSettings{}, err
	}
	settings := data.settings()
	if mac == "" || mac != s.client.systemSettingsMAC || settings.Fields() != systemSettingsFields {
		return switches.SystemSettings{}, fmt.Errorf("%w: could not verify TRENDnet base MAC and system settings", ErrConflict)
	}
	return settings, nil
}

func (s *session) mutateSystemSettings(ctx context.Context, intent switches.SystemSettingsIntent, apply bool) (switches.Result, error) {
	before, err := s.readWritableSystemSettings(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if intent.Expected != nil && !reflect.DeepEqual(before, *intent.Expected) {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet system settings changed", ErrConflict)
	}
	after := intent.SystemSettings.Overlay(before)
	result := switches.Result{Before: before, After: after, Changed: !reflect.DeepEqual(before, after)}
	if !result.Changed {
		return result, nil
	}
	// The stock setter submits all three fields. Keep the original values
	// writable so the same operation can restore every change.
	if !validSystemSettings(before) {
		return switches.Result{}, fmt.Errorf("%w: current TRENDnet system settings cannot be restored", ErrConflict)
	}
	if !apply {
		return result, nil
	}
	if err := ctx.Err(); err != nil {
		return switches.Result{}, err
	}
	fields := map[string]string{
		"Template": "sysSystemInfo", "sysInfoSysName": *after.Name,
		"sysInfoSysLocation": *after.Location, "sysInfoSysContact": *after.Contact,
	}
	if err := s.rpc(ctx, "Apply system name", "CommonSet", fields, nil); err != nil {
		return switches.Result{}, attempted(err)
	}
	actual, err := s.readWritableSystemSettings(ctx)
	if err != nil {
		return switches.Result{}, attempted(err)
	}
	if !reflect.DeepEqual(actual, after) {
		return switches.Result{}, attempted(errors.New("running TRENDnet system settings do not match the requested change"))
	}
	return result, nil
}
