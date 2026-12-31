package trendnetrest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"syscall"
	"time"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const managementIPv4ApplyPath = managementIPv4Path + "_autosave"

func (d *device) canWriteManagementIPv4(ctx context.Context) bool {
	return d.hasStockLayer2Reads() && d.mac != "" &&
		(d.permitsFixtureManagementIPv4(ctx) || d.profile.model == "TEG-3102WS" && d.stockTopology())
}

func (d *device) permitsFixtureManagementIPv4(ctx context.Context) bool {
	return d.layer2DraftWrites && !webmgmt.VerifiedOnly(ctx)
}

func verifiedStaticAddressChange(before, after switches.ManagementIPv4) bool {
	if before.Configured == nil || after.Configured == nil || before.Configured.Gateway != after.Configured.Gateway ||
		before.DNSEnabled != after.DNSEnabled || !slices.Equal(before.NameServers, after.NameServers) {
		return false
	}
	original := netip.MustParsePrefix(before.Configured.Address)
	proposed := netip.MustParsePrefix(after.Configured.Address)
	return original.Masked() == proposed.Masked()
}

func (d *device) ApplyManagementIPv4(ctx context.Context, intent switches.ManagementIPv4Intent) (switches.Result, error) {
	if !d.canWriteManagementIPv4(ctx) {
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
	if !d.permitsFixtureManagementIPv4(ctx) && !verifiedStaticAddressChange(before, after) {
		return switches.Result{}, switches.UnqualifiedWriter("Management IPv4 changes beyond the static address on the existing subnet")
	}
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
	// The stock UI waits 15 seconds before opening the new address. Allow
	// time for the management service to return and for authenticated readback.
	check, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	actual, readErr := d.verifyManagementIPv4(check, target, native)
	return switches.FinishManagementIPv4(before, after, actual, sendErr == nil, readErr)
}

func (d *device) verifyManagementIPv4(ctx context.Context, target string, before nativeManagementIPv4) (switches.ManagementIPv4, error) {
	fresh := d
	moved := target != "" && target != d.origin.Hostname()
	if moved {
		connection, err := d.reconnectManagementIPv4(ctx, target)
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
		if errors.Is(err, switches.ErrUnsupported) {
			err = fmt.Errorf("%w: TRENDnet readback layout changed", switches.ErrConflict)
		}
		return switches.ManagementIPv4{}, err
	}
	return fresh.readManagementIPv4AfterApply(ctx, before, moved)
}

func (d *device) readManagementIPv4AfterApply(ctx context.Context, before nativeManagementIPv4, moved bool) (switches.ManagementIPv4, error) {
	unrelated := fmt.Errorf("%w: unrelated TRENDnet management settings changed", switches.ErrConflict)
	actual, err := d.readManagementIPv4(ctx)
	if err != nil {
		return switches.ManagementIPv4{}, err
	}
	// The uplink can take longer than the web service to recover after an
	// address move. Continue reading the authenticated session until it settles.
	for moved && actual.Uplink != before.Uplink && actual.DNSSuffix == before.DNSSuffix && actual.DHCPOption == before.DHCPOption {
		select {
		case <-ctx.Done():
			return switches.ManagementIPv4{}, unrelated
		case <-time.After(time.Second):
		}
		actual, err = d.readManagementIPv4(ctx)
		if err != nil {
			return switches.ManagementIPv4{}, unrelated
		}
	}
	if actual.Uplink != before.Uplink || actual.DNSSuffix != before.DNSSuffix || actual.DHCPOption != before.DHCPOption {
		return switches.ManagementIPv4{}, unrelated
	}
	return actual.decode()
}

func (d *device) reconnectManagementIPv4(ctx context.Context, address string) (*switches.Connection, error) {
	target := webmgmt.WithAddress(d.origin, address)
	retry := time.NewTicker(time.Second)
	defer retry.Stop()
	for {
		authenticating := false
		credentials := func(needsUsername bool) (string, string, error) {
			authenticating = true
			return d.credentials(needsUsername)
		}
		connection, err := connect(ctx, target, d.origin.Scheme == "http", credentials, []profile{d.profile})
		if err == nil || authenticating || !waitingForManagementIPv4(err) {
			return connection, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-retry.C:
		}
	}
}

func waitingForManagementIPv4(err error) bool {
	var status responseStatus
	var network net.Error
	return (errors.As(err, &status) && status == http.StatusServiceUnavailable) ||
		(errors.As(err, &network) && network.Timeout()) ||
		errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.EHOSTUNREACH) || errors.Is(err, syscall.ENETUNREACH) ||
		errors.Is(err, io.EOF)
}
