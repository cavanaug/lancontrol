package trendnetrpc

import (
	"context"
	"errors"
	"fmt"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const dualBootLoader = "2.00.001"

type nativeConfigBoot struct {
	Current number  `json:"configCurrStartUpConfigID"`
	Next    number  `json:"configStartUpConfigID"`
	Status  *number `json:"configOperStatus"`
}

func (s *session) readConfigBoot(ctx context.Context) (nativeConfigBoot, error) {
	var state nativeConfigBoot
	if err := s.get(ctx, "sysConfig", &state); err != nil {
		return state, err
	}
	if state.Current < 1 || state.Current > 2 || state.Next < 1 || state.Next > 2 {
		return state, errors.New("unrecognized TRENDnet configuration slot")
	}
	return state, nil
}

func (state nativeConfigBoot) public() switches.ConfigurationBoot {
	return switches.ConfigurationBoot{
		Slots: []string{"config1", "config2"}, Current: fmt.Sprintf("config%d", state.Current), NextBoot: fmt.Sprintf("config%d", state.Next),
	}
}

func (c *Client) ConfigurationBoot(ctx context.Context) (switches.ConfigurationBoot, error) {
	if c.verifiedOnly || webmgmt.VerifiedOnly(ctx) {
		return switches.ConfigurationBoot{}, ErrUnsupportedProfile
	}
	return readQualified(ctx, c, func(s *session) (switches.ConfigurationBoot, error) {
		if !s.dualBoot {
			return switches.ConfigurationBoot{}, ErrUnsupportedProfile
		}
		state, err := s.readConfigBoot(ctx)
		if err != nil {
			return switches.ConfigurationBoot{}, err
		}
		return state.public(), nil
	})
}

func (c *Client) SelectConfigurationBoot(ctx context.Context, intent *switches.BootSelection, action string, apply bool) (switches.Result, error) {
	if c.verifiedOnly || webmgmt.VerifiedOnly(ctx) {
		return switches.Result{}, ErrUnsupportedProfile
	}
	if err := intent.Validate(action, "config"); err != nil {
		return switches.Result{}, err
	}
	var result switches.Result
	err := c.withWriteSession(ctx, apply, func(s *session) error {
		if !s.dualBoot {
			return ErrUnsupportedProfile
		}
		if err := s.qualifyWriteUI(ctx); err != nil {
			return err
		}
		before, err := s.readConfigBoot(ctx)
		if err != nil {
			return err
		}
		desired := before
		desired.Next = 1
		if intent.NextBoot == "config2" {
			desired.Next = 2
		}
		result = switches.Result{Before: before.public(), After: desired.public(), Changed: before.Next != desired.Next}
		if !result.Changed {
			return nil
		}
		firmware, err := s.readNativeFirmwareBoot(ctx)
		if err != nil {
			return err
		}
		if err := checkBootTransfer(before.Status, firmware.Status); err != nil {
			return err
		}
		if !apply {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := s.rpc(ctx, "Select boot config", "CommonSet", map[string]string{
			"Template": "sysConfig", "configStartUpConfigID": fmt.Sprint(desired.Next),
		}, nil); err != nil {
			return attempted(err)
		}
		actual, err := s.readConfigBoot(ctx)
		if err != nil {
			return attempted(err)
		}
		if actual.Current != before.Current || actual.Next != desired.Next {
			return attempted(errors.New("TRENDnet next-boot configuration slot did not match the selection"))
		}
		firmwareAfter, err := s.readNativeFirmwareBoot(ctx)
		if err != nil {
			return attempted(err)
		}
		if firmwareAfter.Current != firmware.Current || firmwareAfter.Next != firmware.Next {
			return attempted(errors.New("TRENDnet firmware selection changed during configuration slot selection"))
		}
		result.After = actual.public()
		return nil
	})
	if err != nil {
		return switches.Result{}, err
	}
	return result, nil
}

// The stock maintenance UI blocks transfers when either subsystem reports
// a transfer in progress. Apply the same guard to boot selectors.
func checkBootTransfer(config, firmware *number) error {
	if config == nil || *config < 0 || *config > 2 || firmware == nil || *firmware < 0 || *firmware > 2 {
		return fmt.Errorf("%w: TRENDnet firmware or configuration transfer is active or unknown", ErrConflict)
	}
	return nil
}
