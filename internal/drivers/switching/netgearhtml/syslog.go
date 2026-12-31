package netgearhtml

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const syslogPage = "/syslogConfiguration.html"

var syslogRow = regexp.MustCompile(`^([0-9]+\.[0-9]+\.[0-9]+\.)gecb_2_1$`)
var syslogRowMember = regexp.MustCompile(`^([0-9]+\.[0-9]+\.[0-9]+\.)(?:gecb_2_1|v_2_1_[0-9]+)$`)

var syslogSeverity = map[string]int{
	"emergency": 0, "alert": 1, "critical": 2, "error": 3,
	"warning": 4, "notice": 5, "informational": 6, "debug": 7,
}

func (d *device) Syslog(ctx context.Context) (switches.SyslogConfig, error) {
	form, err := d.readSyslogForm(ctx)
	if err != nil {
		return switches.SyslogConfig{}, err
	}
	return decodeSyslogForm(form)
}

func (d *device) readSyslogForm(ctx context.Context) (*goquery.Selection, error) {
	page, err := d.page(ctx, "Read syslog", syslogPage, loginPath, nil)
	if err != nil {
		return nil, err
	}
	return page.Find(`form[action="` + syslogPage + `/a1"]`), nil
}

func decodeSyslogForm(form *goquery.Selection) (switches.SyslogConfig, error) {
	mode, _ := xuiInput(form, "v_1_1_1")
	if !isPostForm(form) || (mode != "Enable" && mode != "Disable") ||
		form.Find(`input[type=checkbox][name="gecb_2_1"]`).Length() != 1 {
		return switches.SyslogConfig{}, errors.New("missing NETGEAR Server Log form")
	}
	config := switches.SyslogConfig{Enabled: new(mode == "Enable"), Destinations: []switches.SyslogDestination{}}
	seenRows, seenHosts := make(map[string]bool), make(map[string]bool)
	for _, member := range form.Find("[name]").EachIter() {
		name, _ := member.Attr("name")
		match := syslogRowMember.FindStringSubmatch(name)
		if match == nil || seenRows[match[1]] {
			continue
		}
		row := match[1]
		seenRows[row] = true
		selector := form.Find(`[name="` + row + `gecb_2_1"]`)
		if selector.Length() != 1 || !selector.Is(`input[type=checkbox]`) {
			return switches.SyslogConfig{}, errors.New("missing or duplicate NETGEAR Server Log destination selector")
		}
		var fields [7]string
		for i := range fields {
			field := form.Find(`[name="` + row + `v_2_1_` + strconv.Itoa(i+1) + `"]`)
			value, ok := field.Attr("value")
			if field.Length() != 1 || !field.Is(`input[type=hidden]`) || !ok {
				return switches.SyslogConfig{}, errors.New("incomplete or duplicate NETGEAR Server Log destination fields")
			}
			fields[i] = value
		}
		host, kind := fields[0], fields[6]
		key := switches.SyslogHostKey(host)
		port, err := strconv.Atoi(fields[2])
		severity, knownSeverity := syslogSeverity[strings.ToLower(fields[3])]
		if key == "" || seenHosts[key] || err != nil || port < 1 || port > 65535 ||
			!knownSeverity || kind != syslogAddressKind(host) {
			return switches.SyslogConfig{}, errors.New("invalid NETGEAR Server Log destination")
		}
		seenHosts[key] = true
		config.Destinations = append(config.Destinations, switches.SyslogDestination{
			Host: host, Port: port, Transport: "udp", Severity: &severity,
		})
	}
	return config, nil
}

func syslogAddressKind(host string) string {
	address, err := netip.ParseAddr(host)
	if err != nil {
		return "DNS"
	}
	if address.Is4() {
		return "IPv4"
	}
	return "IPv6"
}

func (d *device) syslogWriteIdentity(ctx context.Context) (string, error) {
	page, err := d.page(ctx, "Verify identity", identityPath, loginPath, nil)
	if err != nil {
		return "", err
	}
	identity, ok := qualifiedIdentity(page)
	serial := systemSerial(page)
	if !ok || identity.Boot != rebootBootloader || serial == "" {
		return "", fmt.Errorf("%w: could not verify NETGEAR identity or bootloader for syslog", switches.ErrConflict)
	}
	return serial, nil
}

const syslogWriteVerificationRequired = switches.VerificationRequired("Remote syslog writing")

func (d *device) mutateSyslog(ctx context.Context, request switches.Mutation, apply bool) (switches.Result, error) {
	if d.identity.Boot != rebootBootloader {
		return switches.Result{}, switches.ErrUnsupported
	}
	if d.verifiedOnly || webmgmt.VerifiedOnly(ctx) {
		return switches.Result{}, syslogWriteVerificationRequired
	}
	intent := request.Syslog
	if err := intent.Validate(request.Action); err != nil {
		return switches.Result{}, err
	}
	serial, err := d.syslogWriteIdentity(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if d.serial != "" && serial != d.serial {
		return switches.Result{}, fmt.Errorf("%w: NETGEAR authenticated device changed", switches.ErrConflict)
	}
	if apply {
		lock, err := lockWrite(serial)
		if err != nil {
			return switches.Result{}, err
		}
		defer lock.Close()
		fresh, err := d.syslogWriteIdentity(ctx)
		if err != nil {
			return switches.Result{}, err
		}
		if fresh != serial {
			return switches.Result{}, fmt.Errorf("%w: NETGEAR authenticated device changed before apply", switches.ErrConflict)
		}
	}
	form, err := d.readSyslogForm(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	before, err := decodeSyslogForm(form)
	if err != nil {
		return switches.Result{}, err
	}
	if request.Action == "create" && !*before.Enabled {
		return switches.Result{}, fmt.Errorf("%w: enable NETGEAR Server Log before adding a destination", switches.ErrConflict)
	}
	defaults := switches.SyslogDestination{Port: 514, Transport: "udp", Severity: new(1)}
	if intent.Port != nil {
		defaults.Port = *intent.Port
	}
	result, err := intent.Plan(request.Action, before, defaults)
	if err != nil || !result.Changed {
		return result, err
	}
	localPort, valid := ntpFormNumber(form, "v_1_2_1", 1, 65535)
	if !valid {
		return switches.Result{}, errors.New("missing NETGEAR Server Log source port")
	}
	values, err := syslogDestinationForm(form, request.Action, intent.Host, defaults.Port)
	if err != nil {
		return switches.Result{}, err
	}
	if !apply {
		return result, nil
	}
	if err := ctx.Err(); err != nil {
		return switches.Result{}, err
	}
	reply, err := d.postChange(ctx, "Apply syslog", syslogPage+"/a1", syslogPage, values)
	if err != nil || !xuiAck(reply, syslogPage) {
		return switches.Result{}, fmt.Errorf("%w: NETGEAR did not acknowledge the syslog change", switches.ErrApplyUncertain)
	}
	currentForm, err := d.readSyslogForm(ctx)
	if err != nil {
		return switches.Result{}, fmt.Errorf("%w: NETGEAR syslog readback failed: %v", switches.ErrApplyUncertain, err)
	}
	actual, err := decodeSyslogForm(currentForm)
	actualLocalPort, valid := ntpFormNumber(currentForm, "v_1_2_1", 1, 65535)
	if err != nil || !reflect.DeepEqual(actual, result.After) || !valid || actualLocalPort != localPort {
		return switches.Result{}, fmt.Errorf("%w: NETGEAR syslog readback differs", switches.ErrApplyUncertain)
	}
	return result, nil
}

func syslogDestinationForm(form *goquery.Selection, action, host string, port int) (url.Values, error) {
	token, err := csrfToken(form)
	if err != nil {
		return nil, err
	}
	values, err := buildXUIValues(form, syslogPage, token)
	if err != nil {
		return nil, err
	}
	if action == "create" {
		kind := syslogAddressKind(host)
		if kind == "IPv6" {
			return nil, fmt.Errorf("%w: NETGEAR syslog creation is qualified for IPv4 and DNS", switches.ErrUnsupported)
		}
		for field, value := range map[string]string{
			"v_g_2_1_7": kind, "v_g_2_1_1": host, "v_g_2_1_3": strconv.Itoa(port), "v_g_2_1_4": "Alert",
		} {
			if _, ok := xuiInput(form, field); !ok {
				return nil, errors.New("incomplete NETGEAR Server Log Add form")
			}
			values[field] = []string{value, value}
		}
		return syslogFormAction(form, values, "v_g_2_1_5", "v_4_1_1", "Add")
	}
	for _, selectRow := range form.Find(`input[type=checkbox]`).EachIter() {
		name, _ := selectRow.Attr("name")
		match := syslogRow.FindStringSubmatch(name)
		if match == nil {
			continue
		}
		prefix := match[1] + "v_2_1_"
		value, _ := xuiInput(form, prefix+"1")
		if switches.SyslogHostKey(value) != switches.SyslogHostKey(host) {
			continue
		}
		if selectRow.Is("[disabled]") {
			return nil, errors.New("NETGEAR Server Log destination cannot be selected")
		}
		values.Set(name, "on")
		for _, column := range []string{"7", "1", "3", "4"} {
			field := prefix + column
			value, ok := xuiInput(form, field)
			if !ok || value == "" {
				return nil, errors.New("incomplete NETGEAR Server Log Delete row")
			}
			values.Set(field, value)
		}
		return syslogFormAction(form, values, prefix+"5", "v_4_3_1", "Delete")
	}
	return nil, fmt.Errorf("%w: NETGEAR Server Log destination disappeared", switches.ErrConflict)
}

func syslogFormAction(form *goquery.Selection, values url.Values, rowAction, button, label string) (url.Values, error) {
	_, rowOK := xuiInput(form, rowAction)
	if value, ok := xuiInput(form, button); !rowOK || !ok || value != label {
		return nil, errors.New("incomplete NETGEAR Server Log action controls")
	}
	values.Set(rowAction, label)
	values.Set(button, label)
	return values, nil
}
