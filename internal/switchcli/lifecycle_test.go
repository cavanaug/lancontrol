package switchcli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestLifecycleCommandsRequireApply(t *testing.T) {
	for _, command := range []string{"write memory", "reload"} {
		var out, stderr bytes.Buffer
		err := run(t.Context(), append([]string{"command", "--host", "http://127.0.0.1:1"}, strings.Fields(command)...), nil, &out, &stderr)
		if err == nil || !strings.Contains(err.Error(), "requires --apply") {
			t.Errorf("%s: %v, want explicit apply requirement", command, err)
		}
	}
}

func TestLifecycleCommandsCannotRunInsideConfiguration(t *testing.T) {
	c := console{device: &switches.Connection{}, configuring: true}
	for _, command := range []string{"write memory --apply", "reload --apply"} {
		if err := c.execute(t.Context(), strings.Fields(command)); err == nil ||
			!strings.Contains(err.Error(), "exit configuration mode") {
			t.Errorf("%s: %v, want configuration mode rejection", command, err)
		}
	}
}
