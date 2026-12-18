package tplinkeasymanaged

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"
)

var (
	// The data declarations are literals terminated by a semicolon. Keep
	// semicolons in quoted data, and never execute script from a capture.
	dataLiteral = regexp.MustCompile(`^(?:"(?:\\.|[^"\\])*"|'[^'\\]*'|[^;'"\\])+;`)
	dataToken   = regexp.MustCompile(`"(?:\\.|[^"\\])*"(?:\s*:)?|'[^'\\]*'|[A-Za-z_][A-Za-z_0-9]*\s*:|,\s*[}\]]|[{}]|\bnull\b`)
)

func parseData(page []byte, name string, out any) error {
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(page))
	if err != nil {
		return fmt.Errorf("invalid TP-Link HTML: %w", err)
	}
	declaration := regexp.MustCompile(`(?m)(?:^|;)\s*var\s+` + regexp.QuoteMeta(name) + `\s*=\s*`)
	var literal string
	matches := 0
	doc.Find("script").Each(func(_ int, script *goquery.Selection) {
		source := script.Text()
		for _, index := range declaration.FindAllStringIndex(source, -1) {
			matches++
			literal = dataLiteral.FindString(source[index[1]:])
		}
	})
	if matches != 1 || literal == "" {
		return fmt.Errorf("TP-Link capture did not return one %s data declaration", name)
	}

	var objects []map[string]bool
	invalid := false
	normalized := dataToken.ReplaceAllStringFunc(strings.TrimSuffix(literal, ";"), func(token string) string {
		if token[0] == ',' {
			token = token[len(token)-1:]
		}
		switch {
		case token == "{":
			objects = append(objects, make(map[string]bool))
		case token == "}":
			if len(objects) != 0 {
				objects = objects[:len(objects)-1]
			}
		case token == "null":
			invalid = true // JSON decodes null into zero for primitive array entries.
		case strings.HasSuffix(token, ":"):
			key := strings.TrimSpace(strings.TrimSuffix(token, ":"))
			if strings.HasPrefix(key, `"`) && json.Unmarshal([]byte(key), &key) != nil {
				invalid = true
			}
			if len(objects) != 0 {
				fields := objects[len(objects)-1]
				// JSON's struct decoder also matches input keys case-insensitively.
				folded := strings.ToLower(key)
				invalid = invalid || fields[folded]
				fields[folded] = true
			}
			return strconv.Quote(key) + ":"
		case token[0] == '\'':
			return strconv.Quote(token[1 : len(token)-1])
		}
		return token
	})
	if invalid || json.Unmarshal([]byte(normalized), out) != nil {
		return fmt.Errorf("invalid TP-Link %s data", name)
	}
	return nil
}
