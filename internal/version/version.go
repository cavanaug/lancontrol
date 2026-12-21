// Package version supplies the build version shared by all three commands.
package version

import (
	_ "embed"
	"strings"
)

//go:embed VERSION
var base string

// Tagged builds set release via -ldflags.
var release string

func Current() string {
	if release != "" {
		return release
	}
	return strings.TrimSpace(base) + "+dev"
}
