//go:build !windows

package sshconn

import (
	"context"
	"time"

	"github.com/scrapli/scrapligo/v2/cli"
	"github.com/scrapli/scrapligo/v2/logging"
	"github.com/scrapli/scrapligo/v2/options"
)

const sshExecutable = "ssh"

type scrapliPTY struct{ *cli.Cli }

// newLocalPTY creates an unopened Scrapligo session using the supplied profile.
func newLocalPTY(cfg PTYConfig) (*scrapliPTY, error) {
	opts := []options.Option{
		options.WithDefinitionContent(cfg.ProfileName, cfg.Profile),
		options.WithTransportBin(), options.WithBinTransportBinOverride(cfg.Binary),
		options.WithBinTransportStrictKey(), options.WithBypassInSessionAuth(),
		options.WithUsername(cfg.User), options.WithPort(cfg.Port),
		options.WithLogger(func(logging.LogLevel, string) {}),
	}
	if cfg.ExtraArgs != "" {
		opts = append(opts, options.WithBinTransportExtraArgs(cfg.ExtraArgs))
	}
	if cfg.Width != 0 {
		opts = append(opts, options.WithTermWidth(cfg.Width))
	}
	if cfg.Height != 0 {
		opts = append(opts, options.WithTermHeight(cfg.Height))
	}
	if cfg.Timeout != 0 {
		opts = append(opts, options.WithOperationTimeout(cfg.Timeout))
	}
	if cfg.Record != nil {
		opts = append(opts, options.WithSessionRecorderCallback(cfg.Record))
	}
	c, err := cli.NewCli(cfg.Host, opts...)
	if err != nil {
		return nil, err
	}
	return &scrapliPTY{c}, nil
}

func (p *scrapliPTY) Open(ctx context.Context) (string, error) {
	result, err := p.Cli.Open(ctx)
	if err != nil {
		return "", err
	}
	return result.Result(), nil
}

func (p *scrapliPTY) Read() ([]byte, error) { return p.Cli.Read() }

func (p *scrapliPTY) WriteCommand(ctx context.Context, input string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return p.WriteAndReturn(input)
}

func (p *scrapliPTY) Close() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, _ = p.Cli.Close(ctx, cli.WithForceClose())
}
