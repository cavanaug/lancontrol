package netgearhtml

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const (
	ntpWriteBootloader = "B1.0.0.5"
	ntpDaylightPath    = "/SummerTimeConfig.html"
	ntpClockSource     = "v_5_1_1"
	ntpClientMode      = "v_1_1_1"
	ntpUnicastPoll     = "v_1_3_1"
)

var ntpGlobalFields = []string{ntpClockSource, ntpClientMode, "v_1_2_1", ntpUnicastPoll, "v_1_4_1",
	"v_1_5_1", "v_1_6_1", "v_1_7_1", "v_1_8_1", "v_1_9_1"}

func (d *device) MutateNTP(ctx context.Context, intent switches.NTPIntent, apply bool) (switches.Result, error) {
	if d.identity.Boot != ntpWriteBootloader || webmgmt.VerifiedOnly(ctx) {
		return switches.Result{}, switches.NTPUnqualified()
	}
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	serial, err := d.ntpWriteSerial(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if apply {
		lock, err := lockWrite(serial)
		if err != nil {
			return switches.Result{}, err
		}
		defer lock.Close()
		fresh, err := d.ntpWriteSerial(ctx)
		if err != nil {
			return switches.Result{}, err
		}
		if fresh != serial {
			return switches.Result{}, fmt.Errorf("%w: NETGEAR identity changed before SNTP apply", switches.ErrConflict)
		}
	}
	global, err := d.page(ctx, "Read NTP", ntpGlobalPath, loginPath, nil)
	if err != nil {
		return switches.Result{}, err
	}
	servers, err := d.page(ctx, "List NTP servers", ntpServersPath, loginPath, nil)
	if err != nil {
		return switches.Result{}, err
	}
	before, err := decodeNTP(global, servers)
	if err != nil {
		return switches.Result{}, err
	}
	var result switches.Result
	if intent.Mode != "" {
		if len(intent.Servers) != 0 {
			return switches.Result{}, switches.NTPPrerequisite("Configure NETGEAR SNTP peers before activating SNTP.")
		}
		result, err = intent.PlanActivation(before, len(before.Servers) != 0 && before.Servers[0].Priority == 1)
	} else {
		result, err = intent.PlanPrioritizedNTP(before)
	}
	if err != nil || !result.Changed {
		return result, err
	}
	settings, err := d.ntpTimeSettings(ctx, global)
	if err != nil {
		return switches.Result{}, err
	}
	after := result.After.(switches.NTPConfig)
	path := ntpServersPath
	var values url.Values
	if intent.Mode != "" {
		path = ntpGlobalPath
		form := global.Find(`form[action="` + path + `/a1"]`)
		exponent, ok := ntpFormNumber(form, ntpUnicastPoll, 6, 10)
		if !ok {
			return switches.Result{}, switches.NTPPrerequisite("The NETGEAR form did not report a valid unicast SNTP polling interval.")
		}
		settings[ntpClockSource], settings[ntpClientMode] = "Sntp", "Unicast"
		after.PollIntervalSeconds = 1 << exponent
		result.After = after
		values, err = ntpUnicastForm(form, settings)
	} else {
		var added switches.NTPServer
		if intent.Add != nil {
			for _, server := range after.Servers {
				if switches.NTPHostKey(server.Host) == switches.NTPHostKey(intent.Add.Host) {
					added = server
					break
				}
			}
		}
		values, err = ntpServerForm(servers.Find(`form[action="`+path+`/a1"]`), intent, added)
	}
	if err != nil {
		return switches.Result{}, err
	}
	if !apply {
		return result, nil
	}
	if err := ctx.Err(); err != nil {
		return switches.Result{}, err
	}
	response, err := d.postChange(ctx, "Apply NTP", path+"/a1", path, values)
	if err != nil || !xuiAck(response, path) {
		return switches.Result{}, fmt.Errorf("%w: NETGEAR did not acknowledge the SNTP change", switches.ErrApplyUncertain)
	}
	actualGlobal, globalErr := d.page(ctx, "Verify NTP", ntpGlobalPath, loginPath, nil)
	actualServers, serversErr := d.page(ctx, "Verify NTP servers", ntpServersPath, loginPath, nil)
	if globalErr != nil || serversErr != nil {
		return switches.Result{}, fmt.Errorf("%w: NETGEAR SNTP readback failed", switches.ErrApplyUncertain)
	}
	actual, err := decodeNTP(actualGlobal, actualServers)
	actualSettings, settingsErr := d.ntpTimeSettings(ctx, actualGlobal)
	if err != nil || settingsErr != nil || !actual.SameConfiguration(after) || !maps.Equal(settings, actualSettings) {
		return switches.Result{}, fmt.Errorf("%w: could not verify NETGEAR SNTP change and preserved time settings", switches.ErrApplyUncertain)
	}
	return result, nil
}

func ntpUnicastForm(form *goquery.Selection, settings map[string]string) (url.Values, error) {
	token, err := csrfToken(form)
	if err != nil {
		return nil, err
	}
	values, err := buildXUIValues(form, ntpGlobalPath, token)
	if err != nil {
		return nil, err
	}
	if value, ok := xuiInput(form, "v_3_7_1"); !ok || value != "Apply" {
		return nil, switches.NTPPrerequisite("The NETGEAR global SNTP form did not provide its Apply control.")
	}
	values.Set("v_3_7_1", "Apply")
	// Stock XUI submits both the hidden and visible editable SNTP inputs.
	// The read-only fields appear once; Local Time date/time are omitted.
	for _, name := range ntpGlobalFields {
		value := settings[name]
		values[name] = []string{value, value}
	}
	for field := 1; field <= 13; field++ {
		name := "v_4_" + strconv.Itoa(field) + "_1"
		value, ok := xuiInput(form, name)
		if !ok {
			return nil, switches.NTPPrerequisite("The NETGEAR global SNTP form was incomplete.")
		}
		values.Set(name, value)
	}
	return values, nil
}

func (d *device) ntpWriteSerial(ctx context.Context) (string, error) {
	page, err := d.page(ctx, "Verify identity", identityPath, loginPath, nil)
	if err != nil {
		return "", err
	}
	identity, ok := qualifiedIdentity(page)
	serial := systemSerial(page)
	if !ok || identity.Boot != ntpWriteBootloader || serial == "" {
		return "", fmt.Errorf("%w: could not verify NETGEAR identity or bootloader for the SNTP edit", switches.ErrConflict)
	}
	return serial, nil
}

func ntpServerForm(form *goquery.Selection, intent switches.NTPIntent, added switches.NTPServer) (url.Values, error) {
	token, err := csrfToken(form)
	if err != nil {
		return nil, err
	}
	values, err := buildXUIValues(form, ntpServersPath, token)
	if err != nil {
		return nil, err
	}
	if intent.Add != nil {
		kind := "DNS"
		if ip, err := netip.ParseAddr(added.Host); err == nil {
			if ip.Is4() {
				kind = "IPv4"
			} else {
				kind = "IPv6"
			}
		}
		for i, value := range []string{kind, added.Host, strconv.Itoa(added.Port), strconv.Itoa(added.Priority), strconv.Itoa(added.Version)} {
			key := "v_g_1_3_" + strconv.Itoa(i+1)
			if _, ok := xuiInput(form, key); !ok {
				return nil, errors.New("incomplete NETGEAR SNTP add form")
			}
			values[key] = []string{value, value}
		}
		if _, ok := xuiInput(form, "v_3_2_1"); !ok {
			return nil, errors.New("missing NETGEAR SNTP Add control")
		}
		values.Set("v_g_1_3_7", "Add")
		values.Set("v_3_2_1", "Add")
		return values, nil
	}
	if _, ok := xuiInput(form, "v_3_2_2"); !ok {
		return nil, errors.New("missing NETGEAR SNTP Delete control")
	}
	for _, field := range form.Find(`input[type=hidden]`).EachIter() {
		name, _ := field.Attr("name")
		host, _ := field.Attr("value")
		match := ntpServerField.FindStringSubmatch(name)
		if match == nil || switches.NTPHostKey(host) != switches.NTPHostKey(intent.Remove) {
			continue
		}
		prefix := match[1]
		checkbox := strings.TrimSuffix(prefix, "v_1_3_") + "gecb_1_3"
		flag := form.Find(`input[type=checkbox][name="` + checkbox + `"]`)
		if flag.Length() != 1 || flag.Is("[disabled]") {
			return nil, errors.New("invalid NETGEAR SNTP server selector")
		}
		values.Set(checkbox, "on")
		for _, suffix := range []string{"3", "4", "5", "6"} {
			name := prefix + suffix
			value, ok := xuiInput(form, name)
			if !ok || value == "" {
				return nil, errors.New("incomplete NETGEAR SNTP Delete row")
			}
			values.Set(name, value)
		}
		values.Set(prefix+"7", "Delete")
		values.Set("v_3_2_2", "Delete")
		return values, nil
	}
	return nil, fmt.Errorf("%w: NETGEAR SNTP server disappeared", switches.ErrConflict)
}

func (d *device) ntpTimeSettings(ctx context.Context, global *goquery.Document) (map[string]string, error) {
	daylight, err := d.page(ctx, "Read daylight saving", ntpDaylightPath, loginPath, nil)
	if err != nil {
		return nil, err
	}
	forms := []struct {
		page   *goquery.Document
		path   string
		fields []string
	}{
		{global, ntpGlobalPath, ntpGlobalFields},
		{daylight, ntpDaylightPath, []string{"v_6_34_2", "v_6_1_1", "v_6_1_2", "v_6_1_3", "v_6_1_4", "v_6_1_5",
			"v_6_5_1", "v_6_5_2", "v_6_5_3", "v_6_5_4", "v_6_5_5", "v_6_9_1", "v_6_10_1",
			"v_6_12_1", "v_6_12_2", "v_6_12_3", "v_6_12_4", "v_6_12_5",
			"v_6_16_1", "v_6_16_2", "v_6_16_3", "v_6_16_4", "v_6_16_5", "v_6_20_1", "v_6_21_1"}},
	}
	values := make(map[string]string)
	for _, entry := range forms {
		form := entry.page.Find(`form[action="` + entry.path + `/a1"]`)
		for _, field := range entry.fields {
			value, ok := xuiInput(form, field)
			if !ok {
				return nil, fmt.Errorf("%w: incomplete NETGEAR global time or daylight saving settings", switches.ErrConflict)
			}
			values[field] = value
		}
	}
	return values, nil
}
