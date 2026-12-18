//go:build !windows

package openwrtssh

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"time"

	"github.com/scrapli/scrapligo/v2/cli"
	"github.com/scrapli/scrapligo/v2/logging"
	"github.com/scrapli/scrapligo/v2/options"
)

//go:embed shell.yaml
var shellProfile []byte

const sshExecutable = "ssh"

type scrapliShell struct{ *cli.Cli }

func (s *Session) openShell(ctx context.Context) error {
	transport, err := cli.NewCli(s.host,
		options.WithDefinitionContent("openwrt_shell", shellProfile),
		options.WithTransportBin(),
		options.WithBinTransportBinOverride(s.binary),
		options.WithBinTransportStrictKey(),
		options.WithBinTransportExtraArgs(sshPolicy+" -o RequestTTY=force"),
		options.WithBypassInSessionAuth(),
		options.WithUsername(s.user),
		options.WithPort(s.port),
		options.WithTermWidth(2000),
		options.WithOperationTimeout(readTimeout),
		options.WithLogger(func(logging.LogLevel, string) {}),
	)
	if err != nil {
		return fmt.Errorf("initialize OpenWrt SSH transport: %w", err)
	}
	s.shell = &scrapliShell{transport}
	if _, err := transport.Open(ctx); err != nil {
		return errSSHConnection
	}
	return nil
}

func (s *scrapliShell) close() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	s.Close(ctx, cli.WithForceClose())
}

func (s *scrapliShell) readFrame(ctx context.Context, input, end string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := s.WriteAndReturn(input); err != nil {
		return "", err
	}
	maxTrailer := len(end) + len("\n255\r\n")
	trailer := frameTrailer(end)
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
			return "", errors.New("OpenWrt command output exceeds the size limit")
		}
		start := max(0, output.Len()-maxTrailer)
		output.Write(chunk)
		if trailer.Match(output.Bytes()[start:]) {
			return output.String(), nil
		}
	}
	return "", ctx.Err()
}
