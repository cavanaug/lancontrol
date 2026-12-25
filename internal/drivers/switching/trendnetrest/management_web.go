package trendnetrest

import (
	"context"
	"errors"
	"fmt"

	"github.com/cavanaug/switchctl/internal/switches"
	"github.com/cavanaug/switchctl/internal/transport/webmgmt"
)

const (
	sessionWebPath   = "/api/system/settings/session/web"
	maxWebTimeoutMin = 10000
)

type nativeWebSession struct {
	Timeout     *int  `json:"timeout"`
	HTTPEnable  *bool `json:"httpEnable"`
	HTTPSEnable *bool `json:"httpsEnable"`
}

func (d *device) readWebSession(ctx context.Context) (nativeWebSession, error) {
	if !d.hasStockSystemReads() {
		return nativeWebSession{}, switches.ErrUnsupported
	}
	var reply struct {
		WebConfs *nativeWebSession `json:"webConfs"`
	}
	if err := d.get(ctx, sessionWebPath, &reply); err != nil {
		return nativeWebSession{}, err
	}
	if reply.WebConfs == nil || reply.WebConfs.Timeout == nil ||
		reply.WebConfs.HTTPEnable == nil || reply.WebConfs.HTTPSEnable == nil {
		return nativeWebSession{}, errors.New("TRENDnet did not report complete web session settings")
	}
	if *reply.WebConfs.Timeout < 0 || *reply.WebConfs.Timeout > maxWebTimeoutMin {
		return nativeWebSession{}, errors.New("TRENDnet reported an out-of-range web idle timeout")
	}
	return *reply.WebConfs, nil
}

func (s nativeWebSession) toModel() switches.ManagementWeb {
	return switches.ManagementWeb{
		IdleTimeoutMinutes:    *s.Timeout,
		MinIdleTimeoutMinutes: 1,
		MaxIdleTimeoutMinutes: maxWebTimeoutMin,
		DisableSupported:      true,
	}
}

func (d *device) ManagementWeb(ctx context.Context) (switches.ManagementWeb, error) {
	native, err := d.readWebSession(ctx)
	if err != nil {
		return switches.ManagementWeb{}, err
	}
	return native.toModel(), nil
}

func (d *device) MutateManagementWeb(ctx context.Context, intent switches.ManagementWebIntent, apply bool) (switches.Result, error) {
	if !d.systemSettingsWrite || webmgmt.VerifiedOnly(ctx) {
		return switches.Result{}, switches.ErrUnsupported
	}
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	want := *intent.IdleTimeoutMinutes
	if want < 0 || want > maxWebTimeoutMin {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet web idle timeout must be 0-%d minutes", switches.ErrInvalidRequest, maxWebTimeoutMin)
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
	native, err := d.readWebSession(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	before := native.toModel()
	if intent.Expected != nil && before != *intent.Expected {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet web session settings changed", switches.ErrConflict)
	}
	after := intent.Overlay(before)
	result := switches.Result{Changed: before != after, Before: before, After: after}
	if !apply || !result.Changed {
		return result, nil
	}
	patch := map[string]any{
		"timeout":     after.IdleTimeoutMinutes,
		"httpEnable":  *native.HTTPEnable,
		"httpsEnable": *native.HTTPSEnable,
	}
	if err := d.patchConfig(ctx, sessionWebPath, patch); err != nil {
		return switches.Result{}, err
	}
	if err := d.checkWriteIdentity(ctx); err != nil {
		return switches.Result{}, fmt.Errorf("%w: could not recheck TRENDnet identity after changing web idle timeout: %v", switches.ErrApplyUncertain, err)
	}
	actual, err := d.readWebSession(ctx)
	if err != nil {
		return switches.Result{}, fmt.Errorf("%w: could not read back TRENDnet web idle timeout: %v", switches.ErrApplyUncertain, err)
	}
	if actual.toModel() != after || *actual.HTTPEnable != *native.HTTPEnable || *actual.HTTPSEnable != *native.HTTPSEnable {
		return switches.Result{}, fmt.Errorf("%w: running TRENDnet web session settings did not match intent", switches.ErrApplyUncertain)
	}
	return result, nil
}
