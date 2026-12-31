package trendnetrpc

import (
	"context"
	"fmt"
	"slices"
	"strconv"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

type loopGlobal struct{ LbdStatus, LbdInterval, LbdRecoverTime string }

func (s *session) loopGlobal(ctx context.Context) (loopGlobal, error) {
	var global loopGlobal
	if err := s.get(ctx, "lbdGlobal", &global); err != nil {
		return global, err
	}
	if !rstpStatus(global.LbdStatus) {
		return loopGlobal{}, fmt.Errorf("%w: invalid TRENDnet global loop detection state", ErrConflict)
	}
	return global, nil
}

func (c *Client) MutateLoopDetection(ctx context.Context, intent switches.LoopDetectionIntent, apply bool) (switches.Result, error) {
	if c.verifiedOnly || webmgmt.VerifiedOnly(ctx) {
		return switches.Result{}, ErrUnsupportedProfile
	}
	if err := intent.ValidateEnabled(); err != nil {
		return switches.Result{}, err
	}
	var result switches.Result
	err := c.withWriteSession(ctx, apply, func(s *session) error {
		if !s.supportsStockMaintenance() {
			return ErrUnsupportedProfile
		}
		if err := s.qualifyLayer2Chunk(ctx, loopDetectionChunk); err != nil {
			return err
		}
		unlock, err := s.lockMaintenanceChassis(ctx, apply)
		if err != nil {
			return err
		}
		defer unlock()
		global, err := s.loopGlobal(ctx)
		if err != nil {
			return err
		}
		before := switches.LoopDetectionConfig{Enabled: global.LbdStatus == "1"}
		after := switches.LoopDetectionConfig{Enabled: *intent.Enabled}
		if intent.Expected != nil && *intent.Expected != before {
			return fmt.Errorf("%w: TRENDnet loop detection changed; abort and restage", ErrConflict)
		}
		result = switches.Result{Before: before, After: after, Changed: before != after}
		if !result.Changed {
			return nil
		}
		inventory, err := s.read(ctx)
		if err != nil {
			return err
		}
		_, intervalOK := rstpNumber(global.LbdInterval, 1, 32767)
		recovery, recoveryOK := rstpNumber(global.LbdRecoverTime, 0, 1000000)
		if !intervalOK || !recoveryOK || (recovery != 0 && recovery < 60) {
			return fmt.Errorf("%w: TRENDnet loop detection timers cannot be preserved", ErrConflict)
		}
		ports, err := s.loopPorts(ctx)
		if err != nil {
			return err
		}
		var unaffectedLive []string
		for _, port := range ports {
			if port.State != "1" {
				return fmt.Errorf("%w: TRENDnet port %d reports a loop", ErrConflict, port.Index)
			}
			if port.Admin == "2" && inventory.Interfaces[int(port.Index)].LinkUp {
				unaffectedLive = append(unaffectedLive, strconv.Itoa(int(port.Index)))
			}
		}
		if err := checkTopologyProtection(inventory, &unaffectedLive); err != nil {
			return err
		}
		management, err := s.readManagementBinding(ctx, inventory)
		if err != nil {
			return err
		}
		if _, err := s.startupBackup(ctx); err != nil || !apply {
			return err
		}
		if err := s.checkLoopState(ctx, global, ports, management, inventory, &unaffectedLive); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		// The stock handler sends timers only while enabling loop detection.
		fields := map[string]string{"lbdStatus": "2"}
		if after.Enabled {
			fields["lbdStatus"] = "1"
			fields["lbdInterval"] = global.LbdInterval
			fields["lbdRecoverTime"] = global.LbdRecoverTime
		}
		global.LbdStatus = fields["lbdStatus"]
		if err := s.action(ctx, "LBDGlobal_Set", fields, false); err != nil {
			return attempted(err)
		}
		if err := s.checkLoopState(ctx, global, ports, management, inventory, &unaffectedLive); err != nil {
			return attempted(err)
		}
		return nil
	})
	if err != nil {
		return switches.Result{}, err
	}
	return result, nil
}

func (s *session) checkLoopState(ctx context.Context, global loopGlobal, ports []loopPort, management managementBinding, inventory State, live *[]string) error {
	if _, err := s.identify(ctx); err != nil {
		return err
	}
	if !s.supportsStockMaintenance() {
		return ErrUnsupportedProfile
	}
	if mac, err := s.systemBaseMAC(ctx); err != nil || mac != s.writeMAC {
		return fmt.Errorf("%w: TRENDnet chassis changed during loop configuration", ErrConflict)
	}
	currentGlobal, err := s.loopGlobal(ctx)
	if err != nil {
		return err
	}
	currentPorts, err := s.loopPorts(ctx)
	if err != nil {
		return err
	}
	current, err := s.read(ctx)
	if err != nil {
		return err
	}
	currentManagement, err := s.readManagementBinding(ctx, current)
	if err != nil {
		return err
	}
	if currentGlobal != global || !slices.Equal(currentPorts, ports) || currentManagement != management {
		return fmt.Errorf("%w: TRENDnet loop detection or management settings differ from expected state", ErrConflict)
	}
	if err := checkTopologyProtection(current, live); err != nil {
		return err
	}
	return checkTopologyConfig(inventory, current)
}
