package trendnetrpc

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

type nativeFirmwareBoot struct {
	Current number  `json:"fwActualBootImageId"`
	Next    number  `json:"fwNextBootImageId"`
	Status  *number `json:"fwDlOperStatus"`
}

func (s *session) readNativeFirmwareBoot(ctx context.Context) (nativeFirmwareBoot, error) {
	var state nativeFirmwareBoot
	if err := s.get(ctx, "sysFW", &state); err != nil {
		return state, err
	}
	if state.Current < 1 || state.Current > 2 || state.Next < 1 || state.Next > 2 {
		return state, errors.New("unrecognized TRENDnet firmware image selector")
	}
	return state, nil
}

func (s *session) readFirmwareBoot(ctx context.Context) (switches.FirmwareBoot, *number, error) {
	state, err := s.readNativeFirmwareBoot(ctx)
	if err != nil {
		return switches.FirmwareBoot{}, nil, err
	}
	var rows []struct {
		Index   *number `json:"fwInfoImageID"`
		Version *string `json:"fwInfoVersion"`
	}
	if err := s.get(ctx, "fwInfoEntry", &rows); err != nil {
		return switches.FirmwareBoot{}, nil, err
	}
	if len(rows) != 2 {
		return switches.FirmwareBoot{}, nil, errors.New("unrecognized TRENDnet firmware inventory")
	}
	images := make([]switches.FirmwareImage, 2)
	for i, row := range rows {
		// The stock UI reports the two images in native order. If an
		// index is present, require it to agree with that order.
		id := number(i + 1)
		if row.Index != nil && *row.Index != id || row.Version == nil {
			return switches.FirmwareBoot{}, nil, errors.New("unrecognized TRENDnet firmware inventory row")
		}
		version := strings.TrimSpace(*row.Version)
		switch version {
		case "-", "--", "N/A", "0.00.000":
			version = ""
		}
		if (id == state.Current || id == state.Next) && version == "" {
			return switches.FirmwareBoot{}, nil, errors.New("TRENDnet reports an empty active firmware image")
		}
		images[i] = switches.FirmwareImage{ID: fmt.Sprintf("image%d", id), Version: version}
	}
	return switches.FirmwareBoot{
		Images: images, Current: fmt.Sprintf("image%d", state.Current), NextBoot: fmt.Sprintf("image%d", state.Next),
	}, state.Status, nil
}

func (c *Client) FirmwareBoot(ctx context.Context) (switches.FirmwareBoot, error) {
	if c.verifiedOnly || webmgmt.VerifiedOnly(ctx) {
		return switches.FirmwareBoot{}, ErrUnsupportedProfile
	}
	return readQualified(ctx, c, func(s *session) (switches.FirmwareBoot, error) {
		if !s.dualBoot {
			return switches.FirmwareBoot{}, ErrUnsupportedProfile
		}
		state, _, err := s.readFirmwareBoot(ctx)
		return state, err
	})
}

func (c *Client) SelectFirmwareBoot(ctx context.Context, intent *switches.BootSelection, action string, apply bool) (switches.Result, error) {
	if c.verifiedOnly || webmgmt.VerifiedOnly(ctx) {
		return switches.Result{}, ErrUnsupportedProfile
	}
	if err := intent.Validate(action, "image"); err != nil {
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
		before, status, err := s.readFirmwareBoot(ctx)
		if err != nil {
			return err
		}
		desired := before
		desired.NextBoot = intent.NextBoot
		result = switches.Result{Before: before, After: desired, Changed: before.NextBoot != desired.NextBoot}
		if !result.Changed {
			return nil
		}
		index, target := "1", before.Images[0]
		if intent.NextBoot == "image2" {
			index, target = "2", before.Images[1]
		}
		if target.Version == "" {
			return fmt.Errorf("%w: %s has no installed firmware", ErrConflict, target.ID)
		}
		config, err := s.readConfigBoot(ctx)
		if err != nil {
			return err
		}
		if err := checkBootTransfer(config.Status, status); err != nil {
			return err
		}
		if !apply {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := s.rpc(ctx, "Select boot image", "CommonSet", map[string]string{"Template": "sysFW", "fwNextBootImageId": index}, nil); err != nil {
			return attempted(err)
		}
		actual, _, err := s.readFirmwareBoot(ctx)
		if err != nil {
			return attempted(err)
		}
		if !reflect.DeepEqual(actual, desired) {
			return attempted(errors.New("TRENDnet next-boot firmware image did not match the selection"))
		}
		configAfter, err := s.readConfigBoot(ctx)
		if err != nil {
			return attempted(err)
		}
		if configAfter.Current != config.Current || configAfter.Next != config.Next {
			return attempted(errors.New("TRENDnet configuration slot changed during firmware selection"))
		}
		result.After = actual
		return nil
	})
	if err != nil {
		return switches.Result{}, err
	}
	return result, nil
}
