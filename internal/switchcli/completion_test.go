package switchcli

import (
	"reflect"
	"testing"

	"github.com/cavanaug/lancontrol/internal/shellio"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestConsoleCompletionFollowsModeAndCapabilities(t *testing.T) {
	readOnly := testReadOnlySwitch{}
	plan := &testStagedVLAN{}
	tests := []struct {
		name, line string
		console    console
		want       []string
	}{
		{name: "disconnected commands", line: "con", want: []string{"nect "}},
		{name: "disconnected hides show", line: "sho"},
		{name: "connect option", line: "connect --h", want: []string{"elp "}},
		{
			name: "full capabilities option", line: "show capabilities a",
			console: console{device: &switches.Connection{Session: readOnly}},
			want:    []string{"ll "},
		},
		{
			name: "read-only subcommand", line: "SHOW VLAN B",
			console: console{device: &switches.Connection{Services: switches.Services{VLAN: readOnly}}},
			want:    []string{"rief "},
		},
		{
			name: "unsupported read", line: "show inter",
			console: console{device: &switches.Connection{Services: switches.Services{VLAN: readOnly}}},
		},
		{
			name: "visual command", line: "show vi",
			console: console{device: &switches.Connection{Session: testPanelGS308T{}}},
			want:    []string{"sual "},
		},
		{
			name: "no visual uplink override", line: "show visual u",
			console: console{device: &switches.Connection{Session: testPanelGS308T{}}},
		},
		{
			name: "VLAN visual when readable", line: "show visual v",
			console: console{device: &switches.Connection{Session: testPanelGS308T{},
				Services: switches.Services{VLAN: testPanelGS308T{}, PortVLAN: testPanelGS308T{}}}},
			want: []string{"lan "},
		},
		{
			name: "LAG visual when readable", line: "show visual la",
			console: console{device: &switches.Connection{Services: switches.Services{LAG: testLAGDescriptions{}}}},
			want:    []string{"gg "},
		},
		{
			name: "LAG visual hidden without membership", line: "show visual la",
			console: console{device: &switches.Connection{Session: testPanelGS308T{}}},
		},
		{
			name: "commit option", line: "commit --d",
			console: console{device: &switches.Connection{Services: switches.Services{VLANEdit: plan}}},
			want:    []string{"ry-run "},
		},
		{
			name: "VLAN edit subcommand", line: "tagged ",
			console: console{device: &switches.Connection{Services: switches.Services{VLANEdit: plan}},
				configuring: true, configMode: "config-vlan", plan: plan},
			want: []string{"ports "},
		},
		{
			name: "commit unavailable in live configuration mode", line: "commit --",
			console: console{device: &switches.Connection{Services: switches.Services{VLANEdit: plan}}, configuring: true, liveConfig: true},
		},
		{
			name: "discover live configuration", line: "configure ter",
			console: console{device: &switches.Connection{Services: switches.Services{VLANEdit: plan}}},
			want:    []string{"minal "},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			line := []rune(tc.line)
			matches, _ := tc.console.complete(line, len(line))
			var got []string
			for _, suffix := range matches {
				got = append(got, string(suffix))
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("completion suffixes = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestConsoleCompletionPreservesTextAfterTheCursor(t *testing.T) {
	c := console{}
	if matches, _ := c.complete([]rune("connect --help"), len([]rune("con"))); len(matches) != 0 {
		t.Fatalf("completion would corrupt an existing word: %q", matches)
	}
	if matches, length := c.complete([]rune("con --help"), 3); len(matches) != 1 || string(matches[0]) != "nect" || length != 3 {
		t.Fatalf("completion before an existing argument: %q, replace offset %d", matches, length)
	}
}

func TestShellEditingModeFollowsEditorWithExplicitOverride(t *testing.T) {
	for _, tc := range []struct {
		mode, editor string
		want         bool
	}{
		{"auto", "nvim -f", true},
		{"auto", "/usr/bin/vim.basic", true},
		{"auto", `"/path with spaces/bin/vi" -n`, true},
		{"auto", "emacs -nw", false},
		{"auto", "", false},
		{"emacs", "nvim", false},
		{"vi", "nano", true},
	} {
		got, err := shellio.ViMode(tc.mode, tc.editor)
		if err != nil || got != tc.want {
			t.Errorf("editing mode %q with EDITOR=%q: Vim=%t, error=%v, want %t", tc.mode, tc.editor, got, err, tc.want)
		}
	}
	if _, err := shellio.ViMode("visual", "vim"); err == nil {
		t.Error("accepted invalid editing mode")
	}
}
