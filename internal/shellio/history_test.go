package shellio

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestShellHistoryUsesXDGState(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_STATE_HOME", dir)
	for _, name := range []string{"switchctl", "wifictl"} {
		path, err := shellHistoryPath(name)
		if err != nil || path != filepath.Join(dir, name, "history.json") {
			t.Fatalf("history path = %q, %v", path, err)
		}
	}
}

func TestShellHistoryKeepsRecentCommandsFromConcurrentSessions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "switchctl", "history.json")
	if err := saveShellHistory(path, []string{"show version"}); err != nil {
		t.Fatal(err)
	}
	for _, session := range []string{"alpha", "beta"} {
		t.Run(session, func(t *testing.T) {
			t.Parallel()
			var commands []string
			for i := range 50 {
				commands = append(commands, fmt.Sprintf("configure session %s%d", session, i))
			}
			if err := saveShellHistory(path, commands); err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Cleanup(func() {
		commands, err := loadShellHistory(path)
		if err != nil || len(commands) != 100 {
			t.Fatalf("history has %d commands, want 100: %v", len(commands), err)
		}
		var alpha, beta int
		for _, command := range commands {
			switch command {
			case fmt.Sprintf("configure session alpha%d", alpha):
				alpha++
			case fmt.Sprintf("configure session beta%d", beta):
				beta++
			default:
				t.Fatalf("unexpected or out-of-order command %q", command)
			}
		}
		if alpha != 50 || beta != 50 {
			t.Fatalf("command counts = %d alpha, %d beta; want 50 each", alpha, beta)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm()&0077 != 0 {
			t.Fatalf("history permissions = %o, want user-only access", info.Mode().Perm())
		}
	})
}
