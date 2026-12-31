//go:build linux || darwin || windows

package arubassh

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

const fixturePassword = "fixture password 'only' $!-"

type fixture struct {
	address  string
	port     uint16
	key      ssh.Signer
	attempts atomic.Int32
}

func fixtureKey(t *testing.T) ssh.Signer {
	t.Helper()
	_, raw, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewSignerFromKey(raw)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func startFixture(t *testing.T, prompt string, respond func(io.Writer, string)) *fixture {
	t.Helper()
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().(*net.TCPAddr)
	f := &fixture{address: addr.String(), port: uint16(addr.Port), key: fixtureKey(t)}
	config := &ssh.ServerConfig{PasswordCallback: func(conn ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
		f.attempts.Add(1)
		if conn.User() != "admin" || string(password) != fixturePassword {
			return nil, fmt.Errorf("bad credentials")
		}
		return nil, nil
	}}
	config.AddHostKey(f.key)
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		server, channels, requests, err := ssh.NewServerConn(conn, config)
		if err != nil {
			return
		}
		defer server.Close()
		go ssh.DiscardRequests(requests)
		for request := range channels {
			if request.ChannelType() != "session" {
				_ = request.Reject(ssh.UnknownChannelType, "fixture only")
				continue
			}
			ch, requests, err := request.Accept()
			if err != nil {
				return
			}
			serveFixture(ch, requests, prompt, respond)
			return
		}
	}()
	t.Cleanup(func() { _ = listener.Close(); <-done })
	return f
}

func serveFixture(ch ssh.Channel, requests <-chan *ssh.Request, prompt string, respond func(io.Writer, string)) {
	defer ch.Close()
	var pty bool
	for req := range requests {
		switch req.Type {
		case "pty-req":
			pty = true
			_ = req.Reply(true, nil)
		case "shell":
			_ = req.Reply(pty, nil)
			if !pty {
				return
			}
			_, _ = io.WriteString(ch, "Advisory: change the default password\r\n"+prompt+" ")
			scan := bufio.NewScanner(ch)
			for scan.Scan() {
				if scan.Text() == "" {
					_, _ = io.WriteString(ch, "\r\n"+prompt+" ")
					continue
				}
				respond(ch, scan.Text())
			}
			return
		default:
			_ = req.Reply(false, nil)
		}
	}
}

func (f *fixture) knownHosts(t *testing.T, keys ...ssh.Signer) string {
	t.Helper()
	var lines []string
	for _, key := range keys {
		lines = append(lines, knownhosts.Line([]string{f.address}, key.PublicKey()))
	}
	path := filepath.Join(t.TempDir(), "known hosts")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestStrictHostKeyBeforePassword(t *testing.T) {
	for _, badKey := range []bool{false, true} {
		name := "unknown"
		if badKey {
			name = "changed"
		}
		t.Run(name, func(t *testing.T) {
			f := startFixture(t, "00:11:22:33:44:55#", nil)
			var keys []ssh.Signer
			if badKey {
				keys = append(keys, fixtureKey(t))
			}
			calls := 0
			s, err := dial(t.Context(), "127.0.0.1", "admin", f.port, func() (string, error) {
				calls++
				return fixturePassword, nil
			}, f.knownHosts(t, keys...))
			if s != nil {
				s.Close()
			}
			if err == nil || calls != 0 || f.attempts.Load() != 0 {
				t.Fatalf("untrusted server: err=%v, credential resolutions=%d, password attempts=%d", err, calls, f.attempts.Load())
			}
		})
	}
}

func TestLoginOutputLimit(t *testing.T) {
	f := startFixture(t, strings.Repeat("x", maxOutput+1), nil)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	s, err := dial(ctx, "127.0.0.1", "admin", f.port, func() (string, error) {
		return fixturePassword, nil
	}, f.knownHosts(t, f.key))
	if s != nil {
		s.Close()
	}
	if !errors.Is(err, errOutputLimit) {
		t.Fatalf("oversized login returned %v, want output limit", err)
	}
}

func TestProviderFailureIsRedacted(t *testing.T) {
	f := startFixture(t, "bench-ap#", nil)
	const canary = "synthetic provider error containing sensitive data"
	s, err := dial(t.Context(), "127.0.0.1", "admin", f.port, func() (string, error) {
		return fixturePassword, errors.New(canary)
	}, f.knownHosts(t, f.key))
	if s != nil {
		s.Close()
	}
	if !errors.Is(err, errAuth) || strings.Contains(err.Error(), canary) {
		t.Fatalf("credential provider failure returned %v", err)
	}
}

func TestDialUsesExplicitKnownHosts(t *testing.T) {
	f := startFixture(t, "bench-ap#", nil)
	source := f.knownHosts(t, f.key)
	t.Setenv("LANCONTROL_ARUBA_KNOWN_HOSTS", source)
	s, err := Dial(t.Context(), "127.0.0.1", "admin", f.port, func() (string, error) {
		return fixturePassword, nil
	})
	if s != nil {
		s.Close()
	}
	if err != nil || f.attempts.Load() != 1 {
		t.Fatalf("explicit known_hosts: err=%v, password attempts=%d", err, f.attempts.Load())
	}
}

func TestDialRejectsInvalidExplicitKnownHosts(t *testing.T) {
	for _, input := range []string{"relative", filepath.Join(t.TempDir(), "bad\npath"), filepath.Join(t.TempDir(), "missing"), t.TempDir()} {
		t.Run(fmt.Sprintf("%q", input), func(t *testing.T) {
			t.Setenv("LANCONTROL_ARUBA_KNOWN_HOSTS", input)
			f := startFixture(t, "bench-ap#", nil)
			s, err := Dial(t.Context(), "127.0.0.1", "admin", f.port, func() (string, error) {
				t.Error("provider called for invalid known_hosts path")
				return fixturePassword, nil
			})
			if s != nil {
				s.Close()
			}
			if err == nil || !strings.Contains(err.Error(), "LANCONTROL_ARUBA_KNOWN_HOSTS") {
				t.Fatalf("invalid known_hosts path returned %v", err)
			}
		})
	}
}
