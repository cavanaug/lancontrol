package trendnetrpc

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"time"

	"github.com/cavanaug/switchctl/internal/switches"
)

type startupSaveState struct {
	nativeConfigBoot
	Target number `json:"configOperConfigID"`
}

func (s *session) readStartupSaveState(ctx context.Context) (startupSaveState, error) {
	var state startupSaveState
	if err := s.get(ctx, "sysConfig", &state); err != nil {
		return state, err
	}
	if state.Current < 1 || state.Current > 2 || state.Current != state.Next {
		return state, fmt.Errorf("%w: TRENDnet current and next configuration slots must match for startup save", ErrConflict)
	}
	return state, nil
}

// StartupSaveAvailable reports whether discovery qualified the chassis and
// stock save UI independently of the boot selector capabilities.
func (c *Client) StartupSaveAvailable() bool { return c.startupSaveMAC != "" }

func (c *Client) SaveStartup(ctx context.Context) (switches.StartupSaveResult, error) {
	var result switches.StartupSaveResult
	err := c.withWriteSession(ctx, true, func(s *session) error {
		slot, err := s.saveStartup(ctx)
		if err != nil {
			return err
		}
		result = switches.StartupSaveResult{
			Slot:              fmt.Sprintf("config%d", slot),
			VerifiedResources: []string{"physical_vlan_membership", "physical_port_pvids"},
		}
		return nil
	})
	return result, err
}

func (s *session) saveStartup(ctx context.Context) (number, error) {
	if !s.dualBoot || s.writeMAC == "" {
		return 0, ErrUnsupportedProfile
	}
	if want := s.client.startupSaveMAC; want != "" && want != s.writeMAC {
		return 0, fmt.Errorf("%w: TRENDnet startup save target base MAC changed", ErrConflict)
	}
	if err := s.qualifyWriteUI(ctx); err != nil {
		return 0, err
	}
	before, err := s.readStartupSaveState(ctx)
	if err != nil {
		return 0, err
	}
	if err := s.checkStartupSaveTransfer(ctx, before.Status); err != nil {
		return 0, err
	}
	previous, err := s.readStartupVLANConfig(ctx, before.Next)
	if err != nil {
		return 0, fmt.Errorf("%w: could not qualify TRENDnet startup VLAN/PVID readback: %v", ErrConflict, err)
	}
	expected, err := s.readRunningStartupVLANConfig(ctx)
	if err != nil {
		return 0, err
	}
	ready, err := s.confirmStartupSaveSlot(ctx, before.Next)
	if err != nil {
		return 0, err
	}
	if err := s.checkStartupSaveTransfer(ctx, ready.Status); err != nil {
		return 0, err
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}

	// The stock UI selects the current slot before issuing the asynchronous
	// save. Neither setter is retried, including after a lost response.
	if err := s.rpc(ctx, "CommonSet", map[string]string{
		"Template": "sysConfig", "configOperConfigID": fmt.Sprint(before.Next),
	}, nil); err != nil {
		return 0, attempted(err)
	}
	prepared, err := s.confirmStartupSaveSlot(ctx, before.Next)
	if err != nil {
		return 0, attempted(err)
	}
	if prepared.Target != before.Next {
		return 0, attempted(errors.New("TRENDnet did not confirm the startup save target"))
	}
	if err := s.checkStartupSaveTransfer(ctx, prepared.Status); err != nil {
		return 0, attempted(err)
	}
	if err := s.rpc(ctx, "CommonSet", map[string]string{"Template": "sysConfig", "configOper": "3"}, nil); err != nil {
		return 0, attempted(err)
	}
	if err := s.verifyStartupSave(ctx, prepared, previous, expected); err != nil {
		return 0, attempted(err)
	}
	return before.Next, nil
}

func (s *session) confirmStartupSaveSlot(ctx context.Context, slot number) (startupSaveState, error) {
	state, err := s.readStartupSaveState(ctx)
	if err == nil && state.Next != slot {
		err = fmt.Errorf("%w: TRENDnet configuration slot changed during startup save", ErrConflict)
	}
	return state, err
}

func (s *session) checkStartupSaveTransfer(ctx context.Context, configStatus *number) error {
	firmware, err := s.readNativeFirmwareBoot(ctx)
	if err != nil {
		return err
	}
	return checkBootTransfer(configStatus, firmware.Status)
}

func (s *session) readStartupVLANConfig(ctx context.Context, slot number) (startupVLANConfig, error) {
	image, err := s.client.request(ctx, fmt.Sprintf("/iss%d.conf", slot), url.Values{"Gambit": {s.token}}.Encode(), "")
	if err != nil {
		return startupVLANConfig{}, err
	}
	if err := validateStartupBackup(image, s.profile.model); err != nil {
		return startupVLANConfig{}, err
	}
	return decodeStartupVLANConfig(image)
}

func (s *session) verifyStartupSave(ctx context.Context, prepared startupSaveState, previous, expected startupVLANConfig) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	poll := time.NewTicker(time.Second)
	defer poll.Stop()
	fresh := *prepared.Status != 1
	needsChange := !previous.equal(expected)
	readbackStarted := false
	for {
		state, err := s.confirmStartupSaveSlot(ctx, prepared.Next)
		if err != nil {
			return err
		}
		if state.Status == nil {
			return errors.New("TRENDnet startup save did not report an operation status")
		}
		switch *state.Status {
		case 0, 3, 4:
			// The stock UI also polls this status during backup. Once a
			// download starts, only changed content can establish freshness.
			fresh = !readbackStarted
		case 1:
			if !fresh && !needsChange {
				break
			}
			saved, err := s.readStartupVLANConfig(ctx, prepared.Next)
			if err != nil {
				return err
			}
			readbackStarted = true
			// A previous operation can leave status 1 set. Only a new
			// status transition or changed, verified settings disambiguate it.
			if fresh || needsChange && saved.equal(expected) {
				if !saved.equal(expected) {
					return errors.New("TRENDnet startup VLAN memberships or physical PVIDs did not match running state")
				}
				after, err := s.confirmStartupSaveSlot(ctx, prepared.Next)
				if err != nil {
					return err
				}
				if after.Status == nil || *after.Status != 1 {
					return errors.New("TRENDnet startup save status changed during verification")
				}
				if err := s.checkStartupSaveTransfer(ctx, after.Status); err != nil {
					return err
				}
				if mac, err := s.systemBaseMAC(ctx); err != nil || mac != s.writeMAC {
					return errors.New("could not confirm TRENDnet chassis after startup save")
				}
				return nil
			}
		case 2:
			return errors.New("TRENDnet reported that configuration save failed")
		default:
			return errors.New("TRENDnet returned an unknown startup save status")
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("could not verify fresh TRENDnet startup save completion: %w", ctx.Err())
		case <-poll.C:
		}
	}
}
