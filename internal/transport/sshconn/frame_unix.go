//go:build !windows

package sshconn

import (
	"bytes"
	"context"
	"time"
)

type ptyShell struct{ PTY }

// OpenFramedShell opens and authenticates a prompt-based channel on Unix.
func OpenFramedShell(ctx context.Context, cfg PTYConfig, _ []string) (FramedShell, bool, error) {
	channel, err := newLocalPTY(cfg)
	if err != nil {
		return nil, false, err
	}
	if _, err := channel.Open(ctx); err != nil {
		channel.Close()
		return nil, false, err
	}
	return &ptyShell{channel}, false, nil
}

func (s *ptyShell) Exchange(ctx context.Context, input string, maxOutput int, complete FrameEnd) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := s.WriteCommand(ctx, input); err != nil {
		return "", err
	}
	var output bytes.Buffer
	wait := time.NewTicker(10 * time.Millisecond)
	defer wait.Stop()
	for ctx.Err() == nil {
		chunk, err := s.Read()
		if err != nil {
			return "", err
		}
		if len(chunk) == 0 {
			select {
			case <-ctx.Done():
			case <-wait.C:
			}
			continue
		}
		if output.Len()+len(chunk) > maxOutput {
			return "", ErrOutputLimit
		}
		previous := output.Len()
		output.Write(chunk)
		if complete(output.Bytes(), previous) {
			return output.String(), nil
		}
	}
	return "", ctx.Err()
}
