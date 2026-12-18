package openwrtssh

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

func startPipeShell(command *exec.Cmd) (*pipeShell, error) {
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

func (s *pipeShell) close() {
	_ = s.command.Process.Kill()
	_ = s.input.Close()
	_ = s.command.Wait()
}

func (s *pipeShell) readFrame(ctx context.Context, input, end string) (string, error) {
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
	trailer := frameTrailer(end)
	var output bytes.Buffer
	for {
		chunk, err := s.output.ReadSlice('\n')
		if output.Len()+len(chunk) > maxOutput {
			return "", errors.New("OpenWrt command output exceeds the size limit")
		}
		start := max(0, output.Len()-1)
		output.Write(chunk)
		if err == nil && trailer.Match(output.Bytes()[start:]) {
			return output.String(), ctx.Err()
		}
		if err != nil && !errors.Is(err, bufio.ErrBufferFull) {
			return "", err
		}
	}
}
