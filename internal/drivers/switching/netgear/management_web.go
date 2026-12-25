package netgear

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"

	"github.com/cavanaug/switchctl/internal/switches"
)

const httpAccessCommand = "access_http"

type httpAccessState struct {
	admin      int
	softTo     int
	softToMin  int
	softToMax  int
	hardTo     int
	hardToMin  int
	hardToMax  int
	maxSess    int
	maxSessMin int
	maxSessMax int
}

func (s httpAccessState) toModel() switches.ManagementWeb {
	minPositive := s.softToMin
	if minPositive == 0 {
		minPositive = 1
	}
	return switches.ManagementWeb{
		IdleTimeoutMinutes:    s.softTo,
		MinIdleTimeoutMinutes: minPositive,
		MaxIdleTimeoutMinutes: s.softToMax,
		DisableSupported:      s.softToMin == 0,
	}
}

func (s httpAccessState) form() url.Values {
	return url.Values{
		"admin":   {strconv.Itoa(s.admin)},
		"softTo":  {strconv.Itoa(s.softTo)},
		"hardTo":  {strconv.Itoa(s.hardTo)},
		"maxSess": {strconv.Itoa(s.maxSess)},
	}
}

func (d *device) readHTTPAccess(ctx context.Context) (httpAccessState, error) {
	var row struct {
		Admin      *int `json:"admin"`
		SoftTo     *int `json:"softTo"`
		SoftToMin  *int `json:"softTo_min"`
		SoftToMax  *int `json:"softTo_max"`
		HardTo     *int `json:"hardTo"`
		HardToMin  *int `json:"hardTo_min"`
		HardToMax  *int `json:"hardTo_max"`
		MaxSess    *int `json:"maxSess"`
		MaxSessMin *int `json:"maxSess_min"`
		MaxSessMax *int `json:"maxSess_max"`
	}
	if err := d.get(ctx, httpAccessCommand, &row); err != nil {
		return httpAccessState{}, err
	}
	if !enumValue(row.Admin, 2) || row.SoftTo == nil || row.SoftToMin == nil || row.SoftToMax == nil ||
		row.HardTo == nil || row.MaxSess == nil {
		return httpAccessState{}, errors.New("NETGEAR did not report complete HTTP session settings")
	}
	if *row.SoftToMin < 0 || *row.SoftToMax <= 0 || *row.SoftToMin > *row.SoftToMax ||
		*row.SoftTo < *row.SoftToMin || *row.SoftTo > *row.SoftToMax {
		return httpAccessState{}, errors.New("NETGEAR reported an out-of-range HTTP session timeout")
	}
	st := httpAccessState{
		admin:     *row.Admin,
		softTo:    *row.SoftTo,
		softToMin: *row.SoftToMin,
		softToMax: *row.SoftToMax,
		hardTo:    *row.HardTo,
		maxSess:   *row.MaxSess,
	}
	if row.HardToMin != nil {
		st.hardToMin = *row.HardToMin
	}
	if row.HardToMax != nil {
		st.hardToMax = *row.HardToMax
	}
	if row.MaxSessMin != nil {
		st.maxSessMin = *row.MaxSessMin
	}
	if row.MaxSessMax != nil {
		st.maxSessMax = *row.MaxSessMax
	}
	return st, nil
}

func (d *device) ManagementWeb(ctx context.Context) (switches.ManagementWeb, error) {
	st, err := d.readHTTPAccess(ctx)
	if err != nil {
		return switches.ManagementWeb{}, err
	}
	return st.toModel(), nil
}

func (d *device) MutateManagementWeb(ctx context.Context, intent switches.ManagementWebIntent, apply bool) (switches.Result, error) {
	if d.verifiedOnly || d.serial == "" {
		return switches.Result{}, switches.ErrUnsupported
	}
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	return d.withConfigurationSession(ctx, apply, func(token string) (switches.Result, error) {
		before, err := d.readHTTPAccess(ctx)
		if err != nil {
			return switches.Result{}, err
		}
		beforeModel := before.toModel()
		if intent.Expected != nil && beforeModel != *intent.Expected {
			return switches.Result{}, fmt.Errorf("%w: NETGEAR HTTP session settings changed", switches.ErrConflict)
		}
		want := *intent.IdleTimeoutMinutes
		if want == 0 && !beforeModel.DisableSupported {
			return switches.Result{}, fmt.Errorf("%w: NETGEAR HTTP idle timeout cannot be disabled (range %d-%d minutes)",
				switches.ErrUnsupported, beforeModel.MinIdleTimeoutMinutes, beforeModel.MaxIdleTimeoutMinutes)
		}
		if want < before.softToMin || want > before.softToMax {
			return switches.Result{}, fmt.Errorf("%w: NETGEAR HTTP idle timeout must be %d-%d minutes",
				switches.ErrInvalidRequest, before.softToMin, before.softToMax)
		}
		desired := before
		desired.softTo = want
		afterModel := intent.Overlay(beforeModel)
		result := switches.Result{
			Changed: beforeModel != afterModel,
			Before:  beforeModel,
			After:   afterModel,
		}
		if !apply || !result.Changed {
			return result, nil
		}
		if !validFormToken(token) {
			return switches.Result{}, errors.New("NETGEAR did not issue an HTTP configuration form token")
		}
		if err := ctx.Err(); err != nil {
			return switches.Result{}, err
		}
		var ack struct{ Status string }
		writeErr := d.postForm(ctx, httpAccessCommand, desired.form().Encode(), token, &ack)
		actual, readErr := d.readHTTPAccess(ctx)
		if writeErr != nil || ack.Status != "ok" || readErr != nil ||
			actual.softTo != desired.softTo || actual.admin != desired.admin ||
			actual.hardTo != desired.hardTo || actual.maxSess != desired.maxSess {
			return switches.Result{}, fmt.Errorf("%w: could not verify NETGEAR HTTP session settings", switches.ErrApplyUncertain)
		}
		return result, nil
	})
}
