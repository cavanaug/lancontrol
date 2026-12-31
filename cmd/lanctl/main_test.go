package main

import (
	"bytes"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/lancli"
)

func TestUnifiedShellDiscoversFixtureCapabilities(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(config, []byte("{}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LANCONTROL_CONFIG", config)
	switchFixture := jetStreamFixture(root)
	wifiFixture := filepath.Join(root, "internal/drivers/wireless/omada/testdata/eap773-v2")
	for _, tc := range []struct {
		name              string
		target            []string
		good, unavailable string
		inShell, ports    bool
	}{
		{"switch", []string{switchFixture}, "show interfaces status", "show wlans", false, true},
		{"connect-in-shell", []string{switchFixture}, "show interfaces status", "show wlans", true, true},
		{"wireless", []string{"--replay", wifiFixture}, "show wlans", "show interfaces status", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input, err := os.CreateTemp(t.TempDir(), "input")
			if err != nil {
				t.Fatal(err)
			}
			defer input.Close()
			args := append([]string{"connect"}, tc.target...)
			script := "?\n" + tc.good + "\nexit\n"
			if tc.inShell {
				script = strings.Join(args, " ") + "\n" + script
				args = []string{"shell"}
			}
			if _, err := input.WriteString(script); err != nil {
				t.Fatal(err)
			}
			if _, err := input.Seek(0, 0); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			rc := lancli.Run(t.Context(), args, input, &stdout, &stderr, "fixture-version")
			if rc != 0 || !strings.Contains(stdout.String(), tc.good) || strings.Contains(stdout.String(), tc.unavailable) {
				t.Fatalf("exit %d; stdout %q; stderr %q", rc, &stdout, &stderr)
			}
			text := stdout.String()
			panes := strings.Count(text, "Visual-Ports")
			if tc.ports && panes != 1 || !tc.ports && panes != 0 || strings.Contains(text, "Visual-Wireless") {
				t.Fatalf("unexpected visual output on connect:\n%s", text)
			}
		})
	}
}

func TestUnifiedVisualNamesFollowFixtureCapabilities(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(config, []byte("{}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LANCONTROL_CONFIG", config)
	for _, tc := range []struct {
		name               string
		target             []string
		view, other, title string
	}{
		{"wired", []string{"--host", jetStreamFixture(root)}, "ports", "wireless", "Visual-Ports"},
		{"wireless", []string{"--replay", filepath.Join(root, "internal/drivers/wireless/omada/testdata/eap773-v2")}, "wireless", "ports", "Visual-Wireless"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			invoke := func(command ...string) (string, string, int) {
				t.Helper()
				args := append([]string{"command"}, tc.target...)
				var out, stderr bytes.Buffer
				rc := lancli.Run(t.Context(), append(args, command...), nil, &out, &stderr, "test-version")
				return out.String(), stderr.String(), rc
			}
			if out, stderr, rc := invoke("show", "visual"); rc == 0 || out != "" || !strings.Contains(stderr, "show visual requires a pane") {
				t.Fatalf("bare visual exit %d: stdout %q; stderr %q", rc, out, stderr)
			}
			if out, stderr, rc := invoke("show", "visual", tc.view); rc != 0 || !strings.Contains(out, tc.title) {
				t.Fatalf("specific visual exit %d: %s %s", rc, out, stderr)
			}
			if out, stderr, rc := invoke("show", "visual", tc.other); rc == 0 || out != "" || !strings.Contains(stderr, "not supported") {
				t.Fatalf("unsupported visual exit %d: %s %s", rc, out, stderr)
			}
			if out, stderr, rc := invoke("show", "capabilities"); rc != 0 || !strings.Contains(out, "show visual "+tc.view) ||
				strings.Contains(out, "show visual "+tc.other) || strings.Contains(out, "show overview") {
				t.Fatalf("capabilities exit %d: %s %s", rc, out, stderr)
			}
			if tc.name == "wired" {
				for _, overlay := range []struct {
					args  []string
					title string
				}{
					{[]string{"vlan"}, "Visual-VLAN"}, {[]string{"vlan", "all"}, "Visual-VLAN All"},
				} {
					if out, stderr, rc := invoke(append([]string{"show", "visual"}, overlay.args...)...); rc != 0 || !strings.Contains(out, overlay.title) {
						t.Fatalf("overlay exit %d: %s %s", rc, out, stderr)
					}
				}
			}
		})
	}
}

func TestBareVisualIsRejectedBeforeConnecting(t *testing.T) {
	var out, stderr bytes.Buffer
	args := []string{"command", "--replay", filepath.Join(t.TempDir(), "missing"), "SHOW", "VISUAL"}
	if rc := lancli.Run(t.Context(), args, nil, &out, &stderr, "test-version"); rc == 0 || out.Len() != 0 ||
		!strings.Contains(stderr.String(), "show visual requires a pane") {
		t.Fatalf("exit %d; stdout %q; stderr %q", rc, &out, &stderr)
	}
}

func jetStreamFixture(root string) string {
	path := filepath.ToSlash(filepath.Join(root, "internal/drivers/switching/tplinkjetstream/testdata/sg2008"))
	if runtime.GOOS == "windows" {
		path = "/" + path
	}
	return (&url.URL{Scheme: "jetstream-fixture", Path: path}).String()
}

func TestRunningConfigWiredSelectors(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(config, []byte("{}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LANCONTROL_CONFIG", config)
	for _, tc := range []struct {
		name     string
		selector []string
		want     string
		omit     []string
	}{
		{"interface", []string{"interfaces", "1/0/1"}, "\ninterface 1/0/1\n", []string{"\ninterface 1/0/2\n", "\nvlan "}},
		{"all interfaces", []string{"interfaces"}, "\ninterface 1/0/2\n", []string{"\nvlan "}},
		{"section", []string{"section", "vlan", "1"}, "\nvlan 1\n   name System-VLAN\n", []string{"\ninterface "}},
		{"nested section", []string{"section", "switchport", "trunk", "native", "vlan"}, "\ninterface 1/0/1\n   switchport trunk native vlan 1\n", []string{"no shutdown", "trunk allowed", "\nvlan "}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, stderr bytes.Buffer
			args := []string{"command", "--host", jetStreamFixture(root), "show", "running-config"}
			rc := lancli.Run(t.Context(), append(args, tc.selector...), nil, &out, &stderr, "test-version")
			if rc != 0 || !strings.Contains(out.String(), tc.want) {
				t.Fatalf("exit %d; stdout %q; stderr %q", rc, &out, &stderr)
			}
			for _, line := range tc.omit {
				if strings.Contains(out.String(), line) {
					t.Fatalf("unexpected %q in %s", line, &out)
				}
			}
		})
	}
	for _, rejected := range []struct {
		args []string
		want string
	}{
		{[]string{"interfaces", "1/0/99"}, "no running interface stanza"},
		{[]string{"section"}, "usage:"},
		{[]string{"wlan", "Guest", "sanitized"}, "not available on this connection"},
	} {
		var out, stderr bytes.Buffer
		args := []string{"command", "--host", jetStreamFixture(root), "show", "running-config"}
		if rc := lancli.Run(t.Context(), append(args, rejected.args...), nil, &out, &stderr, "test-version"); rc == 0 ||
			out.Len() != 0 || !strings.Contains(stderr.String(), rejected.want) {
			t.Fatalf("%v: exit %d; stdout %q; stderr %q", rejected.args, rc, &out, &stderr)
		}
	}
}

func TestUnifiedShellStagesAndCommitsToSwitchReplay(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(config, []byte("{}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LANCONTROL_CONFIG", config)
	input, err := os.CreateTemp(t.TempDir(), "input")
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	script := "configure session\nvlan 77\nname lab77\nexit\nshow pending\ncommit --dry-run\nshow vlan brief\ncommit\nshow vlan brief\nexit\n"
	if _, err := input.WriteString(script); err != nil {
		t.Fatal(err)
	}
	if _, err := input.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	var out, stderr bytes.Buffer
	if rc := lancli.Run(t.Context(), []string{"connect", jetStreamFixture(root)}, input, &out, &stderr, "test-version"); rc != 0 {
		t.Fatalf("staged session exit %d: %s", rc, &stderr)
	}
	before, after, found := strings.Cut(out.String(), "Committed and verified running configuration.")
	if !found || !strings.Contains(before, "Commit check passed.") || strings.Contains(before, "\n77    lab77") || !strings.Contains(after, "\n77    lab77") {
		t.Fatalf("VLAN should appear in the live table only after commit: %s", &out)
	}
	out.Reset()
	stderr.Reset()
	block := "configure session\nvlan 78\nname lab78\nexit\ncommit"
	args := []string{"command", "--host", jetStreamFixture(root), "--dry-run", block}
	if rc := lancli.Run(t.Context(), args, input, &out, &stderr, "test-version"); rc != 0 || !strings.Contains(out.String(), "Commit check passed.") ||
		strings.Contains(out.String(), "Committed and verified") {
		t.Fatalf("one-shot preview exit %d: %s %s", rc, &out, &stderr)
	}
}
