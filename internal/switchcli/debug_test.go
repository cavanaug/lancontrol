package switchcli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDebugLogsDeviceHTTPRequestsWithoutChangingAPIOutput(t *testing.T) {
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	t.Setenv("LANCONTROL_PASSWORD", "fixture-password")
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()
	var out, stderr bytes.Buffer
	previous := ""
	for _, level := range []string{"", "1", "2", "3", "4"} {
		out.Reset()
		stderr.Reset()
		args := []string{"api", "get", "/device", "--host", server.URL}
		if level != "" {
			args = append([]string{"--debug", level}, args...)
		}
		if err := run(t.Context(), args, nil, &out, &stderr); err == nil || !json.Valid(out.Bytes()) {
			t.Fatalf("level %q: expected the normal API error response, got %v and %q", level, err, &out)
		}
		dir := filepath.Join(state, "lancontrol", "logs")
		if level == "" {
			if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Fatalf("debug directory exists without the flag: %v", err)
			}
			continue
		}
		path := strings.TrimSpace(strings.TrimPrefix(stderr.String(), "Debug log: "))
		if filepath.Dir(path) != dir {
			t.Fatalf("expected log path on stderr in %s, got %q", dir, &stderr)
		}
		if path == previous {
			t.Fatalf("two invocations shared a debug log: %s", path)
		}
		previous = path
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm()&0077 != 0 {
			t.Fatalf("debug file mode: %o", info.Mode().Perm())
		}
		log, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		text := string(log)
		if !strings.Contains(text, "                 Discover device\n") ||
			!strings.Contains(text, "                 Qualify device            outcome=failed") ||
			strings.Contains(text, "discovery scheme=") {
			t.Fatalf("missing connection summary: %s", text)
		}
		if strings.Contains(text, strings.TrimPrefix(server.URL, "http://")) {
			t.Fatalf("debug log repeated the server address:\n%s", text)
		}
		httpErrors := strings.Contains(text, "http/get") && strings.Contains(text, "url=/") && strings.Contains(text, "status=404")
		if !httpErrors || strings.Contains(text, "http/tcp") != (level == "4") {
			t.Fatalf("wrong network detail for level %s:\n%s", level, text)
		}
	}
}

func TestDebugOutputStderrKeepsOpenAPIClean(t *testing.T) {
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	var out, stderr bytes.Buffer
	args := []string{"--debug-output", "stderr", "--debug", "2", "api", "openapi"}
	if err := run(t.Context(), args, nil, &out, &stderr); err != nil || !json.Valid(out.Bytes()) {
		t.Fatalf("expected clean OpenAPI JSON, error=%v, stderr=%q", err, &stderr)
	}
	if !strings.Contains(stderr.String(), "start program=lanctl command=api level=2") ||
		!strings.Contains(stderr.String(), "finish outcome=ok") || strings.Contains(stderr.String(), "Debug log:") {
		t.Fatalf("unexpected stderr: %q", &stderr)
	}
	if _, err := os.Stat(filepath.Join(state, "lancontrol", "logs")); !os.IsNotExist(err) {
		t.Fatalf("stderr mode created a log directory: %v", err)
	}
}
