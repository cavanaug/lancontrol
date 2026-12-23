// Package debuglog owns the opt-in, per-invocation diagnostic file.
package debuglog

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type contextKey struct{}

type Logger struct {
	level int
	log   *log.Logger
}

func FromContext(ctx context.Context) *Logger {
	logger, _ := ctx.Value(contextKey{}).(*Logger)
	return logger
}

func (l *Logger) Enabled(level int) bool { return l != nil && l.level >= level }

// Printf is for diagnostic metadata only. Callers must not pass raw arguments,
// protocol headers or bodies, or error text that may contain those values.
func (l *Logger) Printf(level int, format string, args ...any) {
	if l.Enabled(level) {
		l.log.Printf(format, args...)
	}
}

// Start consumes leading debug options before subcommand dispatch.
func Start(ctx context.Context, args []string, program string, stderr io.Writer) (context.Context, []string, func(bool), error) {
	options, args, err := parseOptions(args)
	if err != nil || options.level == 0 {
		return ctx, args, nil, err
	}
	now := time.Now()
	writer := stderr
	var file *os.File
	if options.output != "stderr" {
		file, err = openLogFile(options.output, program, now)
		if err != nil {
			return ctx, args, nil, err
		}
		writer = file
		fmt.Fprintln(stderr, "Debug log:", file.Name())
	}
	logger := &Logger{level: options.level, log: log.New(writer, "", log.LstdFlags|log.Lmicroseconds|log.LUTC)}
	logger.Printf(1, "start program=%s command=%s level=%d", program, commandName(args), logger.level)
	return context.WithValue(ctx, contextKey{}, logger), args, func(success bool) {
		outcome := "failed"
		if success {
			outcome = "ok"
		}
		logger.Printf(1, "finish outcome=%s elapsed=%s", outcome, time.Since(now).Round(time.Microsecond))
		if file != nil {
			_ = file.Close()
		}
	}, nil
}

type options struct {
	level  int
	output string
}

func parseOptions(args []string) (options, []string, error) {
	var opts options
	for len(args) != 0 {
		flag, value, inline := strings.Cut(args[0], "=")
		if flag != "--debug" && flag != "--debug-output" {
			break
		}
		args = args[1:]
		if !inline && len(args) != 0 && !strings.HasPrefix(args[0], "-") {
			value, args = args[0], args[1:]
		}
		switch flag {
		case "--debug":
			if opts.level != 0 {
				return opts, args, errors.New("--debug can be specified only once")
			}
			if value != "1" && value != "2" && value != "3" {
				return opts, args, errors.New("--debug requires a level of 1, 2, or 3")
			}
			opts.level = int(value[0] - '0')
		case "--debug-output":
			if opts.output != "" {
				return opts, args, errors.New("--debug-output can be specified only once")
			}
			if value == "" {
				return opts, args, errors.New("--debug-output requires stderr or a directory")
			}
			opts.output = value
		}
	}
	if opts.level == 0 && opts.output != "" {
		return opts, args, errors.New("--debug-output requires --debug")
	}
	return opts, args, nil
}

func openLogFile(dir, program string, now time.Time) (*os.File, error) {
	if dir == "" {
		base := os.Getenv("XDG_STATE_HOME")
		if !filepath.IsAbs(base) {
			home, err := os.UserHomeDir()
			if err != nil {
				return nil, fmt.Errorf("locate debug log: %w", err)
			}
			base = filepath.Join(home, ".local", "state")
		}
		dir = filepath.Join(base, "lancontrol", "logs")
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("locate debug log directory: %w", err)
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, fmt.Errorf("create debug log directory: %w", err)
	}
	file, err := os.CreateTemp(dir, program+"-"+now.UTC().Format("20060102T150405Z")+"-*.log")
	if err != nil {
		return nil, fmt.Errorf("create debug log: %w", err)
	}
	return file, nil
}

func commandName(args []string) string {
	if len(args) == 0 {
		return "default"
	}
	switch args[0] {
	case "api", "command", "connect", "devices", "shell":
		return args[0]
	case "--version":
		return "version"
	case "--help", "-h", "help":
		return "help"
	default:
		return "other"
	}
}

// Origin excludes userinfo, paths, queries, and fragments.
func Origin(target *url.URL) string {
	return (&url.URL{Scheme: target.Scheme, Host: target.Host}).String()
}

// DeviceIdentity contains the already-qualified model and revision metadata.
type DeviceIdentity struct {
	Vendor, Model, Hardware, Board, Firmware, Boot string
}

// LogFields returns quoted fields suitable for appending to a log message.
func (id DeviceIdentity) LogFields() string {
	var fields strings.Builder
	for _, field := range []struct{ name, value string }{
		{"vendor", id.Vendor}, {"model", id.Model}, {"hardware", id.Hardware},
		{"board", id.Board}, {"firmware", id.Firmware}, {"boot", id.Boot},
	} {
		if field.value != "" && field.value != "not reported" {
			fmt.Fprintf(&fields, " %s=%q", field.name, field.value)
		}
	}
	return fields.String()
}

// SSHQualification records the result of opening a device through an SSH driver.
func SSHQualification(ctx context.Context, target, driver string, id DeviceIdentity, err error) {
	logger := FromContext(ctx)
	if !logger.Enabled(1) {
		return
	}
	if !strings.Contains(target, "://") {
		if net.ParseIP(target) != nil && strings.Contains(target, ":") {
			target = "[" + target + "]"
		}
		target = "ssh://" + target
	}
	endpoint, parseErr := url.Parse(target)
	if parseErr != nil || endpoint.Scheme != "ssh" || endpoint.Hostname() == "" {
		return
	}
	if endpoint.Port() == "" {
		endpoint.Host = net.JoinHostPort(endpoint.Hostname(), "22")
	}
	logger.Printf(1, "ssh qualification target=%s driver=%q%s outcome=%s", Origin(endpoint), driver, id.LogFields(), Outcome(err))
}

// Outcome classifies common transport errors without logging their text.
func Outcome(err error) string {
	var dns *net.DNSError
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, os.ErrDeadlineExceeded):
		return "timeout"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection_refused"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "connection_closed"
	case errors.As(err, &dns):
		return "dns_error"
	default:
		return "failed"
	}
}
