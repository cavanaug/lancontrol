package firmware

import (
	"regexp"
	"slices"
	"strconv"
)

var (
	trendnetVersion = regexp.MustCompile(`^[vV]?([0-9]+)\.([0-9]+)\.([0-9]+)$`)
	sodolaVersion   = regexp.MustCompile(`^[vV]([0-9]+)\.([0-9]+)$`)
	tpLinkVersion   = regexp.MustCompile(`^([0-9]+)\.([0-9]+)\.([0-9]+) Build ([0-9]{8}) Rel\.([0-9]+)$`)
	openWrtVersion  = regexp.MustCompile(`^([0-9]+)\.([0-9]+)\.([0-9]+)$`)
)

// OpenWrtReleaseParts returns the numeric components of a stable release, or
// nil for a snapshot, prerelease, or malformed release.
func OpenWrtReleaseParts(version string) []uint64 {
	return versionParts(openWrtVersion, version)
}

func older(vendor, running, latest string) bool {
	var format *regexp.Regexp
	switch vendor {
	case "TRENDnet":
		format = trendnetVersion
	case "SODOLA":
		format = sodolaVersion
	case "TP-Link":
		format = tpLinkVersion
	case "OpenWrt":
		format = openWrtVersion
	default:
		return false
	}
	have, want := versionParts(format, running), versionParts(format, latest)
	return have != nil && want != nil && slices.Compare(have, want) < 0
}

func versionParts(format *regexp.Regexp, value string) []uint64 {
	match := format.FindStringSubmatch(value)
	if match == nil {
		return nil
	}
	parts := make([]uint64, 0, len(match)-1)
	for _, field := range match[1:] {
		number, err := strconv.ParseUint(field, 10, 64)
		if err != nil {
			return nil
		}
		parts = append(parts, number)
	}
	return parts
}
