package netgearhtml

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/netip"
	"net/url"
	"slices"
	"time"

	"github.com/PuerkitoBio/goquery"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const managementIPv4WriteBootloader = "B1.0.0.5"

func (d *device) PlanManagementIPv4(ctx context.Context, intent switches.ManagementIPv4Intent) (switches.Result, error) {
	return d.changeManagementIPv4(ctx, intent, false)
}

func (d *device) ApplyManagementIPv4(ctx context.Context, intent switches.ManagementIPv4Intent) (switches.Result, error) {
	return d.changeManagementIPv4(ctx, intent, true)
}

func (d *device) changeManagementIPv4(ctx context.Context, intent switches.ManagementIPv4Intent, apply bool) (switches.Result, error) {
	if d.credentials == nil || d.identity.Boot != managementIPv4WriteBootloader || d.serial == "" {
		return switches.Result{}, switches.ErrUnsupported
	}
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	if intent.NameServers != nil || (intent.Mode != nil && *intent.Mode != switches.IPv4Static) {
		return switches.Result{}, switches.ErrUnsupported
	}
	if apply {
		lock, err := lockWrite(d.serial)
		if err != nil {
			return switches.Result{}, err
		}
		defer lock.Close()
	}
	page, err := d.page(ctx, "Verify identity", identityPath, loginPath, nil)
	if err != nil {
		return switches.Result{}, err
	}
	id, ok := qualifiedIdentity(page)
	if !ok || id != d.identity || systemSerial(page) != d.serial {
		return switches.Result{}, fmt.Errorf("%w: NETGEAR management IPv4 device identity changed", switches.ErrConflict)
	}
	before, form, err := d.managementIPv4(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if before.Mode != switches.IPv4Static || before.Configured == nil {
		return switches.Result{}, switches.ErrUnsupported
	}
	original := netip.MustParsePrefix(before.Configured.Address)
	if intent.Address != nil && netip.MustParsePrefix(*intent.Address).Masked() != original.Masked() ||
		intent.Gateway != nil && *intent.Gateway != before.Configured.Gateway {
		return switches.Result{}, fmt.Errorf("%w: NETGEAR supports changing only the static address on the existing management subnet", switches.ErrUnsupported)
	}
	after, err := switches.PlanManagementAddress(intent, before)
	if err != nil {
		return switches.Result{}, err
	}
	target := netip.MustParsePrefix(after.Configured.Address).Addr().String()
	if target != original.Addr().String() && slices.Contains(before.NameServers, target) {
		return switches.Result{}, fmt.Errorf("%w: address is configured as a NETGEAR DNS server", switches.ErrConflict)
	}
	values, err := managementIPv4ApplyForm(form, target)
	if err != nil {
		return switches.Result{}, err
	}
	result := switches.Result{Changed: !before.SameConfiguration(after), Before: before, After: after}
	if !apply || !result.Changed {
		return result, nil
	}
	if err := ctx.Err(); err != nil {
		return switches.Result{}, err
	}
	// The address may move before the POST returns. Only authenticated
	// readback from the original device can establish the outcome.
	_, _ = d.postChange(ctx, "Apply management IPv4", ipConfigurationPath+"/a1", ipConfigurationPath, values)
	check, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	actual, err := d.verifyManagementIPv4(check, target)
	if err != nil {
		return switches.Result{}, fmt.Errorf("%w: NETGEAR management IPv4 readback failed: %v", switches.ErrApplyUncertain, err)
	}
	return switches.FinishManagementIPv4(before, after, actual, false, nil)
}

func managementIPv4ApplyForm(form *goquery.Selection, address string) (url.Values, error) {
	token, err := csrfToken(form)
	if err != nil {
		return nil, err
	}
	values, err := buildXUIValues(form, ipConfigurationPath, token)
	if err != nil {
		return nil, err
	}
	if err := confirmManagementIPv4Controls(form); err != nil {
		return nil, err
	}
	mask, _ := xuiInput(form, "v_1_2_1")
	gateway, _ := xuiInput(form, "v_1_3_1")
	vlan, _ := xuiInput(form, "v_2_1_1")
	// XUI submits both the hidden values and the rendered radio/text inputs
	// with the same names. The Apply handler enables only its own selector.
	values.Set("v_1_18_1", "None")
	values["v_1_4_1"] = []string{"None", "None"}
	values.Set("v_1_34_2", "")
	values["v_1_1_1"] = []string{address, address}
	values["v_1_2_1"] = []string{mask, mask}
	values["v_1_3_1"] = []string{gateway, gateway}
	values["v_2_1_1"] = []string{vlan, vlan}
	values.Set("v_2_1_2", vlan)
	values.Set("v_3_1_1", "Apply")
	return values, nil
}

func confirmManagementIPv4Controls(form *goquery.Selection) error {
	mode, modeOK := xuiInput(form, "v_1_18_1")
	dummy, dummyOK := xuiInput(form, "v_1_34_2")
	apply, applyOK := xuiInput(form, "v_3_1_1")
	vlan, _ := xuiInput(form, "v_2_1_1")
	confirmation, confirmed := xuiInput(form, "v_2_1_2")
	if !modeOK || mode != "None" || !dummyOK || dummy != "" || !applyOK || apply != "Apply" ||
		!confirmed || confirmation != vlan {
		return fmt.Errorf("%w: NETGEAR could not confirm the static protocol, Apply control, or management VLAN", switches.ErrConflict)
	}
	return nil
}

func (d *device) verifyManagementIPv4(ctx context.Context, target string) (switches.ManagementIPv4, error) {
	origin, err := webmgmt.Origin(webmgmt.WithAddress(d.origin, target), d.origin.Scheme == "http")
	if err != nil {
		return switches.ManagementIPv4{}, err
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		return switches.ManagementIPv4{}, err
	}
	client := *d.client
	client.Jar = jar
	fresh := &device{origin: origin, client: &client}
	defer fresh.Close()

	// Wait for the web service to return before authenticating. Never retry
	// an attempted login or submit the address change again.
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	loginAttempted := false
	for {
		err := fresh.authenticate(ctx, func(usernameRequired bool) (string, string, error) {
			loginAttempted = true
			return d.credentials(usernameRequired)
		})
		if err == nil {
			break
		}
		var status responseStatus
		var network requestFailed
		if loginAttempted || !(errors.As(err, &network) || errors.As(err, &status) && status.code == http.StatusServiceUnavailable) {
			return switches.ManagementIPv4{}, err
		}
		select {
		case <-ctx.Done():
			return switches.ManagementIPv4{}, ctx.Err()
		case <-ticker.C:
		}
	}
	if fresh.serial != d.serial || fresh.identity != d.identity {
		return switches.ManagementIPv4{}, fmt.Errorf("%w: NETGEAR readback reached a different device or profile", switches.ErrConflict)
	}
	actual, form, err := fresh.managementIPv4(ctx)
	if err != nil {
		return switches.ManagementIPv4{}, err
	}
	return actual, confirmManagementIPv4Controls(form)
}
