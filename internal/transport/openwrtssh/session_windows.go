package openwrtssh

import (
	"context"
	"os/exec"
)

const sshExecutable = "ssh.exe"

func (s *Session) openShell(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	shell, err := startPipeShell(exec.Command(s.binary, s.execArgs("exec sh -s")...))
	if err != nil {
		return errSSHConnection
	}
	s.shell = shell
	// Start only launches the client; a complete frame confirms authentication
	// and that the remote shell is ready.
	if _, err := s.Read(ctx, "SSH startup", ":"); err != nil {
		return errSSHConnection
	}
	return nil
}
