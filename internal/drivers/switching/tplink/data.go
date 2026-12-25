package tplink

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"
)

var (
	dataLiteral = regexp.MustCompile(`^(\{(?:"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|[^"'{}])*\}|\[[\s0-9,-]*\]|[0-9]+)(?:\s*;|[ \t\r]*\n\s*var\b|\s*$)`)
	dataToken   = regexp.MustCompile(`"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|[A-Za-z_][A-Za-z_0-9]*\s*:|0[xX][0-9A-Fa-f]+|,\s*[\]}]|\bnull\b`)
)

// readData parses the UI's flat JavaScript data literals as JSON without
// evaluating the script. It converts identifier keys, single-quoted strings,
// and hexadecimal numbers; the JSON decoder rejects non-data expressions.
func (d *device) readData(ctx context.Context, path, name string, out any) error {
	page, err := d.request(ctx, path, nil)
	if err != nil {
		return err
	}
	document, err := goquery.NewDocumentFromReader(bytes.NewReader(page))
	if err != nil {
		return fmt.Errorf("could not parse TP-Link %s page", path)
	}
	return parsePageData(document, path, name, out)
}

func parsePageData(document *goquery.Document, path, name string, out any) error {
	declaration := regexp.MustCompile(`(?m)(?:^|;)\s*var\s+` + regexp.QuoteMeta(name) + `\s*=\s*`)
	var literal string
	declarations := 0
	document.Find("script").Each(func(_ int, script *goquery.Selection) {
		source := script.Text()
		for _, index := range declaration.FindAllStringIndex(source, -1) {
			declarations++
			if match := dataLiteral.FindStringSubmatch(source[index[1]:]); match != nil {
				literal = match[1]
			}
		}
	})
	if declarations != 1 || literal == "" {
		return fmt.Errorf("TP-Link %s did not return one %s data declaration", path, name)
	}
	keys := make(map[string]bool)
	invalid := false
	normalized := dataToken.ReplaceAllStringFunc(literal, func(token string) string {
		switch {
		case strings.HasPrefix(token, `"`):
			return token
		case strings.HasPrefix(token, `'`):
			return jsonString(token)
		case token == "null":
			// In numeric arrays, JSON would silently decode null as zero,
			// which can mean a down link or an empty membership mask.
			invalid = true
			return token
		case token[0] == ',':
			return token[len(token)-1:]
		case strings.HasSuffix(token, ":"):
			key := strings.TrimSpace(strings.TrimSuffix(token, ":"))
			folded := strings.ToLower(key)
			invalid = invalid || keys[folded]
			keys[folded] = true
			return strconv.Quote(key) + ":"
		default:
			number, err := strconv.ParseUint(token[2:], 16, 64)
			if err != nil {
				return token
			}
			return strconv.FormatUint(number, 10)
		}
	})
	if invalid || json.Unmarshal([]byte(normalized), out) != nil {
		return fmt.Errorf("TP-Link %s returned invalid %s data", path, name)
	}
	return nil
}

func jsonString(singleQuoted string) string {
	var quoted strings.Builder
	quoted.WriteByte('"')
	for i := 1; i < len(singleQuoted)-1; i++ {
		char := singleQuoted[i]
		switch char {
		case '"':
			quoted.WriteByte('\\')
		case '\\':
			i++
			char = singleQuoted[i]
			if char != '\'' {
				quoted.WriteByte('\\')
			}
		}
		quoted.WriteByte(char)
	}
	quoted.WriteByte('"')
	return quoted.String()
}
