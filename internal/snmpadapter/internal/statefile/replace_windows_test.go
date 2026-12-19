package statefile

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestExtendedWin32Path(t *testing.T) {
	// Model a nested state directory and the hex-encoded name of a long target.
	tail := strings.Repeat(`nested-state\`, 7) + "snmp-engine-" + strings.Repeat("61", 100) + ".pending"
	absolute, err := filepath.Abs(tail)
	if err != nil {
		t.Fatal(err)
	}
	relativeWant := `\\?\` + absolute
	if unc, ok := strings.CutPrefix(absolute, `\\`); ok {
		relativeWant = `\\?\UNC\` + unc
	}
	for _, tc := range []struct {
		name string
		path string
		want string
	}{
		{"local", `C:\` + tail, `\\?\C:\` + tail},
		{"UNC", `\\server\share\` + tail, `\\?\UNC\server\share\` + tail},
		{"literal local", `\\?\C:\` + tail, `\\?\C:\` + tail},
		{"literal UNC", `\\?\UNC\server\share\` + tail, `\\?\UNC\server\share\` + tail},
		{"literal volume", `\\?\Volume{guid}\` + tail, `\\?\Volume{guid}\` + tail},
		{"NT prefix", `\??\C:\` + tail, `\??\C:\` + tail},
		{"device path", `\\.\C:\` + tail, `\\.\C:\` + tail},
		{"short local", `C:\state\file`, `C:\state\file`},
		{"short UNC", `\\server\share\file`, `\\server\share\file`},
		{"relative path", tail, relativeWant},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := extendedWin32Path(tc.path); err != nil || got != tc.want {
				t.Fatalf("extendedWin32Path(%q) = %q, %v; want %q", tc.path, got, err, tc.want)
			}
		})
	}
}
