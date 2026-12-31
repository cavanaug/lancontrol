package trendnetrpc

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func (c *Client) MutateLLDP(ctx context.Context, intent switches.LLDPIntent, apply bool) (switches.Result, error) {
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	if intent.Enabled == nil || intent.AdvertisementIntervalSeconds != nil || intent.HoldMultiplier != nil {
		return switches.Result{}, &switches.WriteUnavailableError{
			Reason: "field_unsupported", Message: "The TRENDnet RPC profile can change global LLDP enablement only.",
		}
	}
	var result switches.Result
	err := c.withWriteSession(ctx, apply, func(s *session) error {
		if !s.dualBoot {
			return switches.UnqualifiedWriter("LLDP")
		}
		if err := s.qualifyLayer2Chunk(ctx, lldpSettingsChunk); err != nil {
			if errors.Is(err, ErrUnsupportedProfile) {
				return switches.UnqualifiedWriter("LLDP")
			}
			return err
		}
		before, err := s.lldpConfig(ctx)
		if errors.Is(err, errIncompleteLLDP) {
			return &switches.ConflictError{Reason: "lldp_settings_incomplete", Message: err.Error()}
		}
		if err != nil {
			return err
		}
		if intent.Expected != nil && before != *intent.Expected {
			return &switches.ConflictError{Reason: switches.ConflictStateChanged, Message: "LLDP configuration changed; abort and restage."}
		}
		after := intent.Overlay(before)
		result = switches.Result{Before: before, After: after, Changed: before != after}
		if !result.Changed {
			return nil
		}
		ports, err := s.lldpPortSettings(ctx)
		if err != nil || !apply {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		status := "2"
		if after.Enabled {
			status = "1"
		}
		fields := map[string]string{"Template": "lldpSystem", "lldpSysStatus": status}
		if err := s.rpc(ctx, "Apply LLDP config", "CommonSet", fields, nil); err != nil {
			return attempted(err)
		}
		actual, err := s.lldpConfig(ctx)
		if err != nil {
			return attempted(err)
		}
		readback, err := s.lldpPortSettings(ctx)
		if err != nil {
			return attempted(err)
		}
		if actual != after || !slices.Equal(ports, readback) {
			return attempted(errors.New("TRENDnet LLDP enablement, timers, or port settings did not match the expected state"))
		}
		return nil
	})
	return result, err
}

type lldpPortSetting struct {
	Index   number `json:"lldpPortConfigPortNum"`
	Subtype string `json:"lldpPortConfigSubtype"`
	Admin   string `json:"lldpPortConfigAdminStatus"`
	TLVMask string `json:"lldpPortConfigTLVsTxEnable"`
}

func (s *session) lldpPortSettings(ctx context.Context) ([]lldpPortSetting, error) {
	var rows []lldpPortSetting
	if err := s.get(ctx, "lldpPortConfigEntry", &rows); err != nil {
		return nil, err
	}
	if len(rows) != s.profile.ports {
		return nil, &switches.ConflictError{
			Reason: "lldp_port_settings_incomplete", Message: "The TRENDnet LLDP configuration did not report every physical port.",
		}
	}
	ports := make([]lldpPortSetting, s.profile.ports)
	for _, row := range rows {
		index := int(row.Index)
		_, adminOK := rstpNumber(row.Admin, 1, 4)
		mask, err := hex.DecodeString(row.TLVMask)
		if !s.profile.validPort(index) || ports[index-1].Index != 0 ||
			row.Subtype != "1" || !adminOK || err != nil || len(mask) == 0 {
			return nil, &switches.ConflictError{
				Reason: "lldp_port_settings_incomplete", Message: fmt.Sprintf("The TRENDnet LLDP settings for port %d are invalid or incomplete.", index),
			}
		}
		ports[index-1] = row
	}
	return ports, nil
}
