//go:build linux || darwin || windows

package arubassh

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cavanaug/lancontrol/internal/debuglog"
)

func TestCommandDebugTraceOmitsArgumentsAndResponses(t *testing.T) {
	const prompt = "bench-ap#"
	var trace bytes.Buffer
	ctx, _, finish, err := debuglog.Start(t.Context(), []string{"--debug", "2", "--debug-output", "stderr"}, "lanctl", &trace)
	if err != nil || finish == nil {
		t.Fatalf("start debug log: %v", err)
	}
	defer finish(true)
	f := startFixture(t, prompt, func(w io.Writer, command string) {
		body := "response-canary"
		if strings.HasPrefix(command, "wpa-passphrase ") {
			body = "% Invalid input: error-canary"
		}
		_, _ = fmt.Fprintf(w, "%s\r\n%s\r\n%s ", command, body, prompt)
	})
	s, err := dial(ctx, "127.0.0.1", "admin", f.port, func() (string, error) { return fixturePassword, nil }, f.knownHosts(t, f.key))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, step := range []struct {
		command, label string
		err            error
	}{
		{"show running-config no-encrypt | include ^filter-canary", "show running-config no-encrypt | include <filter>", nil},
		{"wlan ssid-profile profile-canary", "wlan ssid-profile <args>", nil},
		{"wpa-passphrase passphrase-canary", "wpa-passphrase <args>", errRejected},
		{"mpsk-local-passphrase key-name key-canary role-canary", "mpsk-local-passphrase <args>", nil},
		{"unrecognized-canary token-canary", "<unclassified>", nil},
		{"commit apply no-save", "commit apply no-save", nil},
	} {
		// A connected shell can supply a new command context. The logger
		// opened with the connection must continue to receive the trace.
		if _, err := s.Command(t.Context(), step.command); !errors.Is(err, step.err) {
			t.Fatalf("fixture command %s: %v", step.label, err)
		}
		outcome := "ok"
		if step.err != nil {
			outcome = "rejected"
		}
		if !strings.Contains(trace.String(), fmt.Sprintf("command=%q outcome=%s elapsed=", step.label, outcome)) {
			t.Errorf("no trace for %q", step.label)
		}
	}
	if strings.Contains(trace.String(), "canary") || strings.Contains(trace.String(), fixturePassword) {
		t.Fatal("SSH command trace included native arguments, response text, or password")
	}
	if !strings.Contains(strings.Join(strings.Fields(trace.String()), " "), "ssh/connect Connect outcome=ok") {
		t.Fatalf("connection attempt/result missing:\n%s", trace.String())
	}
	if !strings.Contains(trace.String(), "ssh/command") || strings.Contains(trace.String(), "action=") {
		t.Fatalf("SSH action must appear in the transport column:\n%s", trace.String())
	}
	if strings.Contains(trace.String(), "127.0.0.1") || strings.Contains(trace.String(), "target=") {
		t.Fatalf("trace repeated the SSH target:\n%s", trace.String())
	}
	t.Logf("Fixture SSH trace:\n%s", trace.String())
}

func TestVerifiedPTYAndModeTransitions(t *testing.T) {
	const ap = "00:11:22:33:44:55"
	type step struct{ command, body, prompt string }
	steps := []step{
		{"show version", "AOS-8\r\nother-ap#\r\nsecond row", ap + "#"},
		{"configure terminal", "", ap + " (config) #"},
		{`wlan ssid-profile "fixture wlan"`, "", ap + ` (SSID Profile "fixture wlan") #`},
		{"exit", "", ap + "(config)#"},
		{"wlan access-rule fixture-role", "", ap + ` (Access Rule "fixture-role") #`},
		{"exit", "", ap + "(config)#"},
		{"wlan mpsk-local fixture-mpsk", "", ap + ` (MPSK-local "fixture-mpsk") #`},
		{"exit", "", ap + "(config)#"},
		{"end", "", ap + "#"},
	}
	var next atomic.Int32
	f := startFixture(t, ap+"#", func(w io.Writer, command string) {
		i := int(next.Add(1) - 1)
		if i >= len(steps) || steps[i].command != command {
			t.Errorf("unexpected fixture input at step %d: %q", i, command)
			return
		}
		s := steps[i]
		_, _ = fmt.Fprintf(w, "%s\r\n%s\r\n%s ", command, s.body, s.prompt)
	})
	var calls atomic.Int32
	s, err := dial(t.Context(), "127.0.0.1", "admin", f.port, func() (string, error) {
		calls.Add(1)
		return fixturePassword, nil
	}, f.knownHosts(t, f.key))
	if err != nil {
		t.Fatalf("dial: %v; credential resolutions=%d, password attempts=%d", err, calls.Load(), f.attempts.Load())
	}
	t.Cleanup(s.Close)
	if calls.Load() != 1 || f.attempts.Load() != 1 {
		t.Fatalf("credential resolutions=%d, password attempts=%d", calls.Load(), f.attempts.Load())
	}
	for _, step := range steps {
		got, err := s.Command(t.Context(), step.command)
		if got != strings.ReplaceAll(step.body, "\r\n", "\n") || err != nil {
			t.Fatalf("command %q returned %q, %v", step.command, got, err)
		}
	}
	s.Close()
	s.Close()
	if _, err := s.Command(t.Context(), "show version"); !errors.Is(err, errClosed) {
		t.Fatalf("closed session command returned %v", err)
	}
}

func TestCommandWaitsForEchoAfterStalePrompt(t *testing.T) {
	const prompt = "bench-ap#"
	f := startFixture(t, prompt, func(w io.Writer, cmd string) {
		_, _ = io.WriteString(w, "\r\n"+prompt+" ")
		time.Sleep(50 * time.Millisecond)
		_, _ = io.WriteString(w, cmd+"\r\nexpected data\r\n"+prompt+" ")
	})
	s, err := dial(t.Context(), "127.0.0.1", "admin", f.port, func() (string, error) {
		return fixturePassword, nil
	}, f.knownHosts(t, f.key))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if data, err := s.Command(t.Context(), "show version"); err != nil || data != "expected data" {
		t.Fatalf("command returned %q, %v after stale prompt", data, err)
	}
}

func TestCommandFailuresAreBoundedAndRedacted(t *testing.T) {
	const prompt = "bench-ap#"
	const canary = "synthetic secret data"
	for _, tc := range []struct {
		name, body string
		want       error
		closes     bool
	}{
		{"reject", "% Invalid input: " + canary + "\r\n" + prompt, errRejected, false},
		{"pager", canary + "\r\n--More--", errPaged, true},
		{"limit", strings.Repeat("x", maxOutput+1), errOutputLimit, true},
		{"wrong-prompt", canary + "\r\nother-ap#", context.DeadlineExceeded, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := startFixture(t, prompt, func(w io.Writer, command string) {
				_, _ = io.WriteString(w, command+"\r\n"+tc.body)
			})
			s, err := dial(t.Context(), "127.0.0.1", "admin", f.port, func() (string, error) {
				return fixturePassword, nil
			}, f.knownHosts(t, f.key))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(s.Close)
			ctx := t.Context()
			if tc.name == "wrong-prompt" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 150*time.Millisecond)
				defer cancel()
			}
			got, err := s.Command(ctx, "secret "+canary)
			if got != "" || !errors.Is(err, tc.want) || strings.Contains(err.Error(), canary) {
				t.Fatalf("unframed command: output bytes=%d, err=%v, want %v", len(got), err, tc.want)
			}
			if tc.closes {
				if _, err := s.Command(t.Context(), "show version"); !errors.Is(err, errClosed) {
					t.Fatalf("unframed session was reused: %v", err)
				}
			}
		})
	}
}
