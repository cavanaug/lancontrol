// Package display formats values for human-readable command output.
package display

import (
	"strconv"
	"strings"
	"unicode"
)

// Value preserves printable text, including literal quotes, and escapes
// control and formatting characters so a field stays on one output line.
func Value(value string) string {
	value = strings.ToValidUTF8(value, "\uFFFD")
	if !strings.ContainsFunc(value, needsEscape) {
		return value
	}
	var text strings.Builder
	for _, r := range value {
		if needsEscape(r) {
			escaped := strconv.QuoteRuneToASCII(r)
			text.WriteString(escaped[1 : len(escaped)-1])
		} else {
			text.WriteRune(r)
		}
	}
	return text.String()
}

func needsEscape(r rune) bool {
	return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r)
}
