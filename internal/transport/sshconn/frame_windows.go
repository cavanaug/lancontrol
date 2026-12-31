package sshconn

import (
	"context"
	"os/exec"
)

// OpenFramedShell launches the native client without a PTY on Windows.
// The profile must prove readiness with a complete response frame.
func OpenFramedShell(ctx context.Context, cfg PTYConfig, pipeArgs []string) (FramedShell, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	channel, err := StartPipeShell(exec.Command(cfg.Binary, pipeArgs...))
	if err != nil {
		return nil, false, err
	}
	return channel, true, nil
}
