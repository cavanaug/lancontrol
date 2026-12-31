// Package sshmgmt is the driver entry point for verified device SSH sessions.
package sshmgmt

import (
	"context"
	"errors"
	"io"
	"strings"

	"github.com/cavanaug/lancontrol/internal/debuglog"
	"github.com/cavanaug/lancontrol/internal/transport/arubassh"
	"github.com/cavanaug/lancontrol/internal/transport/openwrtssh"
)

// Commander sends trusted device syntax with a fixed diagnostic description.
// It does not imply binary I/O, transactions, or reconnect support.
type Commander interface {
	Command(ctx context.Context, description, native string) (string, error)
}

type Streamer interface {
	Transfer(ctx context.Context, description, bootID, script string, input io.Reader, output io.Writer) error
}

type OpenWrtSession struct{ native *openwrtssh.Session }
type ArubaSession struct{ native *arubassh.Session }

var errDescription = errors.New("SSH operation requires a description")

func DialOpenWrt(ctx context.Context, host, username string, port uint16) (*OpenWrtSession, error) {
	session, err := openwrtssh.Dial(ctx, host, username, port)
	if err != nil {
		return nil, err
	}
	return &OpenWrtSession{native: session}, nil
}

// Command runs a trusted read-only shell command on the persistent session.
func (s *OpenWrtSession) Command(ctx context.Context, description, native string) (string, error) {
	if strings.TrimSpace(description) == "" {
		return "", errDescription
	}
	return s.native.Read(ctx, description, native)
}

// Transfer provides binary-safe streams. An upload can still read an
// acknowledgement from output; a download has no input stream.
func (s *OpenWrtSession) Transfer(ctx context.Context, description, bootID, script string, input io.Reader, output io.Writer) error {
	if strings.TrimSpace(description) == "" {
		return errDescription
	}
	return s.native.Transfer(ctx, description, bootID, script, input, output)
}

func (s *OpenWrtSession) RunTransaction(ctx context.Context, description, bootID, script string, verify func(context.Context, string)) (string, error) {
	if strings.TrimSpace(description) == "" {
		return "not_started", errDescription
	}
	return s.native.RunTransaction(ctx, description, bootID, script, verify)
}

func (s *OpenWrtSession) IsOpen() bool { return s.native.IsOpen() }
func (s *OpenWrtSession) Close()       { s.native.Close() }

// DialAruba opens an interactive CLI session using a password. The caller
// handles reconnectable session recovery between commands.
func DialAruba(ctx context.Context, host, username string, port uint16, password func() (string, error)) (*ArubaSession, error) {
	session, err := arubassh.Dial(ctx, host, username, port, password)
	if err != nil {
		return nil, err
	}
	return &ArubaSession{native: session}, nil
}

func DialArubaReconnectable(ctx context.Context, host, username string, port uint16, password func(context.Context) (string, error)) (*ArubaSession, error) {
	session, err := arubassh.DialReconnectable(ctx, host, username, port, password)
	if err != nil {
		return nil, err
	}
	return &ArubaSession{native: session}, nil
}

func (s *ArubaSession) Redial(ctx context.Context) (*ArubaSession, error) {
	session, err := s.native.Redial(ctx)
	if err != nil {
		return nil, err
	}
	return &ArubaSession{native: session}, nil
}

func (s *ArubaSession) Command(ctx context.Context, description, native string) (string, error) {
	if strings.TrimSpace(description) == "" {
		return "", errDescription
	}
	return s.native.Command(debuglog.WithDescription(ctx, description), native)
}

func (s *ArubaSession) IsOpen() bool { return s.native.IsOpen() }
func (s *ArubaSession) Close()       { s.native.Close() }
