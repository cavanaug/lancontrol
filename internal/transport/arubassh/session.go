// Package arubassh runs Aruba Instant CLI commands in a verified SSH PTY.
package arubassh

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"net/netip"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/cavanaug/lancontrol/internal/debuglog"
	"github.com/cavanaug/lancontrol/internal/transport/sshconn"
)

//go:embed instant.yaml
var definition []byte

const (
	maxOutput      = 2 << 20
	dialTimeout    = 10 * time.Second
	commandTimeout = 10 * time.Second
	pollInterval   = 10 * time.Millisecond
	knownHostsEnv  = "LANCONTROL_ARUBA_KNOWN_HOSTS"
)

var (
	errConnection  = errors.New("Aruba SSH connection failed; verify the endpoint and its OpenSSH known_hosts key")
	errAuth        = sshconn.ErrPasswordAuth
	errLogin       = errors.New("Aruba SSH authentication or initial CLI prompt failed")
	errPrompt      = errors.New("Aruba SSH did not return a complete CLI prompt")
	errOutputLimit = errors.New("Aruba SSH response exceeds the size limit")
	errPaged       = errors.New("Aruba SSH response stopped at a pager")
	errRejected    = errors.New("Aruba CLI rejected the command")
	errClosed      = errors.New("Aruba SSH session is closed")
	errTrustPath   = errors.New("LANCONTROL_ARUBA_KNOWN_HOSTS must name an existing absolute known_hosts file without control or OpenSSH substitution characters")
	dnsHost        = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,252}$`)
	userName       = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.@-]{0,127}$`)
	initialPrompt  = regexp.MustCompile(`^([A-Za-z0-9_.:-]{1,128})#[ 	]*$`)
	// The command-level driver owns the transition sequence; the SSH reader
	// accepts only Instant modes with the session's original prompt name.
	modeSuffix     = `(?:[ 	]*\((?:config|(?:SSID Profile|Access Rule|MPSK-local) "[^"\r\n]{0,128}")\)[ 	]*)?#[ 	]*$`
	commandFailure = regexp.MustCompile(`(?im)^[ \t]*(?:%[ \t]*|Error:[ \t]*|Invalid input\b|Invalid command\b|Unknown command\b|Incomplete command\b|Ambiguous command\b|Command not found\b)`)
)

// Session serializes commands in one Aruba Instant SSH shell.
type Session struct {
	slot        chan struct{}
	cli         sshconn.PTY // guarded by slot
	prompt      *regexp.Regexp
	initialName string
	hostKey     string
	reconnect   *sshEndpoint
	debug       *debuglog.Logger
}

// Dial opens a password-authenticated interactive SSH session. A zero port
// uses 22. Host keys must already be in OpenSSH's default known_hosts files.
// LANCONTROL_ARUBA_KNOWN_HOSTS can instead select an absolute path to one
// pre-provisioned known_hosts file, with no fallback to the default files.
// Neither path modifies host trust. User ssh_config redirections,
// multiplexing, and trust-on-first-use are not used. The password provider is
// called only after the host key is verified on the same connection.
func Dial(ctx context.Context, host, username string, port uint16, password func() (string, error)) (*Session, error) {
	return dial(ctx, host, username, port, password, os.Getenv(knownHostsEnv))
}

func dial(ctx context.Context, host, username string, port uint16, password func() (string, error), knownHosts string) (_ *Session, err error) {
	if finish := debuglog.FromContext(ctx).StartSSH("connect"); finish != nil {
		defer func() { finish(err) }()
	}
	return dialPinned(ctx, host, username, port, password, knownHosts, false, "")
}

type sshEndpoint struct {
	host, username, knownHosts string
	port                       uint16
	password                   func(context.Context) (string, error)
}

// DialReconnectable also captures the exact verified key for the shell's
// lifetime. Redial uses the same endpoint, trust source and negotiated key.
func DialReconnectable(ctx context.Context, host, username string, port uint16, password func(context.Context) (string, error)) (_ *Session, err error) {
	if finish := debuglog.FromContext(ctx).StartSSH("connect"); finish != nil {
		defer func() { finish(err) }()
	}
	if password == nil {
		return nil, errAuth
	}
	endpoint := &sshEndpoint{host: host, username: username, port: port, knownHosts: os.Getenv(knownHostsEnv), password: password}
	return endpoint.dial(ctx, "")
}

func (e *sshEndpoint) dial(ctx context.Context, key string) (*Session, error) {
	s, err := dialPinned(ctx, e.host, e.username, e.port, func() (string, error) { return e.password(ctx) }, e.knownHosts, true, key)
	if err == nil {
		s.reconnect = e
	}
	return s, err
}

func dialPinned(ctx context.Context, host, username string, port uint16, password func() (string, error), knownHosts string, trackHostKey bool, expectedHostKey string) (*Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, err := netip.ParseAddr(host); err != nil && !dnsHost.MatchString(host) || !userName.MatchString(username) {
		return nil, errors.New("invalid Aruba SSH host or username")
	}
	if password == nil {
		return nil, errAuth
	}
	if port == 0 {
		port = 22
	}
	ctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	channel, prompt, key, err := sshconn.OpenPasswordShell(ctx, sshconn.PasswordShellConfig{
		Host: host, User: username, Port: port,
		KnownHosts: knownHosts, TrackHostKey: trackHostKey, ExpectedHostKey: expectedHostKey,
		ProfileName: "aruba_instant", Profile: definition, InitialPrompt: initialPrompt,
		Width: 512, Height: 200, MaxStartupBytes: maxOutput,
	}, password)
	if err != nil {
		switch {
		case errors.Is(err, sshconn.ErrTrustFile):
			return nil, errTrustPath
		case errors.Is(err, sshconn.ErrConnection):
			return nil, errConnection
		case errors.Is(err, sshconn.ErrPrompt):
			return nil, errLogin
		case errors.Is(err, sshconn.ErrOutputLimit):
			return nil, errOutputLimit
		default:
			return nil, err
		}
	}
	base := initialPrompt.FindStringSubmatch(prompt)[1]
	return &Session{
		cli: channel, slot: make(chan struct{}, 1), debug: debuglog.FromContext(ctx),
		initialName: base, hostKey: key, prompt: regexp.MustCompile(`^` + regexp.QuoteMeta(base) + modeSuffix),
	}, nil
}

// IsOpen reports whether this transport has been closed. An idle loss may
// first be detected by the next Command, which closes an unframed PTY.
func (s *Session) IsOpen() bool {
	s.slot <- struct{}{}
	defer func() { <-s.slot }()
	return s.cli != nil
}

// Redial opens a fresh, pinned PTY and verifies the original EXEC prompt
// identity. The caller must requalify the authenticated device before use.
func (s *Session) Redial(ctx context.Context) (_ *Session, err error) {
	if finish := s.logger(ctx).StartSSH("reconnect"); finish != nil {
		defer func() { finish(err) }()
	}
	if s.reconnect == nil {
		return nil, errors.New("Aruba SSH reconnect is not enabled")
	}
	next, err := s.reconnect.dial(ctx, s.hostKey)
	if err != nil {
		return nil, err
	}
	if next.initialName != s.initialName {
		next.Close()
		return nil, errors.New("Aruba SSH EXEC prompt identity differs from the original shell connection")
	}
	if next.debug == nil {
		next.debug = s.debug
	}
	return next, nil
}

// Close terminates the SSH session. It is safe to call more than once.
func (s *Session) Close() {
	s.slot <- struct{}{}
	defer func() { <-s.slot }()
	s.closeLocked()
}

func (s *Session) closeLocked() {
	if s.cli == nil {
		return
	}
	s.cli.Close()
	s.cli = nil
}

// Command sends one trusted native CLI line and returns its response without
// command echo or the prompt. Loss of command framing closes the session;
// a command is never retried. Callers must not pass user-supplied CLI syntax.
func (s *Session) Command(ctx context.Context, command string) (_ string, commandErr error) {
	sent := false
	if logger := s.logger(ctx); logger.Enabled(1) {
		label := debugCommandName(command)
		description := debuglog.Description(ctx, "Run CLI command")
		start := time.Now()
		defer func() {
			outcome := debuglog.Outcome(commandErr)
			switch {
			case errors.Is(commandErr, errRejected):
				outcome = "rejected"
			case commandErr != nil && !sent && outcome == "failed":
				outcome = "not_sent"
			}
			logger.SSHResult(2, "command", description, label, outcome, start)
		}()
	}
	if strings.TrimSpace(command) == "" || len(command) > 4096 || strings.ContainsFunc(command, unicode.IsControl) {
		return "", errors.New("invalid Aruba CLI command")
	}
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case s.slot <- struct{}{}:
		defer func() { <-s.slot }()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if s.cli == nil {
		return "", errClosed
	}
	sent = true
	if err := s.cli.WriteCommand(ctx, command); err != nil {
		s.closeLocked()
		return "", contextOr(ctx, errPrompt)
	}
	body, err := readCommandOutput(ctx, s.cli, s.prompt, strings.TrimSpace(command))
	if err != nil {
		s.closeLocked()
		return "", err
	}
	body = strings.ReplaceAll(body, "\r", "")
	if commandFailure.MatchString(body) {
		return "", errRejected
	}
	return strings.Trim(body, "\n"), nil
}

func (s *Session) logger(ctx context.Context) *debuglog.Logger {
	if logger := debuglog.FromContext(ctx); logger != nil {
		return logger
	}
	return s.debug
}

func contextOr(ctx context.Context, fallback error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return fallback
}

// Bound the raw channel reads. Require the command echo before accepting an
// unterminated final prompt, so a queued prompt cannot complete a new write.
func readCommandOutput(ctx context.Context, c sshconn.PTY, pattern *regexp.Regexp, command string) (string, error) {
	var out bytes.Buffer
	lineStart, bodyStart := 0, -1
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		chunk, err := c.Read()
		if err != nil {
			return "", contextOr(ctx, errPrompt)
		}
		if len(chunk) == 0 {
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-ticker.C:
			}
			continue
		}
		last := out.Len()
		if last+len(chunk) > maxOutput {
			return "", errOutputLimit
		}
		out.Write(chunk)
		if bytes.Contains(out.Bytes()[max(0, last-7):], []byte("--More--")) {
			return "", errPaged
		}
		for searchStart := max(last, lineStart); bodyStart < 0; searchStart = lineStart {
			newline := bytes.IndexByte(out.Bytes()[searchStart:], '\n')
			if newline < 0 {
				break
			}
			end := searchStart + newline
			if end-lineStart <= len(command)+512 {
				line := strings.TrimSpace(string(out.Bytes()[lineStart:end]))
				prefix, ok := strings.CutSuffix(line, command)
				if ok && (prefix == "" || pattern.MatchString(prefix)) {
					bodyStart = end + 1
				}
			}
			lineStart = end + 1
		}
		if bodyStart < 0 {
			continue
		}
		if newline := bytes.LastIndexByte(out.Bytes()[max(last, lineStart):], '\n'); newline >= 0 {
			lineStart = max(last, lineStart) + newline + 1
		}
		line := out.Bytes()[lineStart:]
		// Keep the prompt match bounded even for an oversized unbroken line.
		if len(line) <= 512 && pattern.Match(line) {
			return string(out.Bytes()[bodyStart:lineStart]), nil
		}
	}
}
