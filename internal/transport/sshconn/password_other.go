//go:build !linux && !darwin && !windows && !lanctl_portable_password_ssh

package sshconn

import (
	"context"
	"errors"
)

func openPasswordShell(context.Context, PasswordShellConfig, func() (string, error)) (PTY, string, string, error) {
	return nil, "", "", errors.New("interactive SSH password sessions are unavailable on this platform")
}
