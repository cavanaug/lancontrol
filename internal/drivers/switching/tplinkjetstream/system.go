package tplinkjetstream

import (
	"context"
	"fmt"
	"regexp"
	"strconv"

	"github.com/cavanaug/lancontrol/internal/switches"
)

var uptimeFormat = regexp.MustCompile(`^([0-9]+) day - ([0-9]{1,2}) hour - ([0-9]{1,2}) min - ([0-9]{1,2}) sec$`)

func (s *fixtureSession) SystemInfo(ctx context.Context) (switches.SystemInfo, error) {
	s.replay.mu.Lock()
	defer s.replay.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return switches.SystemInfo{}, err
	}
	data, err := s.read(ctx)
	if err != nil {
		return switches.SystemInfo{}, err
	}
	var summary struct {
		Name        *string `json:"dev_name"`
		Description string  `json:"sys_description"`
		Uptime      string  `json:"run_time"`
	}
	if err := decodeEnvelope("systemSummaryConfig", data.SystemSummary, &summary); err != nil {
		return switches.SystemInfo{}, err
	}
	info := switches.SystemInfo{Description: summary.Description}
	if summary.Name != nil {
		info.Settings = &switches.SystemSettings{Name: summary.Name}
	}
	if summary.Uptime != "" {
		seconds, err := parseUptime(summary.Uptime)
		if err != nil {
			return switches.SystemInfo{}, err
		}
		info.UptimeSeconds = &seconds
	}
	return info, nil
}

func parseUptime(uptime string) (uint64, error) {
	fields := uptimeFormat.FindStringSubmatch(uptime)
	if fields == nil {
		return 0, fmt.Errorf("invalid TP-Link system summary uptime format")
	}
	days, err := strconv.ParseUint(fields[1], 10, 64)
	hours, _ := strconv.ParseUint(fields[2], 10, 64) // The pattern bounds these to two digits.
	minutes, _ := strconv.ParseUint(fields[3], 10, 64)
	seconds, _ := strconv.ParseUint(fields[4], 10, 64)
	withinDay := hours*3600 + minutes*60 + seconds
	const maxUptime = 1<<64 - 1
	if err != nil || hours >= 24 || minutes >= 60 || seconds >= 60 || days > (maxUptime-withinDay)/86400 {
		return 0, fmt.Errorf("TP-Link system summary uptime is out of range")
	}
	return days*86400 + withinDay, nil
}
