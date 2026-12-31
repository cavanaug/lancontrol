package trendnetrpc

import (
	"context"
	"errors"
	"slices"
	"strconv"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const mirrorTemplate = "sysMirror"

func (c *Client) PortMirroring(ctx context.Context) ([]switches.MirrorSession, error) {
	return readQualified(ctx, c, func(s *session) ([]switches.MirrorSession, error) {
		if !s.supportsStockMaintenance() {
			return nil, ErrUnsupportedProfile
		}
		if !s.dualBoot {
			if err := s.qualifyLayer2Chunk(ctx, mirroringChunk); err != nil {
				return nil, err
			}
		}
		session, err := s.readMirror(ctx)
		if err != nil {
			return nil, err
		}
		if session.Enabled && session.DestinationPort == "" {
			return nil, errors.New("enabled TRENDnet mirror has no destination")
		}
		return []switches.MirrorSession{session}, nil
	})
}

func (s *session) readMirror(ctx context.Context) (switches.MirrorSession, error) {
	var native struct {
		Status      *number `json:"mirrorStatus"`
		Destination *number `json:"mirrorToPort"`
		Ingress     string  `json:"mirrorIngressPortList"`
		Egress      string  `json:"mirrorEgressPortList"`
	}
	if err := s.get(ctx, mirrorTemplate, &native); err != nil {
		return switches.MirrorSession{}, err
	}
	if native.Status == nil || (*native.Status != 1 && *native.Status != 2) || native.Destination == nil {
		return switches.MirrorSession{}, errors.New("incomplete TRENDnet mirror configuration")
	}
	dest := int(*native.Destination)
	enabled := *native.Status == 1
	if dest != 0 && !s.profile.validPort(dest) {
		return switches.MirrorSession{}, errors.New("invalid TRENDnet mirror destination")
	}
	rx, rxErr := decodePorts(native.Ingress, s.profile.ports, 8)
	tx, txErr := decodePorts(native.Egress, s.profile.ports, 8)
	if rxErr != nil || txErr != nil || slices.Contains(rx, dest) || slices.Contains(tx, dest) {
		return switches.MirrorSession{}, errors.New("invalid TRENDnet mirror source bitmap")
	}
	res := switches.MirrorSession{ID: 1, Enabled: enabled, RXSourcePorts: mirrorPortIDs(rx), TXSourcePorts: mirrorPortIDs(tx)}
	if dest != 0 {
		res.DestinationPort = strconv.Itoa(dest)
	}
	return res, nil
}
