package sshconn

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"os/exec"
)

type pipeShell struct {
	command *exec.Cmd
	input   io.WriteCloser
	output  *bufio.Reader
}

// StartPipeShell launches a client with separate stdin and stdout.
func StartPipeShell(command *exec.Cmd) (*pipeShell, error) {
	input, err := command.StdinPipe()
	if err != nil {
		return nil, err
	}
	output, err := command.StdoutPipe()
	if err != nil {
		input.Close()
		return nil, err
	}
	if err := command.Start(); err != nil {
		return nil, err
	}
	return &pipeShell{command: command, input: input, output: bufio.NewReader(output)}, nil
}

func (s *pipeShell) Close() {
	_ = s.command.Process.Kill()
	_ = s.input.Close()
	_ = s.command.Wait()
}

func (s *pipeShell) Exchange(ctx context.Context, input string, maxOutput int, complete FrameEnd) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	// Terminate ssh on cancellation to unblock either pipe. No subsequent read
	// may reuse a partially consumed frame.
	stop := context.AfterFunc(ctx, func() { _ = s.command.Process.Kill() })
	defer stop()

	if _, err := io.WriteString(s.input, input+"\n"); err != nil {
		return "", err
	}
	var output bytes.Buffer
	for {
		chunk, err := s.output.ReadSlice('\n')
		if output.Len()+len(chunk) > maxOutput {
			return "", ErrOutputLimit
		}
		previous := output.Len()
		output.Write(chunk)
		if err == nil && complete(output.Bytes(), previous) {
			return output.String(), ctx.Err()
		}
		if err != nil && !errors.Is(err, bufio.ErrBufferFull) {
			return "", err
		}
	}
}
