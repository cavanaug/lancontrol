package openwrtssh

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/cavanaug/lancontrol/internal/debuglog"
	"github.com/cavanaug/lancontrol/internal/transport/sshconn"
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

func TestPipeShellLogsNativeCommandWithoutPrivateArguments(t *testing.T) {
	var trace bytes.Buffer
	ctx, _, finish, err := debuglog.Start(t.Context(), []string{"--debug", "2", "--debug-output", "stderr"}, "fixture", &trace)
	if err != nil {
		t.Fatal(err)
	}
	session := newPipeFixture(t, "frames")
	session.host = "fixture.test"
	for _, step := range []struct {
		native, logged string
	}{
		{"ubus call system board", "ubus call system board"},
		{`printf '%s\n' "$SSH_CONNECTION"; ubus call system board`, `printf '%s\n' "$SSH_CONNECTION"; ubus call system board`},
		{`ubus call iwinfo assoclist '{"device":"fixture-private"}'`, "ubus call iwinfo assoclist <args>"},
		{`ucode -e 'print("fixture-private")'`, "ucode -e <script>"},
		{"fixture-private-command secret", "<shell script>"},
	} {
		if _, err := session.Read(ctx, "Read device state", step.native); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(trace.String(), fmt.Sprintf("command=%q outcome=ok", step.logged)) {
			t.Errorf("missing native command %q in trace", step.logged)
		}
	}
	finish(true)
	if strings.Contains(trace.String(), "fixture-private") || strings.Contains(trace.String(), "first line") {
		t.Fatalf("trace exposed native arguments or output:\n%s", trace.String())
	}
	if strings.Contains(trace.String(), "fixture.test") || strings.Contains(trace.String(), "target=") {
		t.Fatalf("trace repeated the SSH target:\n%s", trace.String())
	}
	if !strings.Contains(trace.String(), "ssh/command") || strings.Contains(trace.String(), "action=") {
		t.Fatalf("SSH action must appear in the transport column:\n%s", trace.String())
	}
	t.Logf("Fixture OpenWrt trace:\n%s", trace.String())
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
	cmd.Env = append(os.Environ(), "LANCTL_TEST_PIPE="+mode)
	shell, err := sshconn.StartPipeShell(cmd)
	if err != nil {
		t.Fatal(err)
	}
	session := &Session{shell: shell}
	t.Cleanup(session.Close)
	return session
}

func TestPipeFixtureProcess(t *testing.T) {
	mode := os.Getenv("LANCTL_TEST_PIPE")
	if mode == "" {
		return
	}
	scanner := bufio.NewScanner(os.Stdin)
	var begin string
	for scanner.Scan() {
		line := scanner.Text()
		if rest, ok := strings.CutPrefix(line, `printf '\nlanctl-begin`); ok {
			begin, _, _ = strings.Cut(rest, `\n'`)
		}
		if rest, ok := strings.CutPrefix(line, `); printf '\nlanctl-end:`); ok {
			end, _, _ := strings.Cut(rest, `:%s\n'`)
			if mode == "stall" {
				time.Sleep(15 * time.Second)
				os.Exit(1)
			}
			fmt.Printf("banner\r\n\r\nlanctl-begin%s\r\nfirst line\r\nsecond line\r\nlanctl-end:%s:0\r\n", begin, end)
		}
	}
	os.Exit(0)
}
