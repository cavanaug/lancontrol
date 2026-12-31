package switchcli

import (
	"context"
	"errors"
	"strings"

	"github.com/cavanaug/lancontrol/internal/lanconfig"
)

// RunningConfigSelectionDomain binds a display-only selection of the wired
// configuration. It cannot be used for export or restore.
func (s *LanConsole) RunningConfigSelectionDomain(selector string, args []string) (lanconfig.Domain, error) {
	domain := lanconfig.Domain{Kind: lanconfig.Switch}
	var port string
	var prefix []string
	switch selector {
	case "interfaces":
		if len(args) > 1 || len(args) == 1 && !eosNameToken(args[0]) {
			return domain, errors.New("usage: show running-config interfaces [PORT]")
		}
		if len(args) == 1 {
			port = args[0]
		}
	case "section":
		prefix = strings.Fields(strings.Join(args, " "))
		if len(prefix) == 0 {
			return domain, errors.New("usage: show running-config section COMMAND")
		}
	default:
		return domain, errors.New("unknown wired running-config selector")
	}
	show := s.RunningConfigDomain().Show
	if show != nil {
		domain.Show = func(ctx context.Context) (string, error) {
			body, err := show(ctx)
			if err != nil {
				return "", err
			}
			selected := selectWiredConfig(body, selector, port, prefix)
			if selected == "" {
				if port != "" {
					return "", errors.New("no running interface stanza matches the requested port")
				}
				return "! No matching wired configuration statements.\n", nil
			}
			return selected, nil
		}
	}
	return domain, nil
}

// Work with the wired renderer's own output: a stanza is a top-level
// statement plus its indented children, not everything between two ! lines.
// That distinction matters for adjacent global statements such as LLDP timers.
func selectWiredConfig(body, selector, port string, prefix []string) string {
	var selected strings.Builder
	var stanza []string
	flush := func() {
		if len(stanza) == 0 {
			return
		}
		defer func() { stanza = stanza[:0] }()
		if selector == "interfaces" {
			head := strings.Fields(stanza[0])
			if len(head) != 2 || head[0] != "interface" || port != "" && port != head[1] {
				return
			}
		} else {
			if !matchesConfigPrefix(stanza[0], prefix) {
				matched := stanza[:1]
				for _, line := range stanza[1:] {
					if matchesConfigPrefix(line, prefix) {
						matched = append(matched, line)
					}
				}
				if len(matched) == 1 {
					return
				}
				stanza = matched
			}
		}
		selected.WriteString(strings.Join(stanza, "\n"))
		selected.WriteString("\n!\n")
	}
	for line := range strings.SplitSeq(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "!" {
			flush()
		}
		if trimmed == "" || strings.HasPrefix(trimmed, "!") {
			continue
		}
		if line == strings.TrimLeft(line, " \t") {
			flush()
		} else if len(stanza) == 0 {
			continue
		}
		stanza = append(stanza, line)
	}
	flush()
	return selected.String()
}

func matchesConfigPrefix(line string, prefix []string) bool {
	words := strings.Fields(line)
	if len(words) > 0 && words[0] == "no" && !strings.EqualFold(prefix[0], "no") {
		words = words[1:]
	}
	if len(words) < len(prefix) {
		return false
	}
	for i, word := range prefix {
		if !strings.EqualFold(word, words[i]) {
			return false
		}
	}
	return true
}
