//go:build !windows

package openwrtssh

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/debuglog"
	"github.com/cavanaug/lancontrol/internal/transport/sshconn"
)

// The transaction tests use a separate exec channel. Mark the original
// session present without starting a second subprocess.
type idleShell struct{ sshconn.FramedShell }

const fixtureBootID = "12345678-1234-4321-abcd-0123456789ab"
const fixtureBootstrap = `
cat() { printf '%s\n' '` + fixtureBootID + `'; }
for remote; do :; done
eval "$remote"
`

func TestSensitiveScriptUsesStdinAndNoPTY(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "ssh")
	fake := `#!/bin/sh
case "$*" in
  *fixture-private*) exit 9;;
esac
case " $* " in
  *" -T "*" StrictHostKeyChecking=yes "*" -p 22 -- fixture.test "*) ;;
  *) exit 8;;
esac
printf '%s\n' stale
` + fixtureBootstrap
	if err := os.WriteFile(binary, []byte(fake), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	var stderr bytes.Buffer
	ctx, _, finish, err := debuglog.Start(t.Context(), []string{"--debug", "3"}, "fixture", &stderr)
	if err != nil {
		t.Fatal(err)
	}
	session := Session{shell: idleShell{}, binary: binary, host: "fixture.test", user: "root"}
	out, err := session.RunTransaction(ctx, "Stage wireless config", fixtureBootID,
		"private=fixture-private\nreport committed\n", func(context.Context, string) {})
	if err != nil || out != "committed" {
		t.Fatalf("result = %q, error = %v", out, err)
	}
	out, err = session.RunTransaction(ctx, "Stage wireless config", fixtureBootID,
		"printf '%s\\n' fixture-private-error >&2\nexit 1\n", func(context.Context, string) {})
	if err == nil || strings.Contains(err.Error(), "fixture-private-error") || out != "" {
		t.Fatalf("unsafe native failure: output %q, error %v", out, err)
	}
	finish(true)
	path := strings.TrimSpace(strings.TrimPrefix(stderr.String(), "Debug log: "))
	log, err := os.ReadFile(path)
	flatLog := strings.Join(strings.Fields(string(log)), " ")
	if err != nil || !strings.Contains(flatLog, `ssh/transaction Stage wireless config command="exec sh -s" outcome=failed`) ||
		strings.Contains(flatLog, "fixture-private") {
		t.Fatalf("SSH debug log: %s, %v", log, err)
	}
}

func TestSensitiveTransactionVerifiesBeforeRemoteExit(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "ssh")
	marker := filepath.Join(dir, "released")
	t.Setenv("FIXTURE_UNLOCKED", marker)
	fake := "#!/bin/sh\n" + fixtureBootstrap
	if err := os.WriteFile(binary, []byte(fake), 0700); err != nil {
		t.Fatal(err)
	}
	session := Session{shell: idleShell{}, binary: binary, host: "fixture.test", user: "root", port: 22}
	verified := false
	script := "trap 'touch \"$FIXTURE_UNLOCKED\"' EXIT\nreport committed\nread -r done || :\n"
	out, err := session.RunTransaction(t.Context(), "wireless transaction", "unexpected-boot-id", script, func(context.Context, string) {
		t.Fatal("verification ran without qualifying the device")
	})
	if _, statErr := os.Stat(marker); out != "stale" || err != nil || !os.IsNotExist(statErr) {
		t.Fatalf("credentials reached a different device: %q, %v, %v", out, err, statErr)
	}
	out, err = session.RunTransaction(t.Context(), "wireless transaction", fixtureBootID, script, func(_ context.Context, status string) {
		_, statErr := os.Stat(marker)
		verified = status == "committed" && os.IsNotExist(statErr)
	})
	if err != nil || out != "committed" {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err != nil || !verified {
		t.Fatalf("verification did not finish before remote transaction exit: %v", err)
	}
}

func TestFirmwareTransferUsesBinaryStreamAndBootGuard(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "ssh")
	fake := `#!/bin/sh
case " $* " in
  *" -T "*" StrictHostKeyChecking=yes "*" -p 22 -- fixture.test "*) ;;
  *) exit 8;;
esac
cat() {
  if [ "$1" = /proc/sys/kernel/random/boot_id ]; then
    printf '%s\n' '` + fixtureBootID + `'
  else
    command cat "$@"
  fi
}
for remote; do :; done
eval "$remote"
`
	if err := os.WriteFile(binary, []byte(fake), 0700); err != nil {
		t.Fatal(err)
	}
	session := Session{binary: binary, host: "fixture.test", user: "root"}
	data := []byte{0, 10, 13, 255, 0}
	var output bytes.Buffer
	if err := session.Transfer(t.Context(), "firmware", fixtureBootID, "cat", bytes.NewReader(data), &output); err != nil ||
		!bytes.Equal(output.Bytes(), data) {
		t.Fatalf("transfer changed the image bytes: %v, %v", output.Bytes(), err)
	}
	output.Reset()
	const staleBoot = "00000000-0000-0000-0000-000000000000"
	if err := session.Transfer(t.Context(), "firmware", staleBoot, "cat", bytes.NewReader(data), &output); err == nil || output.Len() != 0 {
		t.Fatalf("command ran against a stale boot: %v, %v", output.Bytes(), err)
	}
}
