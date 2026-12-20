package tplink

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"time"

	"github.com/cavanaug/switchctl/internal/switches"
	"github.com/cavanaug/switchctl/internal/transport/webmgmt"
)

const managementIPv4View = "/IpSettingRpm.htm"

var managementIPv4Tip = regexp.MustCompile(`(?:<script>\s*|;\s*)var tip\s*=\s*"([^"\r\n]*)"\s*;`)

func (d *device) qualifiedManagementIPv4(ctx context.Context) (switches.ManagementIPv4, error) {
	mac, err := d.readIdentity(ctx)
	if err != nil {
		return switches.ManagementIPv4{}, err
	}
	if mac == "" || mac != d.mac {
		return switches.ManagementIPv4{}, fmt.Errorf("%w: TP-Link device identity changed", switches.ErrConflict)
	}
	var data managementIPv4Data
	if err := d.readData(ctx, managementIPv4View, "ip_ds", &data); err != nil {
		return switches.ManagementIPv4{}, err
	}
	if data.VLAN == nil || *data.VLAN != 1 {
		return switches.ManagementIPv4{}, fmt.Errorf("%w: TP-Link default management VLAN could not be confirmed", switches.ErrConflict)
	}
	return data.managementIPv4()
}

func (d *device) PlanManagementIPv4(ctx context.Context, intent switches.ManagementIPv4Intent) (switches.Result, error) {
	before, err := d.qualifiedManagementIPv4(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	after, err := switches.PlanManagementAddress(intent, before)
	if err != nil {
		return switches.Result{}, err
	}
	return switches.Result{Changed: !before.SameConfiguration(after), Before: before, After: after}, nil
}

func (d *device) ApplyManagementIPv4(ctx context.Context, intent switches.ManagementIPv4Intent) (switches.Result, error) {
	if d.mac == "" {
		return switches.Result{}, switches.ErrUnsupported
	}
	lock, err := lockDevice("apply", d.mac)
	if err != nil {
		return switches.Result{}, err
	}
	defer lock.Close()
	plan, err := d.PlanManagementIPv4(ctx, intent)
	if err != nil || !plan.Changed {
		return plan, err
	}
	if err := ctx.Err(); err != nil {
		return switches.Result{}, err
	}
	before, after := plan.Before.(switches.ManagementIPv4), plan.After.(switches.ManagementIPv4)
	query := url.Values{"dhcpSetting": {"enable"}}
	verifyAddress, address, mask, gateway := switches.ManagementIPv4Destination(intent, before, after)
	if after.Configured != nil {
		query = url.Values{"dhcpSetting": {"disable"}, "ip_address": {address}, "ip_netmask": {mask}, "ip_gateway": {gateway}}
	}
	page, sendErr := d.exchange(ctx, "/ip_setting.cgi", managementIPv4View, query, nil)
	tip := managementIPv4Tip.FindAllSubmatch(page, 2)
	ack := sendErr == nil && len(tip) == 1 && string(tip[0][1]) == "Operation successful."
	check, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	actual, readErr := d.verifyManagementIPv4(check, verifyAddress)
	return switches.FinishManagementIPv4(before, after, actual, ack, readErr)
}

func (d *device) verifyManagementIPv4(ctx context.Context, address string) (switches.ManagementIPv4, error) {
	if address == "" || address == d.origin.Hostname() {
		return d.qualifiedManagementIPv4(ctx)
	}
	connection, err := Connect(ctx, webmgmt.WithAddress(d.origin, address), d.origin.Scheme == "http", d.credentials)
	if err != nil {
		if errors.Is(err, switches.ErrNoMatch) || errors.Is(err, switches.ErrUnsupported) {
			err = fmt.Errorf("%w: TP-Link readback reached a different profile", switches.ErrConflict)
		}
		return switches.ManagementIPv4{}, err
	}
	defer connection.Close()
	fresh := connection.Session.(*device)
	if fresh.mac != d.mac {
		return switches.ManagementIPv4{}, fmt.Errorf("%w: TP-Link readback reached a different device", switches.ErrConflict)
	}
	return fresh.qualifiedManagementIPv4(ctx)
}
