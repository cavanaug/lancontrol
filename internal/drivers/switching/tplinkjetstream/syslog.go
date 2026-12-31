package tplinkjetstream

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func loadFixtureSyslog(ctx context.Context, root *os.Root) (*switches.SyslogConfig, error) {
	body, err := readFixtureFile(ctx, root, "remoteLog.json")
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read TP-Link fixture remoteLog.json: %w", err)
	}
	var rows []struct {
		Index    int    `json:"index"`
		Host     string `json:"hostIp"`
		Port     int    `json:"udpPort"`
		Severity *int   `json:"severity"`
		Status   *int   `json:"status"`
	}
	if err := decodeEnvelope("remoteLog", body, &rows); err != nil {
		return nil, err
	}
	config := &switches.SyslogConfig{Destinations: make([]switches.SyslogDestination, 0, len(rows))}
	seen := make(map[int]bool, len(rows))
	for _, row := range rows {
		address, addressErr := netip.ParseAddr(row.Host)
		if row.Index <= 0 || seen[row.Index] || addressErr != nil || address.Zone() != "" ||
			row.Port < 1 || row.Port > 65535 || row.Severity == nil || *row.Severity < 0 || *row.Severity > 7 ||
			!fixtureFlag(row.Status) || address.IsUnspecified() && *row.Status != 0 {
			return nil, errors.New("invalid TP-Link remote log destination")
		}
		seen[row.Index] = true
		if address.IsUnspecified() {
			continue
		}
		config.Destinations = append(config.Destinations, switches.SyslogDestination{
			Host: row.Host, Port: row.Port, Transport: "udp", Severity: row.Severity, Enabled: new(*row.Status == 1),
		})
	}
	return config, nil
}

func (s *fixtureSession) Syslog(ctx context.Context) (switches.SyslogConfig, error) {
	if err := ctx.Err(); err != nil {
		return switches.SyslogConfig{}, err
	}
	s.replay.mu.Lock()
	defer s.replay.mu.Unlock()
	if s.closed {
		return switches.SyslogConfig{}, switches.ErrSessionExpired
	}
	if s.syslog == nil {
		return switches.SyslogConfig{}, switches.ErrUnsupported
	}
	result := switches.SyslogConfig{Destinations: make([]switches.SyslogDestination, len(s.syslog.Destinations))}
	for i, row := range s.syslog.Destinations {
		row.Severity, row.Enabled = new(*row.Severity), new(*row.Enabled)
		result.Destinations[i] = row
	}
	return result, nil
}
