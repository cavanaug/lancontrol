package wificli

import (
	"fmt"
	"strings"

	"github.com/cavanaug/lancontrol/internal/display"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

// operatingModeReader is implemented optionally by wireless backends with an
// authenticated, display-ready mode. It is not part of wireless-v1.
type operatingModeReader interface{ OperatingMode() string }

// A nonempty restriction reason means the authenticated mode is identity-only.
// Both methods report cached connection metadata, without device I/O.
type operatingModeRestrictor interface{ OperatingModeRestriction() string }

type operatingMode struct {
	name, restriction string
}

func readOperatingMode(backend wireless.Backend) operatingMode {
	var mode operatingMode
	if reader, ok := backend.(operatingModeReader); ok {
		mode.name = strings.TrimSpace(reader.OperatingMode())
	}
	if reader, ok := backend.(operatingModeRestrictor); ok {
		mode.restriction = strings.TrimSpace(reader.OperatingModeRestriction())
	}
	return mode
}

func (s *console) showOperatingMode() error {
	if s.mode.name != "" {
		_, err := fmt.Fprintln(s.out, "Operating mode:", display.Value(s.mode.name))
		return err
	}
	return nil
}

func (m operatingMode) unsupported() error {
	name := m.name
	if name == "" {
		name = "unknown"
	}
	return wireless.Unsupported(fmt.Sprintf("Lancontrol limits operations in %s mode: %s", display.Value(name), display.Value(m.restriction)))
}

func isModeDiagnostic(words []string) bool {
	if len(words) != 2 || words[0] != "show" {
		return false
	}
	switch words[1] {
	case "version", "device", "capabilities":
		return true
	default:
		return false
	}
}
