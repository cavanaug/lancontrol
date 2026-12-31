// Package sshconn provides the platform-specific SSH client and raw channels.
// Device profiles own command framing, prompts, and native error translation.
package sshconn

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"time"
)

var (
	ErrPasswordAuth       = errors.New("SSH password authentication failed")
	ErrHostKeyUnavailable = errors.New("SSH could not record the verified host key")
	ErrHostKeyChanged     = errors.New("SSH host key differs from the original shell connection; connect explicitly after verifying trust")
	ErrOutputLimit        = errors.New("SSH command output exceeds the size limit")
)

// FrameEnd tests for the end of a response after bytes have been appended.
// previous is the size of the response before that append.
type FrameEnd func(response []byte, previous int) bool

// FramedShell exchanges bounded command frames using native PTY or pipe I/O.
// An unsuccessful exchange must not be reused. The caller serializes use.
type FramedShell interface {
	Exchange(context.Context, string, int, FrameEnd) (string, error)
	Close()
}

// OpenSSH resolves the native client for the current platform.
func OpenSSH() (string, error) {
	path, err := exec.LookPath(sshExecutable)
	if err != nil {
		return "", fmt.Errorf("SSH requires the local %s executable on PATH", sshExecutable)
	}
	return path, nil
}

// PTY is a raw, prompt-driven interactive channel. The caller serializes use.
type PTY interface {
	WriteCommand(context.Context, string) error
	Read() ([]byte, error)
	Close()
}

// PTYConfig supplies the native profile and fixed client settings. Record, if
// set, is for counting bytes in memory, not retaining command or response text.
type PTYConfig struct {
	Host, User, Binary, ExtraArgs, ProfileName string
	Port                                       uint16
	Profile                                    []byte
	Width, Height                              uint16
	Timeout                                    time.Duration
	Record                                     func(string)
}
