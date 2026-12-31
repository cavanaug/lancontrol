package trendnetrpc

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const (
	cableLengthChunk = `"chunk-2d0e51fd":"09236a73"`
	cableRangeChunk  = `"chunk-2d0e51fd":"29d21e6d"`
)

type cableSummary struct {
	Port  *number `json:"cableDiagTriggerIndex"`
	Value *number `json:"cableDiagLengthValue"`
	Range *number `json:"cableDiagLengthinRange"`
}

func (s *session) cableTestUI() string {
	if s.profile.model == "TEG-3182WS" {
		return cableRangeChunk
	}
	return cableLengthChunk
}

func (c *Client) CableTest(ctx context.Context, label string) (switches.CableTestResult, error) {
	var result switches.CableTestResult
	if c.verifiedOnly || webmgmt.VerifiedOnly(ctx) {
		return result, ErrUnsupportedProfile
	}
	err := c.withWriteSession(ctx, true, func(s *session) error {
		if !s.supportsStockMaintenance() {
			return ErrUnsupportedProfile
		}
		if err := s.qualifyLayer2Chunk(ctx, s.cableTestUI()); err != nil {
			return err
		}
		unlock, err := s.lockMaintenanceChassis(ctx, true)
		if err != nil {
			return err
		}
		defer unlock()
		port, err := s.maintenancePort(label)
		if err != nil || port == 0 {
			return ErrNotFound
		}
		if port > s.profile.copper {
			return fmt.Errorf("%w: TRENDnet cable testing requires a physical copper port", ErrUnsupportedProfile)
		}
		before, err := s.cableSummary(ctx)
		if err != nil {
			return err
		}
		// Firmware exposes one last-triggered port and one shared pair
		// table, without a generation number. The same port could read
		// back an earlier test even if the command acknowledged.
		if int(*before.Port) == port {
			return fmt.Errorf("%w: TRENDnet cannot distinguish a new cable test from the previous result for port %s", ErrConflict, label)
		}
		inventory, err := s.read(ctx)
		if err != nil {
			return err
		}
		if err := checkPhysicalLayout(inventory); err != nil {
			return err
		}
		if err := s.profile.checkPorts(inventory, []int{port}, nil); err != nil {
			return err
		}
		physical := inventory.Interfaces[port]
		aggregated := slices.ContainsFunc(inventory.LAGs, func(lag LAG) bool {
			return slices.Contains(lag.ActiveMembers, port)
		})
		if err := switches.CheckCableTestPort(switches.PortStatus{
			Port: label, Enabled: &physical.Enabled, LinkUp: &physical.LinkUp,
		}, "", nil, aggregated); err != nil {
			return err
		}
		current, err := s.cableSummary(ctx)
		if err != nil {
			return err
		}
		if *current.Port != *before.Port {
			return fmt.Errorf("%w: TRENDnet cable test state changed before the trigger", ErrConflict)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		fields := []map[string]any{{"Template": "sysCableDiag", "cableDiagTriggerIndex": port}}
		if err := s.rpc(ctx, "Start cable test", "CommonSet", fields, nil, 30*time.Second); err != nil {
			return attempted(err)
		}
		result, err = s.cableResult(ctx, port)
		if err != nil {
			return attempted(err)
		}
		mac, err := s.systemBaseMAC(ctx)
		if err != nil || mac != s.writeMAC {
			return attempted(fmt.Errorf("%w: TRENDnet chassis changed during cable test", ErrConflict))
		}
		return nil
	})
	if err != nil {
		return switches.CableTestResult{}, err
	}
	return result, nil
}

func (s *session) cableSummary(ctx context.Context) (cableSummary, error) {
	var summary cableSummary
	if err := s.get(ctx, "sysCableDiag", &summary); err != nil {
		return summary, err
	}
	if summary.Port == nil || !s.profile.validPort(int(*summary.Port)) {
		return cableSummary{}, fmt.Errorf("%w: invalid TRENDnet cable test summary", ErrConflict)
	}
	return summary, nil
}

func (s *session) cableLength(summary cableSummary) (number, error) {
	if s.cableTestUI() == cableRangeChunk {
		if summary.Range != nil && *summary.Range >= 1 && *summary.Range <= 5 {
			return *summary.Range, nil
		}
	} else if summary.Value != nil && *summary.Value >= -1 {
		return *summary.Value, nil
	}
	return 0, fmt.Errorf("%w: invalid TRENDnet cable length", ErrConflict)
}

func (s *session) cableResult(ctx context.Context, port int) (switches.CableTestResult, error) {
	result := switches.CableTestResult{Port: strconv.Itoa(port)}
	summary, err := s.cableSummary(ctx)
	if err != nil {
		return result, err
	}
	if int(*summary.Port) != port {
		return result, fmt.Errorf("%w: TRENDnet cable test did not report the requested port", ErrConflict)
	}
	length, err := s.cableLength(summary)
	if err != nil {
		return result, err
	}
	var rows []struct {
		Index    *number `json:"cableDiagPairIndex"`
		State    *number `json:"cableDiagPairState"`
		Distance *number `json:"cableDiagPairLen"`
	}
	if err := s.get(ctx, "cableDiagEntry", &rows); err != nil {
		return result, err
	}
	checked, err := s.cableSummary(ctx)
	if err != nil {
		return result, err
	}
	checkedLength, err := s.cableLength(checked)
	if err != nil {
		return result, err
	}
	if *checked.Port != *summary.Port || checkedLength != length || len(rows) != 4 {
		return result, fmt.Errorf("%w: incomplete or changed TRENDnet cable test results", ErrConflict)
	}
	result.Pairs = make([]switches.CableTestPair, 4)
	for _, row := range rows {
		if row.Index == nil || *row.Index < 1 || *row.Index > 4 || row.State == nil || row.Distance == nil || *row.Distance < -1 {
			return result, fmt.Errorf("%w: invalid TRENDnet cable pair measurement", ErrConflict)
		}
		pair := &result.Pairs[*row.Index-1]
		status := map[number]string{0: "normal", 1: "open", 2: "short", 4: "crosstalk", 5: "unavailable"}[*row.State]
		if pair.Pair != "" || status == "" {
			return result, fmt.Errorf("%w: invalid TRENDnet cable pair state", ErrConflict)
		}
		pair.Pair, pair.Status = strconv.Itoa(int(*row.Index)), status
		if *row.Distance >= 0 && (status == "open" || status == "short" || status == "crosstalk") {
			pair.FaultMeters = new(float64(*row.Distance))
		}
	}
	if s.cableTestUI() == cableRangeChunk {
		switch length {
		case 1:
			result.LengthRangeMeters = &switches.CableRange{Max: 50}
		case 2:
			result.LengthRangeMeters = &switches.CableRange{Min: 50, Max: 80}
		case 3:
			result.LengthRangeMeters = &switches.CableRange{Min: 80, Max: 100}
		case 4:
			result.LengthRangeMeters = &switches.CableRange{Min: 100, Max: 140}
		}
	} else if length >= 0 {
		result.LengthMeters = new(float64(length))
	}
	return result, nil
}
