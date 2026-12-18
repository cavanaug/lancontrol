//go:build !windows

package netgear

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/scrapli/scrapligo/v2/cli"
	"github.com/scrapli/scrapligo/v2/logging"
	"github.com/scrapli/scrapligo/v2/options"
)

//go:embed gs308t_cli.yaml
var gs308tCLI []byte

type nativeCLI struct{ *cli.Cli }

func openNativeCLI(ctx context.Context, host string, port uint16, username, password string) (*nativeCLI, error) {
	session, err := cli.NewCli(host,
		options.WithTransportTelnet(),
		options.WithPort(port),
		options.WithDefinitionContent("netgear_gs308t", gs308tCLI),
		options.WithUsername(username),
		options.WithPassword(password),
		options.WithUsernamePattern(cliUsernamePattern),
		options.WithPasswordPattern(cliPasswordPattern),
		options.WithReturnChar("\r\n"),
		options.WithOperationTimeout(cliOperationTimeout),
		options.WithLogger(func(logging.LogLevel, string) {}),
	)
	if err != nil {
		return nil, fmt.Errorf("initialize NETGEAR Telnet transport: %w", err)
	}
	if _, err := session.Open(ctx); err != nil {
		return nil, errors.New("NETGEAR Telnet connection or login failed")
	}
	return &nativeCLI{session}, nil
}

func (s *nativeCLI) close() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	s.Close(ctx, cli.WithForceClose())
}

func (s *nativeCLI) getPrompt(ctx context.Context) (string, error) {
	result, err := s.GetPrompt(ctx)
	if err != nil {
		return "", err
	}
	return result.Result(), nil
}

func (s *nativeCLI) show(ctx context.Context, command, prompt, key string) (string, bool, error) {
	if key != "" {
		text, err := s.pagedShow(ctx, command, prompt, key)
		return text, false, err
	}
	result, err := s.SendInput(ctx, command)
	if err != nil {
		return "", false, err
	}
	return result.Result(), result.Failed(), nil
}

// The GS308T has no verified pagination-disable command. Let Scrapligo
// consume the session and send the native pager key when it sees a marker.
func (s *nativeCLI) pagedShow(ctx context.Context, command, prompt, key string) (string, error) {
	var pagerEnds []int
	pager := cli.NewReadCallback("gs308t pager", func(_ context.Context, session *cli.Cli, _, text string) error {
		if len(pagerEnds) > 0 && pagerEnds[len(pagerEnds)-1] == len(text) {
			return nil // A terminal erase sequence can add no processed text.
		}
		if len(text) > maxBody || len(pagerEnds) >= 512 {
			return errors.New("NETGEAR CLI response exceeded the page limit")
		}
		pagerEnds = append(pagerEnds, len(text))
		return session.Write(key)
	}, cli.WithContainsPattern(cliPagerPattern), cli.WithSearchDepth(16))
	done := cli.NewReadCallback("gs308t prompt", func(context.Context, *cli.Cli, string, string) error {
		return nil
	}, cli.WithContainsPattern(`(?m)^`+regexp.QuoteMeta(prompt)+`[ \t]*\z`),
		cli.WithSearchDepth(uint64(len(prompt)+4)), cli.WithCompletes())
	result, err := s.ReadWithCallbacks(ctx, command, pager, done)
	if err != nil {
		return "", err
	}
	text := result.Result()
	var body strings.Builder
	start := 0
	for _, end := range pagerEnds {
		if end > len(text) {
			return "", errors.New("invalid NETGEAR CLI pager output")
		}
		lineStart := strings.LastIndexByte(text[:end], '\n') + 1
		if lineStart < start {
			return "", errors.New("invalid NETGEAR CLI pager output")
		}
		body.WriteString(text[start:lineStart])
		start = end
	}
	body.WriteString(text[start:])
	return body.String(), nil
}
