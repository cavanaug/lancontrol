package trendnetrpc

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"reflect"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const (
	ntpAsset       = "/static/js/chunk-1467741d.bcb9ec04.js"
	ntpAssetDigest = "8ed271668ee051ba7aca8148d10f922c255f01fe8092ec538bc41c90229b61d1"
)

func (s *session) supportsNTPUI() bool {
	// These models ship the same 1.00.003 stock firmware archive. Require
	// the exact System Time asset before using the TEG-3182WS draft.
	return s.dualBoot || s.profile.model == "TEG-3182WS"
}

func (s *session) qualifyNTPUI(ctx context.Context) error {
	if !s.supportsNTPUI() {
		return ErrUnsupportedProfile
	}
	page, err := s.webUIPage(ctx)
	if err != nil {
		return err
	}
	return s.checkNTPUI(ctx, page)
}

func (s *session) checkNTPUI(ctx context.Context, page []byte) error {
	if !bytes.Contains(page, []byte(`"chunk-1467741d":"bcb9ec04"`)) {
		return ErrUnsupportedProfile
	}
	asset, err := s.client.request(ctx, "Check NTP write support", ntpAsset, "", "")
	if err != nil {
		return err
	}
	if fmt.Sprintf("%x", sha256.Sum256(asset)) != ntpAssetDigest {
		return fmt.Errorf("%w: unqualified TRENDnet System Time UI", ErrUnsupportedProfile)
	}
	return nil
}

func planNTPServerEdit(before switches.NTPConfig, intent switches.NTPIntent) (switches.Result, error) {
	if intent.Mode != "" {
		if len(intent.Servers) != 0 {
			return switches.Result{}, switches.NTPPrerequisite("Configure the SNTP peers in Local Time before activating SNTP on this TRENDnet profile.")
		}
		if before.Mode != "local" && before.Mode != "unicast" {
			return switches.Result{}, switches.NTPClockMode("Switch to Local Time in the native UI before activating SNTP.")
		}
		return intent.PlanActivation(before, len(before.Servers) != 0 && before.Servers[0].Role == "primary")
	}
	role := "primary"
	if len(before.Servers) > 0 && before.Servers[0].Role == role {
		role = "secondary"
	}
	if server := intent.Add; server != nil && (server.Port != 0 || server.Priority != 0 || server.Version != 0) {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet does not support per-server port, priority or version", ErrInvalidIntent)
	}
	result, err := intent.Plan(before, switches.NTPServer{Role: role}, 2)
	if err != nil || !result.Changed {
		return result, err
	}
	if before.Mode != "local" {
		return switches.Result{}, switches.NTPClockMode("This TRENDnet profile requires Local Time for changes to SNTP peers.")
	}
	after := result.After.(switches.NTPConfig)
	if len(after.Servers) == 1 && after.Servers[0].Role != "primary" ||
		len(after.Servers) == 2 && (after.Servers[0].Role != "primary" || after.Servers[1].Role != "secondary") {
		if len(after.Servers) != 0 && after.Servers[0].Role != "primary" {
			return switches.Result{}, switches.NTPPrimaryRequired()
		}
		return switches.Result{}, switches.NTPPrerequisite("The primary SNTP slot is already occupied.")
	}
	return result, nil
}

func (c *Client) MutateNTP(ctx context.Context, intent switches.NTPIntent, apply bool) (switches.Result, error) {
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	var result switches.Result
	err := c.withWriteSession(ctx, apply, func(s *session) error {
		if (c.verifiedOnly || webmgmt.VerifiedOnly(ctx)) && !s.dualBoot {
			return switches.NTPUnqualified()
		}
		if err := s.qualifyNTPUI(ctx); err != nil {
			if errors.Is(err, ErrUnsupportedProfile) {
				return switches.NTPUnqualified()
			}
			return err
		}
		var err error
		result, err = s.mutateNTP(ctx, intent, apply)
		return err
	})
	return result, err
}

func (s *session) mutateNTP(ctx context.Context, intent switches.NTPIntent, apply bool) (switches.Result, error) {
	mac, err := s.systemBaseMAC(ctx)
	if err != nil || mac == "" {
		return switches.Result{}, fmt.Errorf("%w: could not verify TRENDnet base MAC", ErrConflict)
	}
	var timezone map[string]string
	if err := s.get(ctx, "sntpTzDSTGroup", &timezone); err != nil {
		return switches.Result{}, err
	}
	before, rows, err := s.readNTPState(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if timezone["sntpTimeZone"] == "" || timezone["sntpDSTStatus"] == "" || before.PollIntervalSeconds == 0 {
		return switches.Result{}, switches.NTPPrerequisite("The TRENDnet System Time form did not report timezone, DST, or polling settings.")
	}
	result, err := planNTPServerEdit(before, intent)
	if err != nil || !result.Changed || !apply {
		return result, err
	}
	after := result.After.(switches.NTPConfig)
	if err := ctx.Err(); err != nil {
		return switches.Result{}, err
	}
	var params map[string]any
	description := "Apply NTP server"
	if intent.Mode != "" {
		description = "Apply NTP mode"
		params = map[string]any{
			"FuncName": "SntpGeneralGroup_Set", "sntpStatus": "1",
			"sntpPollInterval": strconv.Itoa(before.PollIntervalSeconds / 60),
		}
	} else {
		params = ntpServerEditPayload(intent, after, rows)
	}
	if params == nil {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet NTP server disappeared", ErrConflict)
	}
	if err := s.rpc(ctx, description, "BatchPost", []map[string]any{params}, nil); err != nil {
		return result, attempted(err)
	}
	actual, err := s.readNTP(ctx)
	if err != nil {
		return result, attempted(err)
	}
	var actualTimezone map[string]string
	if err := s.get(ctx, "sntpTzDSTGroup", &actualTimezone); err != nil {
		return result, attempted(err)
	}
	actualMAC, err := s.systemBaseMAC(ctx)
	if err != nil || actualMAC != mac || !actual.SameConfiguration(after) || !reflect.DeepEqual(timezone, actualTimezone) {
		return result, attempted(errors.New("could not verify TRENDnet SNTP changes and preserved time settings"))
	}
	return result, nil
}

func ntpServerEditPayload(intent switches.NTPIntent, after switches.NTPConfig, rows []nativeNTPServer) map[string]any {
	if intent.Add == nil {
		for _, row := range rows {
			if switches.NTPHostKey(row.host()) == switches.NTPHostKey(intent.Remove) {
				return map[string]any{
					"FuncName": "SNTPSvr_Del", "sntpServerAddrType": strconv.Itoa(int(row.AddrType)), "sntpServerAddr": row.Address,
				}
			}
		}
		return nil
	}
	server := after.Servers[len(after.Servers)-1]
	role := 1
	if server.Role == "secondary" {
		role = 2
	}
	kind := 3
	var address string
	if addr, err := netip.ParseAddr(server.Host); err == nil {
		kind = 1
		if addr.Is6() {
			kind = 2
		}
		address = hex.EncodeToString(addr.AsSlice())
	} else {
		var encoded strings.Builder
		for i, ch := range []byte(server.Host) {
			if i != 0 {
				encoded.WriteByte(':')
			}
			fmt.Fprintf(&encoded, "%02x", ch)
		}
		address = encoded.String()
	}
	return map[string]any{
		"FuncName": "SNTPSvr_Add", "sntpServerType": role, "sntpServerAddrType": kind, "sntpServerAddr": address,
	}
}
