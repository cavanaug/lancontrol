package trendnetedge

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
)

type dataScript map[string]json.RawMessage

var (
	assignment = regexp.MustCompile(`^var\s+([A-Za-z_][A-Za-z0-9_]*)\s*=\s*((?:'(?:[^'\\\r\n]|\\.)*'|"(?:[^"\\\r\n]|\\.)*"|[^;'"])+);`)
	literal    = regexp.MustCompile(`'(?:[^'\\\r\n]|\\.)*'|"(?:[^"\\\r\n]|\\.)*"|,\s*\]`)
	// The stock LBD formatter terminates this assignment with a newline instead of a semicolon.
	loopRecoveryAssignment = regexp.MustCompile(`^var (ds_LBDRecv)=([0-9]+)(?:\r?\n|$)`)
)

// The firmware emits an assignment per native field, with numbers, strings
// and arrays. Decode that data subset without running JavaScript or matching
// variable names inside switch-configured strings.
func parseData(body string) (dataScript, error) {
	data := make(dataScript)
	body = strings.TrimSpace(body)
	for body != "" {
		match := loopRecoveryAssignment.FindStringSubmatch(body)
		if match == nil {
			match = assignment.FindStringSubmatch(body)
		}
		if match == nil {
			return nil, invalidData("data script")
		}
		name := match[1]
		raw := literal.ReplaceAllStringFunc(match[2], func(token string) string {
			switch token[0] {
			case '\'':
				content := token[1 : len(token)-1]
				return `"` + strings.ReplaceAll(strings.ReplaceAll(content, `\'`, `'`), `"`, `\"`) + `"`
			case ',':
				return "]"
			default:
				return token
			}
		})
		if data[name] != nil || !json.Valid([]byte(raw)) {
			return nil, invalidData(name)
		}
		data[name] = json.RawMessage(raw)
		body = strings.TrimSpace(body[len(match[0]):])
	}
	return data, nil
}

func (d dataScript) decode(name string, out any) error {
	if raw := d[name]; raw == nil || strings.TrimSpace(string(raw)) == "null" || json.Unmarshal(raw, out) != nil {
		return invalidData(name)
	}
	return nil
}

func (d dataScript) number(name string, min, max int) (int, error) {
	var value int
	if err := d.decode(name, &value); err != nil || value < min || value > max {
		return 0, invalidData(name)
	}
	return value, nil
}

func invalidData(field string) error {
	return fmt.Errorf("%w: invalid EdgeSmart %s", switches.ErrUnsupported, field)
}
