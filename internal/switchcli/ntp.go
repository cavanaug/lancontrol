package switchcli

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/cavanaug/switchctl/internal/shellio"
	"github.com/cavanaug/switchctl/internal/switches"
)

func (c *console) configureNTP(ctx context.Context, words []string) (bool, error) {
	remove := strings.EqualFold(words[0], "no")
	if remove {
		words = words[1:]
	}
	if len(words) == 0 || !strings.EqualFold(words[0], "ntp") {
		return false, nil
	}
	if len(words) != 3 || !strings.EqualFold(words[1], "server") {
		return true, fmt.Errorf("use ntp server HOST or no ntp server HOST")
	}
	if c.configSession == "" || c.liveConfig {
		return true, fmt.Errorf("use configure session to stage NTP server edits")
	}
	if c.configMode != "" && c.configMode != "config" {
		return true, fmt.Errorf("select global configuration mode for NTP")
	}
	if c.device.NTPWrite == nil && c.device.NTPWriteProbeError == nil {
		return true, c.unsupported("ntp server")
	}
	if c.pending() {
		return true, fmt.Errorf("commit or abort the pending change before editing NTP servers")
	}
	intent := &switches.NTPIntent{Add: &switches.NTPServer{Host: words[2]}}
	if remove {
		intent.Add, intent.Remove = nil, words[2]
	}
	request := switches.Mutation{Resource: "ntp", Action: "update", NTP: intent}
	return true, c.retryExpiredRead(ctx, func() error {
		result, err := c.device.Mutate(ctx, request, false)
		if err != nil {
			return err
		}
		before, beforeOK := result.Before.(switches.NTPConfig)
		after, afterOK := result.After.(switches.NTPConfig)
		if !beforeOK || !afterOK {
			return fmt.Errorf("invalid NTP preview")
		}
		intent.Expected = &before
		c.plan = candidateSettings(c.device, request, before, func(switches.NTPConfig) switches.NTPConfig {
			return after
		}, ntpSettingsLines)
		c.stagedTarget = ""
		return nil
	})
}

func ntpSettingsLines(config switches.NTPConfig) []string {
	lines := make([]string, 0, len(config.Servers))
	for _, server := range config.Servers {
		line := "ntp server " + server.Host
		if server.Role != "" {
			line += " ! " + server.Role
		}
		for _, option := range []struct {
			name  string
			value int
		}{{"port", server.Port}, {"priority", server.Priority}, {"version", server.Version}} {
			if option.value != 0 {
				line += fmt.Sprintf(" ! %s %d", option.name, option.value)
			}
		}
		lines = append(lines, line)
	}
	return lines
}

func showNTP(out io.Writer, config switches.NTPConfig) error {
	settings := shellio.NewTable(out, "Setting", "Value")
	settings.Row("Client mode", config.Mode)
	if config.PollIntervalSeconds != 0 {
		settings.Row("Configured poll interval (seconds)", strconv.Itoa(config.PollIntervalSeconds))
	}
	if err := settings.Flush(); err != nil {
		return err
	}
	if len(config.Servers) == 0 {
		_, err := fmt.Fprintln(out, "No time servers configured.")
		return err
	}
	servers := shellio.NewTable(out, "Server", "Role", "Port", "Priority", "Version")
	for _, server := range config.Servers {
		servers.Row(server.Host, server.Role, ntpNumber(server.Port), ntpNumber(server.Priority), ntpNumber(server.Version))
	}
	return servers.Flush()
}

func showNTPStatus(out io.Writer, config switches.NTPConfig) error {
	if config.Status == nil {
		_, err := fmt.Fprintln(out, "Synchronization status not reported.")
		return err
	}
	status := config.Status
	table := shellio.NewTable(out, "Status", "Value")
	table.Row("Last update", status.LastUpdate)
	table.Row("Last attempt", status.LastAttempt)
	table.Row("Last attempt status", status.LastAttemptStatus)
	table.Row("Server", status.Server)
	table.Row("Stratum", ntpNumber(status.Stratum))
	return table.Flush()
}

func ntpNumber(value int) string {
	if value == 0 {
		return ""
	}
	return strconv.Itoa(value)
}
