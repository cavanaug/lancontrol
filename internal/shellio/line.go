package shellio

import (
	"errors"
	"strconv"
	"strings"
	"unicode"
)

// SplitQuotedLine splits a console command with optional double-quoted arguments.
func SplitQuotedLine(line string) ([]string, error) {
	var words []string
	for line = strings.TrimLeftFunc(line, unicode.IsSpace); line != ""; line = strings.TrimLeftFunc(line, unicode.IsSpace) {
		if line[0] == '"' {
			quoted, err := strconv.QuotedPrefix(line)
			if err != nil {
				return nil, errors.New("unterminated or invalid quoted argument")
			}
			value, err := strconv.Unquote(quoted)
			line = line[len(quoted):]
			if err != nil || line != "" && strings.TrimLeftFunc(line, unicode.IsSpace) == line {
				return nil, errors.New("quoted arguments must be separated by spaces")
			}
			words = append(words, value)
			continue
		}
		end := strings.IndexFunc(line, unicode.IsSpace)
		if end == -1 {
			words = append(words, line)
			break
		}
		words, line = append(words, line[:end]), line[end:]
	}
	return words, nil
}
