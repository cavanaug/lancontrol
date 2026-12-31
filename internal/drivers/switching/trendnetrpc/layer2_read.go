package trendnetrpc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
)

// These IDs match the exact 3284WS stock manifest and the vendor's shared
// 3182WS/3284WS UI modules. Each service checks its own module.
const (
	lldpSettingsChunk  = `"chunk-6870a5fc":"b22c0576"`
	loopDetectionChunk = `"chunk-2d23773d":"4c4469e0"`
	mldSettingsChunk   = `"chunk-2d0e2ca3":"594e403c"`
)

func (s *session) hasMultiGigLayer2() bool {
	return s.stock3284 || s.profile.model == "TEG-3182WS"
}

func (s *session) supportsStockMaintenance() bool {
	return s.dualBoot || s.profile.model == "TEG-3182WS"
}

func (s *session) maintenancePort(label string) (int, error) {
	if label == "" {
		return 0, nil
	}
	port, err := strconv.Atoi(label)
	if err != nil || strconv.Itoa(port) != label || !s.profile.validPort(port) {
		return 0, fmt.Errorf("%w: invalid TRENDnet physical port", ErrInvalidIntent)
	}
	return port, nil
}

// The base write session already takes the chassis lock on the 3284WS.
// Apply the same lock on the shared-image 3182WS maintenance paths.
func (s *session) lockMaintenanceChassis(ctx context.Context, apply bool) (func(), error) {
	if !apply || s.writeMAC != "" {
		return func() {}, nil
	}
	mac, err := s.systemBaseMAC(ctx)
	if err != nil || mac == "" {
		return nil, fmt.Errorf("%w: could not confirm TRENDnet chassis for the write lock", ErrConflict)
	}
	lock, err := writeLockKey("mac-" + mac)
	if err != nil {
		return nil, err
	}
	s.writeMAC = mac
	return func() { _ = lock.Close() }, nil
}

func (s *session) qualifyLayer2Chunk(ctx context.Context, chunk string) error {
	if !s.hasMultiGigLayer2() {
		return ErrUnsupportedProfile
	}
	page, err := s.webUIPage(ctx)
	if err != nil {
		return err
	}
	if !bytes.Contains(page, []byte(chunk)) {
		return ErrUnsupportedProfile
	}
	return nil
}

func (c *Client) LLDPConfig(ctx context.Context) (switches.LLDPConfig, error) {
	return readQualified(ctx, c, func(s *session) (switches.LLDPConfig, error) {
		if err := s.qualifyLayer2Chunk(ctx, lldpSettingsChunk); err != nil {
			return switches.LLDPConfig{}, err
		}
		return s.lldpConfig(ctx)
	})
}

var errIncompleteLLDP = errors.New("invalid or incomplete TRENDnet LLDP settings")

func (s *session) lldpConfig(ctx context.Context) (switches.LLDPConfig, error) {
	var row struct {
		LldpSysStatus, LldpMsgTxInterval, LldpMsgTxHoldMultiplier, LldpReinitDelay, LldpTxDelay string
	}
	if err := s.get(ctx, "lldpSystem", &row); err != nil {
		return switches.LLDPConfig{}, err
	}
	interval, intervalOK := rstpNumber(row.LldpMsgTxInterval, 5, 32768)
	hold, holdOK := rstpNumber(row.LldpMsgTxHoldMultiplier, 2, 10)
	reinit, reinitOK := rstpNumber(row.LldpReinitDelay, 1, 10)
	delay, delayOK := rstpNumber(row.LldpTxDelay, 1, 8192)
	if !rstpStatus(row.LldpSysStatus) || !intervalOK || !holdOK || !reinitOK || !delayOK {
		return switches.LLDPConfig{}, errIncompleteLLDP
	}
	return switches.LLDPConfig{
		Enabled: row.LldpSysStatus == "1", AdvertisementIntervalSeconds: interval,
		HoldMultiplier: hold, ReinitDelaySeconds: reinit, TransmitDelaySeconds: delay,
	}, nil
}

func (c *Client) LLDPLocal(ctx context.Context) (switches.LLDPLocal, error) {
	return readQualified(ctx, c, func(s *session) (switches.LLDPLocal, error) {
		if err := s.qualifyLayer2Chunk(ctx, lldpSettingsChunk); err != nil {
			return switches.LLDPLocal{}, err
		}
		var row struct{ LldpLocChassisId, LldpLocSysName, LldpLocSysDesc string }
		if err := s.get(ctx, "lldpLocalData", &row); err != nil {
			return switches.LLDPLocal{}, err
		}
		if strings.TrimSpace(row.LldpLocChassisId) == "" {
			return switches.LLDPLocal{}, errors.New("missing TRENDnet local LLDP chassis ID")
		}
		return switches.LLDPLocal{
			ChassisID: row.LldpLocChassisId, SystemName: row.LldpLocSysName, SystemDescription: row.LldpLocSysDesc,
		}, nil
	})
}

type loopPort struct {
	Index number `json:"lbdCtrlIndex"`
	Admin string `json:"lbdPortStatus"`
	State string `json:"lbdPortLoopStatus"`
}

func (s *session) loopPorts(ctx context.Context) ([]loopPort, error) {
	var rows []loopPort
	if err := s.get(ctx, "lbdCtrlEntry", &rows); err != nil {
		return nil, err
	}
	ports := make([]loopPort, s.profile.ports)
	if len(rows) != len(ports) {
		return nil, errors.New("incomplete TRENDnet loop detection port table")
	}
	for _, row := range rows {
		index := int(row.Index)
		if !s.profile.validPort(index) || ports[index-1].Index != 0 || !rstpStatus(row.Admin) || !rstpStatus(row.State) {
			return nil, fmt.Errorf("invalid TRENDnet loop detection port row %d", index)
		}
		ports[index-1] = row
	}
	return ports, nil
}

func (c *Client) LoopDetectionPorts(ctx context.Context) ([]switches.LoopDetectionPortStatus, error) {
	return readQualified(ctx, c, func(s *session) ([]switches.LoopDetectionPortStatus, error) {
		if err := s.qualifyLayer2Chunk(ctx, loopDetectionChunk); err != nil {
			return nil, err
		}
		ports, err := s.loopPorts(ctx)
		if err != nil {
			return nil, err
		}
		out := make([]switches.LoopDetectionPortStatus, len(ports))
		for i, port := range ports {
			status := "normal"
			if port.State == "2" {
				status = "loop"
			}
			out[i] = switches.LoopDetectionPortStatus{Port: strconv.Itoa(int(port.Index)), Status: status}
		}
		return out, nil
	})
}

func (c *Client) MLDConfig(ctx context.Context) (switches.MulticastSnoopingConfig, error) {
	return readQualified(ctx, c, func(s *session) (switches.MulticastSnoopingConfig, error) {
		if err := s.qualifyLayer2Chunk(ctx, mldSettingsChunk); err != nil {
			return switches.MulticastSnoopingConfig{}, err
		}
		var row struct{ MldStatus string }
		if err := s.get(ctx, "mldSystem", &row); err != nil {
			return switches.MulticastSnoopingConfig{}, err
		}
		if !rstpStatus(row.MldStatus) {
			return switches.MulticastSnoopingConfig{}, errors.New("invalid TRENDnet MLD snooping state")
		}
		return switches.MulticastSnoopingConfig{
			Global: switches.MulticastSnoopingGlobal{Enabled: row.MldStatus == "1"},
			VLANs:  []switches.MulticastSnoopingVLAN{}, VLANsUnavailable: true,
		}, nil
	})
}
