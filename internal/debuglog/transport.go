package debuglog

import (
	"context"
	"fmt"
	"strings"
	"time"
)

type descriptionKey struct{}

const descriptionWidth = 25

// WithDescription carries fixed diagnostic prose within the process.
// Descriptions must not contain user input or protocol payload data.
func WithDescription(ctx context.Context, description string) context.Context {
	return context.WithValue(ctx, descriptionKey{}, description)
}

func Description(ctx context.Context, fallback string) string {
	if description, ok := ctx.Value(descriptionKey{}).(string); ok && description != "" {
		return description
	}
	return fallback
}

// Transportf shows protocol and kind together, before the operation's purpose.
func (l *Logger) Transportf(level int, severity Severity, protocol, kind, description, format string, args ...any) {
	l.Eventf(level, severity, protocol+"/"+kind, description, format, args...)
}

// Eventf formats a description and optional details. An empty source leaves
// the transport column blank for events about the whole device connection.
func (l *Logger) Eventf(level int, severity Severity, source, description, format string, args ...any) {
	if !l.Enabled(level) {
		return
	}
	message := strings.Join(strings.Fields(description), " ")
	if format != "" {
		l.Logf(level, severity, "%-16s %-*.*s %s", source,
			descriptionWidth, descriptionWidth, message, fmt.Sprintf(format, args...))
		return
	}
	l.Logf(level, severity, "%-16s %.*s", source, descriptionWidth, message)
}

// StartSSH records a connect/reconnect attempt before credentials are requested.
func (l *Logger) StartSSH(action string) func(error) {
	if !l.Enabled(1) {
		return nil
	}
	description := "Connect"
	if action == "reconnect" {
		description = "Reconnect"
	}
	start := time.Now()
	l.Transportf(1, Info, "ssh", action, description, "")
	return func(err error) {
		l.SSHResult(1, action, description, "", Outcome(err), start)
	}
}

// SSHResult takes only safe metadata. A command, when present, must be a fixed
// classification with no native arguments. A failure is visible at level 1.
func (l *Logger) SSHResult(level int, action, description, command, outcome string, start time.Time) {
	severity := Debug
	switch {
	case outcome != "ok":
		level, severity = 1, Error
	case level == 1:
		severity = Info
	}
	if command != "" {
		l.Transportf(level, severity, "ssh", action, description, "command=%q outcome=%s elapsed=%s",
			command, outcome, time.Since(start).Round(time.Microsecond))
		return
	}
	l.Transportf(level, severity, "ssh", action, description, "outcome=%s elapsed=%s",
		outcome, time.Since(start).Round(time.Microsecond))
}
