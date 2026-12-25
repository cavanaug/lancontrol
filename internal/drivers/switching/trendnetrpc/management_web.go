package trendnetrpc

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/cavanaug/switchctl/internal/switches"
	"github.com/cavanaug/switchctl/internal/transport/webmgmt"
)

const (
	webTimeoutChunk  = `"chunk-ceb5bd12":"42f28b78"`
	webTimeoutAsset  = "/static/js/chunk-ceb5bd12.42f28b78.js"
	webTimeoutDigest = "fe60926479af7d22daddad34857807a109926afc2b5444db2145012060117e56"
	minWebTimeoutMin = 3
	maxWebTimeoutMin = 60
)

func (s *session) checkManagementWebUI(ctx context.Context, page []byte) error {
	if !s.hasMultiGigLayer2() || !bytes.Contains(page, []byte(webTimeoutChunk)) {
		return ErrUnsupportedProfile
	}
	asset, err := s.client.request(ctx, webTimeoutAsset, "", "")
	if err != nil {
		return err
	}
	if fmt.Sprintf("%x", sha256.Sum256(asset)) != webTimeoutDigest {
		return fmt.Errorf("%w: unqualified TRENDnet web idle timeout UI", ErrUnsupportedProfile)
	}
	return nil
}

func (s *session) readManagementWeb(ctx context.Context) (switches.ManagementWeb, error) {
	if !s.hasMultiGigLayer2() {
		return switches.ManagementWeb{}, ErrUnsupportedProfile
	}
	var ctrl struct {
		Timeout string `json:"systemWebAutoTimeoutInterval"`
	}
	if err := s.get(ctx, "sysSystemCtrl", &ctrl); err != nil {
		return switches.ManagementWeb{}, err
	}
	minutes, err := strconv.Atoi(strings.TrimSpace(ctrl.Timeout))
	if err != nil || minutes < minWebTimeoutMin || minutes > maxWebTimeoutMin {
		return switches.ManagementWeb{}, errors.New("TRENDnet reported an invalid web idle timeout")
	}
	return switches.ManagementWeb{
		IdleTimeoutMinutes:    minutes,
		MinIdleTimeoutMinutes: minWebTimeoutMin,
		MaxIdleTimeoutMinutes: maxWebTimeoutMin,
		DisableSupported:      false,
	}, nil
}

func (c *Client) ManagementWeb(ctx context.Context) (switches.ManagementWeb, error) {
	return readQualified(ctx, c, func(s *session) (switches.ManagementWeb, error) {
		return s.readManagementWeb(ctx)
	})
}

func (c *Client) MutateManagementWeb(ctx context.Context, intent switches.ManagementWebIntent, apply bool) (switches.Result, error) {
	if c.verifiedOnly || c.managementWebMAC == "" || webmgmt.VerifiedOnly(ctx) {
		return switches.Result{}, ErrUnsupportedProfile
	}
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	want := *intent.IdleTimeoutMinutes
	if want == 0 {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet web idle timeout cannot be disabled (range %d-%d minutes)",
			switches.ErrUnsupported, minWebTimeoutMin, maxWebTimeoutMin)
	}
	if want < minWebTimeoutMin || want > maxWebTimeoutMin {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet web idle timeout must be %d-%d minutes",
			ErrInvalidIntent, minWebTimeoutMin, maxWebTimeoutMin)
	}
	var result switches.Result
	err := c.withWriteSession(ctx, apply, func(s *session) error {
		page, err := s.webUIPage(ctx)
		if err != nil {
			return err
		}
		if err := s.checkManagementWebUI(ctx, page); err != nil {
			return err
		}
		result, err = s.mutateManagementWeb(ctx, intent, apply)
		return err
	})
	return result, err
}

func (s *session) mutateManagementWeb(ctx context.Context, intent switches.ManagementWebIntent, apply bool) (switches.Result, error) {
	mac, err := s.systemBaseMAC(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if mac == "" || mac != s.client.managementWebMAC {
		return switches.Result{}, fmt.Errorf("%w: could not verify TRENDnet base MAC for web idle timeout", ErrConflict)
	}
	before, err := s.readManagementWeb(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if intent.Expected != nil && before != *intent.Expected {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet web idle timeout changed", ErrConflict)
	}
	after := intent.Overlay(before)
	result := switches.Result{Changed: before != after, Before: before, After: after}
	if !apply || !result.Changed {
		return result, nil
	}
	if err := ctx.Err(); err != nil {
		return switches.Result{}, err
	}
	fields := map[string]any{
		"FuncName":                     "UserInterfaceSet",
		"systemWebAutoTimeoutInterval": strconv.Itoa(after.IdleTimeoutMinutes),
	}
	if err := s.rpc(ctx, "BatchPost", []any{fields}, nil); err != nil {
		return switches.Result{}, attempted(err)
	}
	actual, err := s.readManagementWeb(ctx)
	if err != nil {
		return switches.Result{}, attempted(err)
	}
	if actual != after {
		return switches.Result{}, attempted(errors.New("running TRENDnet web idle timeout does not match the requested change"))
	}
	return result, nil
}
