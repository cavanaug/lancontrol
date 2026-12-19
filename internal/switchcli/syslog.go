package switchcli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/cavanaug/switchctl/internal/shellio"
	"github.com/cavanaug/switchctl/internal/switches"
)

func parseSyslogCommand(words []string) (switches.Mutation, bool, error) {
	action := "create"
	if len(words) > 0 && strings.EqualFold(words[0], "no") {
		action, words = "delete", words[1:]
	}
	if len(words) == 0 || !strings.EqualFold(words[0], "logging") {
		return switches.Mutation{}, false, nil
	}
	if len(words) != 3 || !strings.EqualFold(words[1], "host") {
		return switches.Mutation{}, true, errors.New("use logging host HOST or no logging host HOST")
	}
	intent := &switches.SyslogIntent{Host: words[2]}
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
		return true, c.unsupported("logging host")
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
		lines = append(lines, "logging host "+dest.Host)
	}
	return lines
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
		table.Row(dest.Host, strconv.Itoa(dest.Port), dest.Transport, severity, syslogEnabled(dest.Enabled))
	}
	return table.Flush()
}
