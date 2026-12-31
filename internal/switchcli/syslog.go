package switchcli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/shellio"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func parseSyslogCommand(words []string) (switches.Mutation, bool, error) {
	const usage = "use logging host HOST [add PORT protocol udp] or no logging host HOST"
	action := "create"
	if len(words) > 0 && strings.EqualFold(words[0], "no") {
		action, words = "delete", words[1:]
	}
	if len(words) == 0 || !strings.EqualFold(words[0], "logging") {
		return switches.Mutation{}, false, nil
	}
	if len(words) < 3 || !strings.EqualFold(words[1], "host") {
		return switches.Mutation{}, true, errors.New(usage)
	}
	intent := &switches.SyslogIntent{Host: words[2]}
	if len(words) != 3 {
		if action != "create" {
			return switches.Mutation{}, true, errors.New(usage)
		}
		switch {
		case len(words) == 5 && strings.EqualFold(words[3], "port"):
			// Retain the existing port alias.
		case len(words) == 7 && strings.EqualFold(words[3], "add") && strings.EqualFold(words[5], "protocol"):
			if strings.EqualFold(words[6], "tcp") {
				return switches.Mutation{}, true, fmt.Errorf("%w: explicit TCP remote syslog configuration", switches.ErrUnsupported)
			}
			if !strings.EqualFold(words[6], "udp") {
				return switches.Mutation{}, true, errors.New(usage)
			}
		default:
			return switches.Mutation{}, true, errors.New(usage)
		}
		port, err := strconv.Atoi(words[4])
		if err != nil {
			return switches.Mutation{}, true, errors.New(usage)
		}
		intent.Port = &port
	}
	return switches.Mutation{Resource: "syslog", Action: action, Syslog: intent}, true, intent.Validate(action)
}

func (c *console) configureSyslog(ctx context.Context, words []string) (bool, error) {
	request, handled, err := parseSyslogCommand(words)
	if !handled || err != nil {
		return handled, err
	}
	if c.configMode != "" && c.configMode != "config" {
		return true, errors.New("select global configuration mode for remote syslog")
	}
	if c.device.SyslogWrite == nil {
		return true, c.unsupported("[no] logging host HOST")
	}
	if c.pending() {
		return true, errors.New("commit or abort the pending change before editing remote syslog")
	}
	return true, c.retryExpiredRead(ctx, func() error {
		result, err := c.device.Mutate(ctx, request, false)
		if err != nil {
			return err
		}
		before, beforeOK := result.Before.(switches.SyslogConfig)
		after, afterOK := result.After.(switches.SyslogConfig)
		if !beforeOK || !afterOK {
			return errors.New("invalid remote syslog preview")
		}
		request.Syslog.Expected, request.Syslog.ExpectedAfter = &before, &after
		c.plan = candidateSettings(c.device, request, before, func(switches.SyslogConfig) switches.SyslogConfig {
			return after
		}, syslogSettingsLines)
		c.stagedTarget = ""
		return nil
	})
}

func syslogSettingsLines(config switches.SyslogConfig) []string {
	lines := make([]string, 0, len(config.Destinations)+1)
	if config.Enabled != nil {
		lines = append(lines, "! Remote syslog forwarding: "+syslogEnabled(config.Enabled))
	}
	for _, dest := range config.Destinations {
		line := syslogHostLine(dest)
		if line == "" || len(config.Destinations) != 1 || config.Enabled == nil || !*config.Enabled {
			line = "! Remote syslog destination " + sessionDisplayValue(dest.Host)
			if dest.Port != 0 {
				line += " port " + strconv.Itoa(dest.Port)
			}
			if dest.Transport != "" {
				line += " transport " + sessionDisplayValue(dest.Transport)
			}
		}
		lines = append(lines, line)
	}
	return lines
}

func syslogHostLine(dest switches.SyslogDestination) string {
	intent := switches.SyslogIntent{Host: dest.Host, Port: &dest.Port}
	if dest.Transport != "udp" || (dest.Enabled != nil && !*dest.Enabled) || intent.Validate("create") != nil {
		return ""
	}
	return fmt.Sprintf("logging host %s add %d protocol udp", dest.Host, dest.Port)
}

func syslogEnabled(enabled *bool) string {
	if enabled == nil {
		return ""
	}
	if *enabled {
		return "enabled"
	}
	return "disabled"
}

var syslogSeverities = [...]string{"emergency", "alert", "critical", "error", "warning", "notice", "informational", "debug"}

func showSyslog(out io.Writer, config switches.SyslogConfig) error {
	if config.Enabled != nil {
		if _, err := fmt.Fprintf(out, "Remote syslog forwarding: %s\n", syslogEnabled(config.Enabled)); err != nil {
			return err
		}
	}
	if len(config.Destinations) == 0 {
		_, err := fmt.Fprintln(out, "No remote syslog destinations configured.")
		return err
	}
	table := shellio.NewTable(out, "Host", "Port", "Transport", "Severity", "Forwarding")
	for _, dest := range config.Destinations {
		severity := ""
		if dest.Severity != nil && *dest.Severity >= 0 && *dest.Severity < len(syslogSeverities) {
			severity = syslogSeverities[*dest.Severity]
		}
		port, transport := "not reported", dest.Transport
		if dest.Port > 0 {
			port = strconv.Itoa(dest.Port)
		}
		if transport == "" {
			transport = "not reported"
		}
		table.Row(dest.Host, port, transport, severity, syslogEnabled(dest.Enabled))
	}
	return table.Flush()
}
