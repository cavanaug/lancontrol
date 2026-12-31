package sshconn

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
)

var (
	ErrConnection = errors.New("SSH connection or host key verification failed")
	ErrPrompt     = errors.New("SSH did not return the initial CLI prompt")
	ErrTrustFile  = errors.New("SSH trust file must be an existing absolute known_hosts file")
)

// PasswordShellConfig describes a password-authenticated interactive SSH shell.
// InitialPrompt is the device profile's anchored match for the initial prompt.
// KnownHosts, if set, replaces the default trust sources; ExpectedHostKey pins
// a reconnect in addition to the normal known_hosts check.
type PasswordShellConfig struct {
	Host, User                  string
	Port                        uint16
	KnownHosts, ExpectedHostKey string
	TrackHostKey                bool
	ProfileName                 string
	Profile                     []byte
	InitialPrompt               *regexp.Regexp
	Width, Height               uint16
	MaxStartupBytes             int
}

// OpenPasswordShell opens an authenticated remote PTY. The provider is called
// only after the host key is verified on that same connection.
func OpenPasswordShell(ctx context.Context, cfg PasswordShellConfig, provide func() (string, error)) (PTY, string, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", "", err
	}
	if provide == nil {
		return nil, "", "", ErrPasswordAuth
	}
	if cfg.KnownHosts != "" {
		if !filepath.IsAbs(cfg.KnownHosts) || strings.ContainsFunc(cfg.KnownHosts, unicode.IsControl) {
			return nil, "", "", ErrTrustFile
		}
		if info, err := os.Stat(cfg.KnownHosts); err != nil || !info.Mode().IsRegular() {
			return nil, "", "", ErrTrustFile
		}
	}
	return openPasswordShell(ctx, cfg, provide)
}

func getPassword(ctx context.Context, provide func() (string, error)) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	type credential struct {
		secret string
		err    error
	}
	result := make(chan credential, 1)
	go func() {
		password, err := provide()
		result <- credential{password, err}
	}()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case got := <-result:
		if err := ctx.Err(); err != nil {
			return "", err
		}
		// Keep the same input policy in both backends, including the limit
		// needed for an atomic exchange on the Unix askpass FIFO.
		if got.err != nil || got.secret == "" || len(got.secret) > 511 || strings.ContainsAny(got.secret, "\x00\r\n") {
			return "", ErrPasswordAuth
		}
		return got.secret, nil
	}
}

func contextOr(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}
