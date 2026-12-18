package openwrtssh

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestPipeShellReadsSuccessiveFrames(t *testing.T) {
	session := newPipeFixture(t, "frames")
	for range 2 {
		got, err := session.Read(t.Context(), "fixture", ":")
		if err != nil || got != "first line\nsecond line" {
			t.Fatalf("Read = %q, %v", got, err)
		}
	}
}

func TestPipeShellClosesAfterCancellation(t *testing.T) {
	session := newPipeFixture(t, "stall")
	ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
	defer cancel()
	started := time.Now()
	if _, err := session.Read(ctx, "fixture", ":"); err == nil || ctx.Err() == nil {
		t.Fatalf("expected read to fail on cancellation: %v", err)
	}
	if time.Since(started) > 5*time.Second {
		t.Fatal("cancellation did not promptly unblock the read")
	}
	if _, err := session.Read(t.Context(), "fixture", ":"); err == nil || !strings.Contains(err.Error(), "session is closed") {
		t.Fatalf("session stayed open after a canceled frame: %v", err)
	}
}

func newPipeFixture(t *testing.T, mode string) *Session {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(binary, "-test.run=^TestPipeFixtureProcess$")
	cmd.Env = append(os.Environ(), "SWITCHCTL_TEST_PIPE="+mode)
	shell, err := startPipeShell(cmd)
	if err != nil {
		t.Fatal(err)
	}
	session := &Session{shell: shell}
	t.Cleanup(session.Close)
	return session
}

func TestPipeFixtureProcess(t *testing.T) {
	mode := os.Getenv("SWITCHCTL_TEST_PIPE")
	if mode == "" {
		return
	}
	scanner := bufio.NewScanner(os.Stdin)
	var begin string
	for scanner.Scan() {
		line := scanner.Text()
		if rest, ok := strings.CutPrefix(line, `printf '\nswitchctl-begin`); ok {
			begin, _, _ = strings.Cut(rest, `\n'`)
		}
		if rest, ok := strings.CutPrefix(line, `); printf '\nswitchctl-end:`); ok {
			end, _, _ := strings.Cut(rest, `:%s\n'`)
			if mode == "stall" {
				time.Sleep(15 * time.Second)
				os.Exit(1)
			}
			fmt.Printf("banner\r\n\r\nswitchctl-begin%s\r\nfirst line\r\nsecond line\r\nswitchctl-end:%s:0\r\n", begin, end)
		}
	}
	os.Exit(0)
}
