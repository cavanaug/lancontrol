package apisession

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestHelpExampleReportsRequestErrorsAfterCleanup(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("Bash is required to run the help example")
	}
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq is required to run the help example")
	}
	example := Example("fixture", "device.example", `{"op":"stage","method":"delete","path":"/vlans/10"}`)
	_, body, foundStart := strings.Cut(example, "\n  (\n")
	script, _, foundEnd := strings.Cut(body, "\n  )\n")
	if !foundStart || !foundEnd {
		t.Fatal("help did not contain a copyable example")
	}

	const fixture = `
failed_op=$1
fixture() {
  while IFS= read -r request; do
    case "$request" in
      *'"op":"stage"'*)   op=stage;   reply='{"data":{"step":1}}' ;;
      *'"op":"preview"'*) op=preview; reply='{"data":{"preview_id":71}}' ;;
      *'"op":"commit","preview_id":71'*) op=commit; reply='{"data":{"steps":[]}}' ;;
      *'"op":"exit"'*)    op=exit;    reply='{"data":{"exited":true}}' ;;
      *) return 2 ;;
    esac
    printf '%s\n' "$op" >&2
    if [[ $op == "$failed_op" ]]; then
      printf '{"error":{"code":"%s_failed"}}\n' "$op"
    else
      printf '%s\n' "$reply"
    fi
    if [[ $op == exit ]]; then return 0; fi
  done
}
`
	for _, tc := range []struct {
		name, failedOp, requests string
	}{
		{"success", "", "stage preview commit exit"},
		{"failed stage", "stage", "stage exit"},
		{"failed preview", "preview", "stage preview exit"},
		{"failed commit", "commit", "stage preview commit exit"},
		{"failed exit", "exit", "stage preview commit exit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, bash, "-c", fixture+"\n(\n"+script+"\n)", "example", tc.failedOp)
			cmd.Stdin = strings.NewReader("commit\n")
			tempDir := t.TempDir()
			cmd.Env = append(cmd.Environ(), "TMPDIR="+tempDir)
			var requests bytes.Buffer
			cmd.Stderr = &requests
			out, err := cmd.Output()
			var exit *exec.ExitError
			if tc.failedOp == "" {
				if err != nil {
					t.Fatalf("successful requests returned %v: stdout %s; stderr %s", err, out, &requests)
				}
			} else if !errors.As(err, &exit) || exit.ExitCode() != 1 ||
				!bytes.Contains(out, []byte(tc.failedOp+"_failed")) {
				t.Fatalf("failed request did not produce an error reply and status 1: %v: stdout %s; stderr %s", err, out, &requests)
			}
			if got := strings.Join(strings.Fields(requests.String()), " "); got != tc.requests {
				t.Fatalf("requests: %q, want %q", got, tc.requests)
			}
			if entries, err := os.ReadDir(tempDir); err != nil || len(entries) != 0 {
				t.Fatalf("session temporary files were not cleaned up: %v, %v", entries, err)
			}
		})
	}
}
