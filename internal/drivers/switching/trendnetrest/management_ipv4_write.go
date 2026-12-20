package trendnetrest

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/cavanaug/switchctl/internal/switches"
	"github.com/cavanaug/switchctl/internal/transport/webmgmt"
)

const managementIPv4ApplyPath = managementIPv4Path + "_autosave"

func (d *device) ApplyManagementIPv4(ctx context.Context, intent switches.ManagementIPv4Intent) (switches.Result, error) {
	if !d.layer2DraftWrites || !d.hasStockLayer2Reads() || d.mac == "" || webmgmt.VerifiedOnly(ctx) {
		return switches.Result{}, switches.ErrUnsupported
	}
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	lock, err := lockApply(d.mac)
	if err != nil {
		return switches.Result{}, err
	}
	defer lock.Close()
	if err := d.checkWriteIdentityWithSerial(ctx, d.serial); err != nil {
		return switches.Result{}, err
	}
	native, err := d.readManagementIPv4(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	before, err := native.decode()
	if err != nil {
		return switches.Result{}, err
	}
	plan, err := planManagementIPv4(intent, before)
	if err != nil || !plan.Changed {
		return plan, err
	}
	after := plan.After.(switches.ManagementIPv4)
	target, address, mask, _ := switches.ManagementIPv4Destination(intent, before, after)
	// The stock IPv4 form sends these seven fields. It retains the raw
	// static fields when DHCP is selected and leaves DHCP options alone.
	payload := struct {
		VLAN    int    `json:"vlanID"`
		Mode    string `json:"configuration"`
		Address string `json:"IP"`
		Mask    string `json:"submask"`
		Gateway string `json:"defaultGateway"`
		DNS1    string `json:"dns1IP"`
		DNS2    string `json:"dns2IP"`
	}{VLAN: native.VLAN, Mode: after.Mode}
	if after.Configured != nil {
		payload.Address, payload.Mask, payload.Gateway = address, mask, after.Configured.Gateway
		dns := [2]string{"0.0.0.0", "0.0.0.0"}
		copy(dns[:], after.NameServers)
		payload.DNS1, payload.DNS2 = dns[0], dns[1]
	} else {
		if native.Gateway == nil || native.DNS1 == nil || native.DNS2 == nil || native.Address == "" || native.Mask == "" {
			return switches.Result{}, fmt.Errorf("%w: TRENDnet retained IPv4 fields could not be confirmed", switches.ErrConflict)
		}
		payload.Address, payload.Mask, payload.Gateway = native.Address, native.Mask, *native.Gateway
		payload.DNS1, payload.DNS2 = *native.DNS1, *native.DNS2
	}
	if err := ctx.Err(); err != nil {
		return switches.Result{}, err
	}
	sendErr := d.patchTopology(ctx, managementIPv4ApplyPath, payload)
	if sendErr != nil && !errors.Is(sendErr, switches.ErrApplyUncertain) {
		return switches.Result{}, sendErr
	}
	check, cancel := context.WithTimeout(ctx, 16*time.Second)
	defer cancel()
	actual, readErr := d.verifyManagementIPv4(check, target, native)
	return switches.FinishManagementIPv4(before, after, actual, sendErr == nil, readErr)
}

func (d *device) verifyManagementIPv4(ctx context.Context, target string, before nativeManagementIPv4) (switches.ManagementIPv4, error) {
	fresh := d
	if target != "" && target != d.origin.Hostname() {
		connection, err := connect(ctx, webmgmt.WithAddress(d.origin, target), d.origin.Scheme == "http", d.credentials, []profile{d.profile})
		if err != nil {
			if errors.Is(err, switches.ErrNoMatch) || errors.Is(err, switches.ErrUnsupported) {
				err = fmt.Errorf("%w: TRENDnet readback reached a different profile", switches.ErrConflict)
			}
			return switches.ManagementIPv4{}, err
		}
		defer connection.Close()
		fresh = connection.Session.(*device)
		if fresh.mac != d.mac || !fresh.hasStockLayer2Reads() {
			return switches.ManagementIPv4{}, fmt.Errorf("%w: TRENDnet readback reached a different device", switches.ErrConflict)
		}
	}
	if err := fresh.checkWriteIdentityWithSerial(ctx, d.serial); err != nil {
		return switches.ManagementIPv4{}, err
	}
	actual, err := fresh.readManagementIPv4(ctx)
	if err != nil {
		return switches.ManagementIPv4{}, err
	}
	if actual.Uplink != before.Uplink || actual.DNSSuffix != before.DNSSuffix || actual.DHCPOption != before.DHCPOption {
		return switches.ManagementIPv4{}, fmt.Errorf("%w: unrelated TRENDnet management settings changed", switches.ErrConflict)
	}
	return actual.decode()
}
