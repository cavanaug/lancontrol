package switchcli

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/shellio"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func parseNTPCommand(words []string) (switches.Mutation, bool, error) {
	const usage = "use ntp server HOST [version N] or no ntp server HOST"
	remove := len(words) > 0 && strings.EqualFold(words[0], "no")
	if remove {
		words = words[1:]
	}
	if len(words) == 0 || !strings.EqualFold(words[0], "ntp") {
		return switches.Mutation{}, false, nil
	}
	if (len(words) != 3 && len(words) != 5) || !strings.EqualFold(words[1], "server") {
		return switches.Mutation{}, true, fmt.Errorf("%w: %s", switches.ErrInvalidRequest, usage)
	}
	intent := &switches.NTPIntent{}
	if remove {
		if len(words) != 3 {
			return switches.Mutation{}, true, fmt.Errorf("%w: %s", switches.ErrInvalidRequest, usage)
		}
		intent.Remove = words[2]
	} else {
		intent.Add = &switches.NTPServer{Host: words[2]}
		if len(words) == 5 {
			version, err := strconv.Atoi(words[4])
			if !strings.EqualFold(words[3], "version") || err != nil || version < 1 || version > 4 {
				return switches.Mutation{}, true, fmt.Errorf("%w: %s (version must be between 1 and 4)", switches.ErrInvalidRequest, usage)
			}
			intent.Add.Version = version
		}
	}
	return switches.Mutation{Resource: "ntp", Action: "update", NTP: intent}, true, intent.Validate()
}

func (c *console) configureNTP(ctx context.Context, words []string) (bool, error) {
	request, handled, err := parseNTPCommand(words)
	if !handled || err != nil {
		return handled, err
	}
	if c.configSession == "" || c.liveConfig {
		return true, fmt.Errorf("use configure session to stage NTP server edits")
	}
	if c.configMode != "" && c.configMode != "config" {
		return true, fmt.Errorf("select global configuration mode for NTP")
	}
	if c.device.NTPWrite == nil && c.device.NTPWriteProbeError == nil {
		return true, c.unsupported(ntpSessionCapability)
	}
	if c.pending() {
		return true, fmt.Errorf("commit or abort the pending change before editing NTP servers")
	}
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
		request.NTP.Expected = &before
		c.plan = candidateSettings(c.device, request, before, func(switches.NTPConfig) switches.NTPConfig {
			return after
		}, ntpSettingsLines)
		c.stagedTarget = ""
		return nil
	})
}

func ntpSettingsLines(config switches.NTPConfig) []string {
	return ntpPeerLines(config.Servers, true)
}

func ntpPeerLines(servers []switches.NTPServer, includeCommands bool) []string {
	lines := make([]string, 0, len(servers))
	for _, server := range servers {
		line := ""
		if includeCommands {
			line = ntpServerLine(server)
			if line != "" {
				lines = append(lines, line)
			}
		}
		var details []string
		if server.Role != "" {
			details = append(details, sessionDisplayValue(server.Role))
		}
		if server.Port != 0 {
			details = append(details, "port "+strconv.Itoa(server.Port))
		}
		if server.Priority != 0 {
			details = append(details, "priority "+strconv.Itoa(server.Priority))
		}
		if line == "" && server.Version != 0 {
			details = append(details, "version "+strconv.Itoa(server.Version))
		}
		if len(details) != 0 || line == "" {
			details = append([]string{"! NTP peer " + sessionDisplayValue(server.Host)}, details...)
			lines = append(lines, strings.Join(details, " "))
		}
	}
	return lines
}

func ntpServerLine(server switches.NTPServer) string {
	if switches.NTPHostKey(server.Host) == "" || (server.Port != 0 && server.Port != 123) ||
		server.Version < 0 || server.Version > 4 {
		return ""
	}
	line := "ntp server " + server.Host
	if server.Version != 0 {
		line += " version " + strconv.Itoa(server.Version)
	}
	return line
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
