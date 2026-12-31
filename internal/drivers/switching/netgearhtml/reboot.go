package netgearhtml

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const (
	rebootPath           = "/deviceReboot.html"
	rebootBootloader     = "B1.0.0.5"
	rebootVerifyWindow   = 3 * time.Minute // The stock GS324T page allows 72 seconds to reboot.
	rebootAttemptTimeout = 12 * time.Second
	rebootPollInterval   = 2 * time.Second
)

var rebootUptimePattern = regexp.MustCompile(`^([0-9]+) days, ([0-9]+) hours, ([0-9]+) mins, ([0-9]+) secs$`)

type nativeRebootStatus struct {
	mac       string
	uptime    uint64
	hasUptime bool
}

func decodeRebootStatus(page *goquery.Document) nativeRebootStatus {
	field := func(id, label string) string {
		left := page.Find(`td[aid="` + id + `_left"]`)
		right := left.NextFiltered(`td[aid="` + id + `_right"]`)
		if left.Length() != 1 || strings.TrimSpace(left.Text()) != label || right.Length() != 1 {
			return ""
		}
		return strings.TrimSpace(right.Text())
	}
	var status nativeRebootStatus
	mac, err := net.ParseMAC(field("1_16_1", "Base MAC Address"))
	if err == nil && len(mac) == 6 && mac[0]&1 == 0 && mac.String() != "00:00:00:00:00:00" {
		status.mac = mac.String()
	}
	parts := rebootUptimePattern.FindStringSubmatch(field("1_13_1", "System Up Time"))
	if parts == nil {
		return status
	}
	days, dayErr := strconv.ParseUint(parts[1], 10, 64)
	hours, hourErr := strconv.ParseUint(parts[2], 10, 8)
	mins, minErr := strconv.ParseUint(parts[3], 10, 8)
	secs, secErr := strconv.ParseUint(parts[4], 10, 8)
	subday := hours*3600 + mins*60 + secs
	if dayErr == nil && hourErr == nil && minErr == nil && secErr == nil &&
		hours < 24 && mins < 60 && secs < 60 && days <= (math.MaxUint64-subday)/86400 {
		status.uptime = days*86400 + subday
		status.hasUptime = true
	}
	return status
}

func (d *device) Reboot(ctx context.Context) (switches.RebootResult, error) {
	if !d.rebootEnabled {
		return switches.RebootResult{}, switches.ErrUnsupported
	}
	lock, err := lockWrite(d.serial)
	if err != nil {
		return switches.RebootResult{}, err
	}
	defer lock.Close()
	_, password, err := d.credentials(false)
	if err != nil {
		return switches.RebootResult{}, err
	}
	if password == "" {
		return switches.RebootResult{}, errors.New("NETGEAR reboot verification requires a password")
	}
	page, err := d.page(ctx, "Verify identity", identityPath, loginPath, nil)
	if err != nil {
		return switches.RebootResult{}, err
	}
	id, ok := qualifiedIdentity(page)
	before := decodeRebootStatus(page)
	if !ok || id != d.identity || systemSerial(page) != d.serial || before.mac != d.rebootStatus.mac {
		return switches.RebootResult{}, fmt.Errorf("%w: NETGEAR reboot target identity changed or is incomplete", switches.ErrConflict)
	}
	if !before.hasUptime || before.uptime == 0 {
		return switches.RebootResult{}, fmt.Errorf("%w: NETGEAR uptime cannot establish a reboot baseline", switches.ErrConflict)
	}

	page, err = d.page(ctx, "Prepare reboot", rebootPath, loginPath, nil)
	if err != nil {
		return switches.RebootResult{}, err
	}
	form, err := rebootValues(page)
	if err != nil {
		return switches.RebootResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return switches.RebootResult{}, err
	}

	started := time.Now()
	// Restart can interrupt the response. Submit exactly once and use
	// authenticated uptime readback to establish the outcome.
	_, sendErr := d.postChange(ctx, "Reboot device", rebootPath+"/a1", rebootPath, form)
	check, cancel := context.WithDeadline(ctx, started.Add(rebootVerifyWindow))
	defer cancel()
	after, err := d.verifyReboot(check, password, started, before.uptime)
	if err != nil {
		if sendErr != nil {
			return switches.RebootResult{}, fmt.Errorf("%w: NETGEAR reboot submission: %v; fresh boot verification: %v", switches.ErrApplyUncertain, sendErr, err)
		}
		return switches.RebootResult{}, fmt.Errorf("%w: NETGEAR fresh boot verification: %v", switches.ErrApplyUncertain, err)
	}
	return switches.RebootResult{UptimeBeforeSeconds: before.uptime, UptimeAfterSeconds: after}, nil
}

func rebootValues(page *goquery.Document) (url.Values, error) {
	form := page.Find(`form[action="/deviceReboot.html/a1"]`)
	token, err := csrfToken(form)
	if err != nil {
		return nil, err
	}
	values, err := buildXUIValues(form, rebootPath, token)
	if err != nil {
		return nil, err
	}
	controls := map[string]string{
		"v_1_1_1": "1", "v_1_1_2": "", "v_1_2_1": "",
		"v_1_3_3": "", "v_1_3_31": "", "v_2_1_1": "",
		"v_1_3_2": "Cancel", "v_1_3_1": "Apply",
	}
	if form.Find("input, button, select, textarea").Length() != len(values)+len(controls) {
		return nil, errors.New("unexpected controls in the NETGEAR normal reboot form")
	}
	for name, want := range controls {
		value, ok := xuiInput(form, name)
		if !ok || value != want {
			return nil, errors.New("invalid NETGEAR normal reboot form")
		}
		values.Set(name, value)
	}
	// Stock XUI fills the reset unit with 1 and serializes both the
	// rendered checked checkbox and its hidden enumeration. Checking it
	// also enables the Cancel and Apply fields; only Apply is invoked.
	values.Set("v_1_1_2", "1")
	values["v_1_2_1"] = []string{"Enable", "on"}
	return values, nil
}

func (d *device) verifyReboot(ctx context.Context, password string, started time.Time, before uint64) (uint64, error) {
	for {
		attempt, cancel := context.WithTimeout(ctx, rebootAttemptTimeout)
		after, err := d.rebootReadback(attempt, password, started, before)
		cancel()
		if err == nil || errors.Is(err, switches.ErrConflict) || errors.Is(err, switches.ErrLoginRejected) {
			return after, err
		}
		select {
		case <-ctx.Done():
			return 0, fmt.Errorf("%w: %v", ctx.Err(), err)
		case <-time.After(rebootPollInterval):
		}
	}
}

func (d *device) rebootReadback(ctx context.Context, password string, started time.Time, before uint64) (uint64, error) {
	client, err := webmgmt.Client(ctx, false)
	if err != nil {
		return 0, err
	}
	fresh := &device{origin: d.origin, client: client}
	defer fresh.Close()
	if err := fresh.authenticate(ctx, func(bool) (string, string, error) { return "", password, nil }); err != nil {
		if errors.Is(err, switches.ErrUnsupported) {
			return 0, fmt.Errorf("%w: NETGEAR reboot readback reached another profile", switches.ErrConflict)
		}
		var status responseStatus
		if errors.Is(err, errLoginNotEstablished) ||
			errors.As(err, &status) && status.path == loginPath &&
				(status.code == http.StatusUnauthorized || status.code == http.StatusForbidden) {
			return 0, fmt.Errorf("%w: %v", switches.ErrLoginRejected, err)
		}
		return 0, err
	}
	after := fresh.rebootStatus
	if fresh.identity != d.identity || fresh.serial != d.serial || after.mac != d.rebootStatus.mac {
		return 0, fmt.Errorf("%w: NETGEAR reboot readback reached a different device or profile", switches.ErrConflict)
	}
	if !after.hasUptime || after.uptime >= before || after.uptime > uint64(time.Since(started)/time.Second) {
		return 0, errors.New("NETGEAR uptime does not establish a boot since the request")
	}
	return after.uptime, ctx.Err()
}
