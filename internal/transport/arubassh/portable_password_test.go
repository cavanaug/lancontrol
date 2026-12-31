//go:build windows || lanctl_portable_password_ssh

package arubassh

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestPasswordShellWorksWithoutLocalSSHExecutable(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	const prompt = "bench-ap#"
	f := startFixture(t, prompt, func(w io.Writer, command string) {
		_, _ = fmt.Fprintf(w, "%s\r\nfixture AP\r\n%s ", command, prompt)
	})
	s, err := dial(t.Context(), "127.0.0.1", "admin", f.port, func() (string, error) {
		return fixturePassword, nil
	}, f.knownHosts(t, f.key))
	if err != nil {
		t.Fatalf("password SSH without a subprocess: %v", err)
	}
	defer s.Close()
	out, err := s.Command(t.Context(), "show version")
	if err != nil || out != "fixture AP" || f.attempts.Load() != 1 {
		t.Fatalf("password SSH command: output=%q, auth attempts=%d, err=%v", out, f.attempts.Load(), err)
	}
}

func TestPasswordShellDefaultTrustAndExplicitIsolation(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("ProgramData", t.TempDir())
	if err := os.Mkdir(filepath.Join(home, ".ssh"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, explicit := range []bool{false, true} {
		f := startFixture(t, "bench-ap#", nil)
		file, err := os.ReadFile(f.knownHosts(t, f.key))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, ".ssh", "known_hosts"), file, 0600); err != nil {
			t.Fatal(err)
		}
		var path string
		if explicit {
			path = f.knownHosts(t) // does not trust the otherwise approved key
		}
		var calls atomic.Int32
		s, err := dial(t.Context(), "127.0.0.1", "admin", f.port, func() (string, error) {
			calls.Add(1)
			return fixturePassword, nil
		}, path)
		if s != nil {
			s.Close()
		}
		if explicit && (err == nil || calls.Load() != 0 || f.attempts.Load() != 0) {
			t.Fatalf("explicit trust file fell back to default: err=%v, provider=%d, auth=%d", err, calls.Load(), f.attempts.Load())
		}
		if !explicit && (err != nil || calls.Load() != 1 || f.attempts.Load() != 1) {
			t.Fatalf("default trust file not used: err=%v, provider=%d, auth=%d", err, calls.Load(), f.attempts.Load())
		}
	}
}

func TestPasswordShellCancelsPendingCredentialProvider(t *testing.T) {
	f := startFixture(t, "bench-ap#", nil)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	blocked := make(chan struct{})
	defer close(blocked)
	var called atomic.Bool
	s, err := dial(ctx, "127.0.0.1", "admin", f.port, func() (string, error) {
		called.Store(true)
		cancel()
		<-blocked
		return fixturePassword, nil
	}, f.knownHosts(t, f.key))
	if s != nil {
		s.Close()
	}
	if !errors.Is(err, context.Canceled) || !called.Load() || f.attempts.Load() != 0 {
		t.Fatalf("canceled login: err=%v, called=%t, auth=%d", err, called.Load(), f.attempts.Load())
	}
}
