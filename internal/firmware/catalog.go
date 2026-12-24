// Package firmware provides firmware qualification and release advisories.
package firmware

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

const (
	GLMT6000Model    = "GL.iNet GL-MT6000"
	GLMT6000Board    = "glinet,gl-mt6000"
	GLMT6000Firmware = "25.12.6 r33311-981c978eff"
)

var glmt6000ReleaseSeries = regexp.MustCompile(`^25\.12\.[0-9]+$`)

// SupportsGLMT6000Build admits stable releases in the 25.12 series. In
// verified-only mode it admits the lab-qualified and operator-attested builds.
// Callers also check the board identity and native capabilities.
func SupportsGLMT6000Build(build string, verifiedOnly bool) bool {
	if verifiedOnly {
		return build == GLMT6000Firmware || build == "25.12.7 r33553-be3d18fc70"
	}
	release, _, _ := strings.Cut(build, " ")
	return glmt6000ReleaseSeries.MatchString(release)
}

type identity struct{ vendor, model, hardware string }

var (
	ErrUnknownRevision = errors.New("no qualified firmware for this model and hardware revision")
	errUnqualified     = errors.New("the reported firmware build has not been qualified")
)

// Outdated reports an older release for an exact model and hardware key.
type Outdated struct {
	Vendor, Model, Hardware string
	Running, Recommended    string
}

func (e *Outdated) Error() string {
	return fmt.Sprintf("Warning: %s %s (hardware %s) is running firmware %s, which may be incompatible; upgrade to %s, the latest firmware supported by this build.",
		e.Vendor, e.Model, e.Hardware, e.Running, e.Recommended)
}

// Check accepts only the exact cataloged build. A successful check still
// requires the driver to qualify the protocol, layout and any other evidence.
func Check(vendor, model, hardware, running string) error {
	return deviceCatalog.check(vendor, model, hardware, running)
}

func (c catalog) check(vendor, model, hardware, running string) error {
	key := identity{vendor, model, hardware}
	want, ok := c.switches[key]
	if !ok {
		return ErrUnknownRevision
	}
	if want == "" {
		return errUnqualified
	}
	if running == want {
		return nil
	}
	if older(vendor, running, want) {
		return &Outdated{vendor, model, hardware, running, want}
	}
	return errUnqualified
}
