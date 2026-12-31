package tplinkjetstream

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func loadFixtureMirroring(ctx context.Context, root *os.Root, p profile) ([]switches.MirrorSession, error) {
	body, err := readFixtureFile(ctx, root, "mirrorInfo.json")
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read TP-Link fixture mirrorInfo.json: %w", err)
	}
	var rows []struct {
		Session     int     `json:"session_num"`
		Key         int     `json:"key"`
		Destination *string `json:"destination"`
		Ingress     *string `json:"ingress_only"`
		Egress      *string `json:"egress_only"`
		Both        *string `json:"both"`
	}
	if err := decodeEnvelope("mirrorInfo", body, &rows); err != nil {
		return nil, err
	}
	sessions := make([]switches.MirrorSession, 0, len(rows))
	seen := make(map[int]bool, len(rows))
	for _, row := range rows {
		if row.Session < 1 || row.Session != row.Key || seen[row.Session] ||
			row.Destination == nil || row.Ingress == nil || row.Egress == nil || row.Both == nil {
			return nil, fmt.Errorf("invalid or duplicate TP-Link mirror session %d", row.Session)
		}
		seen[row.Session] = true
		session := switches.MirrorSession{ID: row.Session, DestinationPort: *row.Destination, Enabled: *row.Destination != ""}
		if _, valid := p.portNumber(session.DestinationPort); session.Enabled && !valid {
			return nil, fmt.Errorf("invalid TP-Link mirror destination for session %d", row.Session)
		}
		const (
			ingress = 1 << iota
			egress
		)
		directions := make(map[string]int)
		for index, group := range []string{*row.Ingress, *row.Egress, *row.Both} {
			ports, err := p.members(group)
			if err != nil {
				return nil, fmt.Errorf("TP-Link mirror session %d: %w", row.Session, err)
			}
			for _, port := range ports {
				if !session.Enabled || port == session.DestinationPort || directions[port] != 0 {
					return nil, fmt.Errorf("inconsistent TP-Link mirror source %s in session %d", port, row.Session)
				}
				directions[port] = [...]int{ingress, egress, ingress | egress}[index]
			}
		}
		session.RXSourcePorts, session.TXSourcePorts = []string{}, []string{}
		for i := 1; i <= p.ports(); i++ {
			port := portLabel(i)
			if directions[port]&ingress != 0 {
				session.RXSourcePorts = append(session.RXSourcePorts, port)
			}
			if directions[port]&egress != 0 {
				session.TXSourcePorts = append(session.TXSourcePorts, port)
			}
		}
		sessions = append(sessions, session)
	}
	return sessions, nil
}

func (s *fixtureSession) PortMirroring(ctx context.Context) ([]switches.MirrorSession, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.replay.mu.Lock()
	defer s.replay.mu.Unlock()
	if s.closed {
		return nil, switches.ErrSessionExpired
	}
	if s.mirror == nil {
		return nil, switches.ErrUnsupported
	}
	result := slices.Clone(s.mirror)
	for i := range result {
		result[i].RXSourcePorts = slices.Clone(result[i].RXSourcePorts)
		result[i].TXSourcePorts = slices.Clone(result[i].TXSourcePorts)
	}
	return result, nil
}
