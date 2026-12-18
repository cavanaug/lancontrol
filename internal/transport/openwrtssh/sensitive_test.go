//go:build !windows

package openwrtssh

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/scrapli/scrapligo/v2/cli"
)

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
	session := Session{shell: &scrapliShell{new(cli.Cli)}, binary: binary, host: "fixture.test", user: "root"}
	out, err := session.RunTransaction(t.Context(), "staged wireless configuration", fixtureBootID,
		"private=fixture-private\nreport committed\n", func(context.Context, string) {})
	if err != nil || out != "committed" {
		t.Fatalf("result = %q, error = %v", out, err)
	}
	out, err = session.RunTransaction(t.Context(), "staged wireless configuration", fixtureBootID,
		"printf '%s\\n' fixture-private-error >&2\nexit 1\n", func(context.Context, string) {})
	if err == nil || strings.Contains(err.Error(), "fixture-private-error") || out != "" {
		t.Fatalf("unsafe native failure: output %q, error %v", out, err)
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
	session := Session{shell: &scrapliShell{new(cli.Cli)}, binary: binary, host: "fixture.test", user: "root", port: 22}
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
