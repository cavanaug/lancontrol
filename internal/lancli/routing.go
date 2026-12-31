package lancli

import (
	"context"
	"strings"
)

// domain adapts a set of qualified services, not a classification of the device.
type domain interface {
	Execute(context.Context, []string) error
	Commands() []string
	Prompt() string
	Pending() bool
	Configuring() bool
	Close()
}

func connectedCommand(words []string, domains ...domain) domain {
	var found domain
	longest := 0
	for _, candidate := range domains {
		if candidate == nil {
			continue
		}
		for _, entry := range candidate.Commands() {
			prefix := commandPrefix(entry)
			if len(words) >= len(prefix) && len(prefix) > longest && equalCommandPrefix(words, prefix) {
				found, longest = candidate, len(prefix)
			}
		}
	}
	return found
}

func commandPrefix(entry string) []string {
	words := strings.Fields(entry)
	for i, word := range words {
		if strings.HasPrefix(word, "[") || strings.HasPrefix(word, "{") || word == strings.ToUpper(word) && word != strings.ToLower(word) {
			return words[:i]
		}
	}
	return words
}

func equalCommandPrefix(words, prefix []string) bool {
	for i, token := range prefix {
		if !strings.EqualFold(words[i], token) {
			return false
		}
	}
	return true
}
