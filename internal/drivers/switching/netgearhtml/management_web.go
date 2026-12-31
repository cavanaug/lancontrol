package netgearhtml

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const (
	httpConfigPath      = "/httpConfiguration.html"
	httpConfigWritePath = "/httpConfiguration_rw.html"
	maxGS324TSoftToMin  = 60
)

type httpConfigState struct {
	token       string
	admin       string // "Enable" or "Disable"
	softTimeout int    // minutes, 0..60
	hardTimeout int    // hours, 0..168
	maxSessions int    // 1..4
}

func (s httpConfigState) toModel() switches.ManagementWeb {
	return switches.ManagementWeb{
		IdleTimeoutMinutes:    s.softTimeout,
		MinIdleTimeoutMinutes: 1,
		MaxIdleTimeoutMinutes: maxGS324TSoftToMin,
		DisableSupported:      true,
	}
}

func (s httpConfigState) sameConfig(other httpConfigState) bool {
	return s.admin == other.admin &&
		s.softTimeout == other.softTimeout &&
		s.hardTimeout == other.hardTimeout &&
		s.maxSessions == other.maxSessions
}

func validateManagementWebIntent(intent switches.ManagementWebIntent) error {
	if err := intent.Validate(); err != nil {
		return err
	}
	want := *intent.IdleTimeoutMinutes
	if want < 0 || want > maxGS324TSoftToMin {
		return fmt.Errorf("%w: NETGEAR HTTP idle timeout must be 0-%d minutes",
			switches.ErrInvalidRequest, maxGS324TSoftToMin)
	}
	return nil
}

func parseHTTPConfigPage(page *goquery.Document) (httpConfigState, error) {
	form := page.Find(`form[action="/httpConfiguration_rw.html"]`)
	if form.Length() != 1 {
		return httpConfigState{}, errors.New("NETGEAR HTTP configuration form not found")
	}
	token, err := csrfToken(form)
	if err != nil {
		return httpConfigState{}, err
	}
	softRaw, ok := form.Find(`input[name="httpSoftTimeout"]`).Attr("value")
	if !ok {
		return httpConfigState{}, errors.New("NETGEAR HTTP soft timeout field not found")
	}
	soft, err := strconv.Atoi(strings.TrimSpace(softRaw))
	if err != nil || soft < 0 || soft > maxGS324TSoftToMin {
		return httpConfigState{}, errors.New("NETGEAR reported an out-of-range HTTP soft timeout")
	}
	hardRaw, ok := form.Find(`input[name="httpHardTimeout"]`).Attr("value")
	if !ok {
		return httpConfigState{}, errors.New("NETGEAR HTTP hard timeout field not found")
	}
	hard, err := strconv.Atoi(strings.TrimSpace(hardRaw))
	if err != nil || hard < 0 || hard > 168 {
		return httpConfigState{}, errors.New("NETGEAR reported an out-of-range HTTP hard timeout")
	}
	maxRaw, ok := form.Find(`input[name="httpMaxSessions"]`).Attr("value")
	if !ok {
		return httpConfigState{}, errors.New("NETGEAR HTTP max sessions field not found")
	}
	maxSess, err := strconv.Atoi(strings.TrimSpace(maxRaw))
	if err != nil || maxSess < 1 || maxSess > 4 {
		return httpConfigState{}, errors.New("NETGEAR reported an out-of-range HTTP max sessions value")
	}
	// Stock HTML emits both radios with checked; the last checked radio reflects active Enable/Disable.
	admin := "Enable"
	form.Find(`input[name="httpAdmin"]`).Each(func(_ int, sel *goquery.Selection) {
		if _, checked := sel.Attr("checked"); checked {
			if v, ok := sel.Attr("value"); ok && (v == "Enable" || v == "Disable") {
				admin = v
			}
		}
	})
	return httpConfigState{
		token:       token,
		admin:       admin,
		softTimeout: soft,
		hardTimeout: hard,
		maxSessions: maxSess,
	}, nil
}

func (d *device) readHTTPConfig(ctx context.Context) (httpConfigState, error) {
	page, err := d.page(ctx, "Read web access", httpConfigPath, loginPath, nil)
	if err != nil {
		return httpConfigState{}, err
	}
	return parseHTTPConfigPage(page)
}

func (d *device) ManagementWeb(ctx context.Context) (switches.ManagementWeb, error) {
	st, err := d.readHTTPConfig(ctx)
	if err != nil {
		return switches.ManagementWeb{}, err
	}
	return st.toModel(), nil
}

func (d *device) MutateManagementWeb(ctx context.Context, intent switches.ManagementWebIntent, apply bool) (switches.Result, error) {
	if d.serial == "" {
		return switches.Result{}, switches.ErrUnsupported
	}
	if err := validateManagementWebIntent(intent); err != nil {
		return switches.Result{}, err
	}
	serial, err := d.writeIdentity(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if apply {
		lock, err := lockWrite(serial)
		if err != nil {
			return switches.Result{}, err
		}
		defer lock.Close()
		current, err := d.writeIdentity(ctx)
		if err != nil {
			return switches.Result{}, err
		}
		if current != serial {
			return switches.Result{}, fmt.Errorf("%w: NETGEAR serial changed", switches.ErrConflict)
		}
	}
	before, err := d.readHTTPConfig(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	beforeModel := before.toModel()
	if intent.Expected != nil && beforeModel != *intent.Expected {
		return switches.Result{}, fmt.Errorf("%w: NETGEAR HTTP configuration changed", switches.ErrConflict)
	}
	afterModel := intent.Overlay(beforeModel)
	result := switches.Result{
		Changed: beforeModel != afterModel,
		Before:  beforeModel,
		After:   afterModel,
	}
	if !apply || !result.Changed {
		return result, nil
	}
	if err := d.writeHTTPConfig(ctx, before, afterModel); err != nil {
		return switches.Result{}, err
	}
	return result, nil
}

// applyManagementWebLocked revalidates the live HTTP configuration and writes
// one management_web step while the caller already holds lockWrite(serial).
func (d *device) applyManagementWebLocked(ctx context.Context, expected *httpConfigState, intent switches.ManagementWebIntent) (switches.Result, error) {
	if d.serial == "" {
		return switches.Result{}, switches.ErrUnsupported
	}
	if err := validateManagementWebIntent(intent); err != nil {
		return switches.Result{}, err
	}
	before, err := d.readHTTPConfig(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if expected != nil && !before.sameConfig(*expected) {
		return switches.Result{}, fmt.Errorf("%w: NETGEAR HTTP configuration changed before apply", switches.ErrConflict)
	}
	beforeModel := before.toModel()
	if intent.Expected != nil && beforeModel != *intent.Expected {
		return switches.Result{}, fmt.Errorf("%w: NETGEAR HTTP configuration changed", switches.ErrConflict)
	}
	afterModel := intent.Overlay(beforeModel)
	if beforeModel == afterModel {
		return switches.Result{}, fmt.Errorf("%w: NETGEAR HTTP configuration changed before apply", switches.ErrConflict)
	}
	if err := d.writeHTTPConfig(ctx, before, afterModel); err != nil {
		return switches.Result{}, err
	}
	return switches.Result{
		Changed: true,
		Before:  beforeModel,
		After:   afterModel,
	}, nil
}

func (d *device) writeHTTPConfig(ctx context.Context, before httpConfigState, after switches.ManagementWeb) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	form := url.Values{
		"CSRFToken":       {before.token},
		"httpAdmin":       {before.admin},
		"httpSoftTimeout": {strconv.Itoa(after.IdleTimeoutMinutes)},
		"httpHardTimeout": {strconv.Itoa(before.hardTimeout)},
		"httpMaxSessions": {strconv.Itoa(before.maxSessions)},
		"submt":           {"16"},
		"cncel":           {""},
		"err_flag":        {"0"},
		"err_msg":         {""},
	}
	_, writeErr := d.postChange(ctx, "Apply web access", httpConfigWritePath, httpConfigPath, form)
	actual, readErr := d.readHTTPConfig(ctx)
	if writeErr != nil || readErr != nil ||
		actual.softTimeout != after.IdleTimeoutMinutes ||
		actual.hardTimeout != before.hardTimeout ||
		actual.maxSessions != before.maxSessions ||
		actual.admin != before.admin {
		return fmt.Errorf("%w: could not verify NETGEAR HTTP configuration after apply", switches.ErrApplyUncertain)
	}
	return nil
}
