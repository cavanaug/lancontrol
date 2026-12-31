package switchcli

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestAliasDiscoveryHintEntryPoints(t *testing.T) {
	firmwareRequest := fmt.Sprintf(`{"directory":%q,"latest":true}`, filepath.Join(t.TempDir(), "prepared"))
	sessionInput := `{"op":"stage","method":"patch","path":"/vlans/10","body":{"name":"Guest"}}
{"op":"preview"}
`
	for _, tc := range []struct {
		name, input, output string
		args                []string
		wantReportedError   bool
		direct              bool
	}{
		{name: "console", args: []string{"connect", "core"}, input: "exit\n", output: "GS324T"},
		{name: "one-shot", args: []string{"command", "--host", "core", "show", "version"}, output: "GS324T"},
		{name: "API", args: []string{"api", "get", "/device", "--host", "core"}, output: `"model":"GS324T"`},
		{name: "JSON Lines", args: []string{"api", "session", "--host", "core", "--verified-only"}, input: sessionInput, output: `"code":"unavailable"`},
		{name: "firmware", args: []string{"api", "post", "/firmware/prepare", "--host", "core", "-d", firmwareRequest},
			output: `"code":"unsupported"`, wantReportedError: true},
		{name: "direct URL", args: []string{"api", "get", "/device", "--host"}, output: `"model":"GS324T"`, direct: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var beforeLogin []string
			loginSeen := false
			underlying := &gs324tDescriptionFixture{}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				login := r.Method == http.MethodPost && r.URL.Path == "/base/cheetah_login.html"
				if !loginSeen && !login {
					beforeLogin = append(beforeLogin, r.Method+" "+r.URL.Path)
				}
				loginSeen = loginSeen || login
				mu.Unlock()
				if login && r.FormValue("pwd") != "fixture-password" {
					http.Error(w, "invalid fixture password", http.StatusUnauthorized)
					return
				}
				underlying.ServeHTTP(w, r)
			}))
			defer server.Close()

			dir := t.TempDir()
			t.Setenv("XDG_CONFIG_HOME", dir)
			t.Setenv("LANCONTROL_PASSWORD", "fixture-password")
			if err := os.Mkdir(filepath.Join(dir, "lancontrol"), 0700); err != nil {
				t.Fatal(err)
			}
			config := fmt.Sprintf("devices:\n  core:\n    host: %q\n    vendor: NETGEAR\n    model: GS324T\n", server.URL)
			if err := os.WriteFile(filepath.Join(dir, "lancontrol", "config.yaml"), []byte(config), 0600); err != nil {
				t.Fatal(err)
			}
			input, err := os.OpenFile(filepath.Join(dir, "input"), os.O_CREATE|os.O_RDWR, 0600)
			if err != nil {
				t.Fatal(err)
			}
			defer input.Close()
			if _, err := input.WriteString(tc.input); err != nil {
				t.Fatal(err)
			}
			if _, err := input.Seek(0, io.SeekStart); err != nil {
				t.Fatal(err)
			}
			args := tc.args
			if tc.direct {
				args = append(append([]string{}, args...), server.URL)
			}
			var out, errOut bytes.Buffer
			err = runWithVersion(t.Context(), args, input, &out, &errOut, "test")
			if (err != nil && !tc.wantReportedError) || (tc.wantReportedError && !errors.Is(err, errAPIReported)) ||
				!strings.Contains(out.String(), tc.output) {
				t.Fatalf("entry point error = %v; stdout = %s; stderr = %s", err, &out, &errOut)
			}

			mu.Lock()
			defer mu.Unlock()
			if !loginSeen {
				t.Fatal("entry point did not reach authenticated discovery")
			}
			if tc.direct {
				if len(beforeLogin) <= 1 {
					t.Fatalf("direct URL should use ordinary discovery: %v", beforeLogin)
				}
			} else if len(beforeLogin) != 1 || beforeLogin[0] != "GET /" {
				t.Fatalf("known alias should probe the hinted family before authenticating: %v", beforeLogin)
			}
		})
	}
}
