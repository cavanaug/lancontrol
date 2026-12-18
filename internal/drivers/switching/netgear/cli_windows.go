package netgear

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/scrapli/scrapligo/driver/generic"
	"github.com/scrapli/scrapligo/driver/options"
)

type nativeCLI struct {
	*generic.Driver
	conn   net.Conn
	prompt string
}

var (
	cliPrivilegedPrompt = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9._-]{0,63}#[ \t]*$`)
	windowsUsername     = regexp.MustCompile(cliUsernamePattern)
	windowsPassword     = regexp.MustCompile(cliPasswordPattern)
	windowsPager        = regexp.MustCompile(cliPagerPattern)
)

func openNativeCLI(ctx context.Context, host string, port uint16, username, password string) (*nativeCLI, error) {
	ctx, cancel := context.WithTimeout(ctx, cliOperationTimeout)
	defer cancel()
	failure := errors.New("NETGEAR Telnet connection or login failed")
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(int(port))))
	if err != nil {
		return nil, failure
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	driver, err := generic.NewDriver(host,
		options.WithPort(int(port)),
		options.WithReturnChar("\r\n"),
		// The v1 built-in Telnet transport cannot cancel dial or negotiation.
		// Keep Scrapligo's channel on a socket owned by this login context.
		options.WithCustomTransport(&windowsTelnet{Conn: conn, reader: bufio.NewReader(conn)}),
	)
	if err != nil {
		conn.Close()
		return nil, failure
	}
	if err := driver.Open(); err != nil {
		conn.Close()
		return nil, failure
	}
	session := &nativeCLI{Driver: driver, conn: conn}
	if err := session.login(ctx, username, password); err != nil || !stop() {
		session.close()
		return nil, failure
	}
	return session, nil
}

func (s *nativeCLI) login(ctx context.Context, username, password string) error {
	for {
		_, marker, err := s.readUntil(ctx, maxBody, cliPrivilegedPrompt, windowsUsername, windowsPassword)
		if err != nil {
			return err
		}
		if cliPrivilegedPrompt.MatchString(marker) {
			s.prompt = marker
			return nil
		}
		var credential string
		if windowsUsername.MatchString(marker) {
			credential, username = username, ""
		} else {
			credential, password = password, ""
		}
		if credential == "" {
			return errors.New("repeated NETGEAR credential prompt")
		}
		if err := s.Channel.WriteAndReturn([]byte(credential), true); err != nil {
			return err
		}
	}
}

func (s *nativeCLI) close() {
	// Close the socket before Scrapligo joins the reader.
	_ = s.conn.Close()
	_ = s.Close()
}

func (s *nativeCLI) getPrompt(ctx context.Context) (string, error) {
	return s.prompt, ctx.Err()
}

func (s *nativeCLI) show(ctx context.Context, command, prompt, key string) (string, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, cliOperationTimeout)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = s.conn.Close() })
	defer stop()

	if err := s.Channel.Write([]byte(command), false); err != nil {
		return "", false, err
	}
	echo := regexp.MustCompile(regexp.QuoteMeta(command) + `\z`)
	if _, _, err := s.readUntil(ctx, maxBody, echo); err != nil {
		return "", false, err
	}
	if err := s.Channel.WriteReturn(); err != nil {
		return "", false, err
	}

	promptPattern := regexp.MustCompile(`^` + regexp.QuoteMeta(prompt) + `[ \t]*$`)
	patterns := []*regexp.Regexp{promptPattern}
	if key != "" {
		patterns = append(patterns, windowsPager)
	}
	var body strings.Builder
	remaining := maxBody
	for page := 0; page <= 512; page++ {
		text, marker, err := s.readUntil(ctx, remaining, patterns...)
		if err != nil {
			return "", false, err
		}
		body.WriteString(text)
		if promptPattern.MatchString(marker) {
			if !stop() {
				return "", false, ctx.Err()
			}
			result := body.String()
			rejected := key == "" && (strings.Contains(result, "Unknown command") ||
				strings.Contains(result, "Invalid input") || strings.Contains(result, "VID is out of range"))
			return result, rejected, nil
		}
		remaining -= len(text) + len(marker)
		if page < 512 {
			if err := s.Channel.Write([]byte(key), false); err != nil {
				return "", false, err
			}
		}
	}
	return "", false, errors.New("NETGEAR CLI response exceeded the page limit")
}

// Scrapligo supplies cleaned terminal bytes. Only the final line can be the
// current echo, prompt, or pager marker; bound the response on every read.
func (s *nativeCLI) readUntil(ctx context.Context, limit int, patterns ...*regexp.Regexp) (string, string, error) {
	var text []byte
	lastLine := 0
	wait := time.NewTicker(time.Millisecond)
	defer wait.Stop()
	for ctx.Err() == nil {
		chunk, err := s.Channel.Read()
		if err != nil {
			return "", "", err
		}
		if len(chunk) == 0 {
			select {
			case <-ctx.Done():
			case <-wait.C:
			}
			continue
		}
		if len(text)+len(chunk) > limit {
			return "", "", errors.New("NETGEAR CLI response exceeded the size limit")
		}
		if end := bytes.LastIndexByte(chunk, '\n'); end >= 0 {
			lastLine = len(text) + end + 1
		}
		text = append(text, chunk...)
		for _, pattern := range patterns {
			if pattern.Match(text[lastLine:]) {
				return string(text[:lastLine]), string(text[lastLine:]), nil
			}
		}
	}
	return "", "", ctx.Err()
}
