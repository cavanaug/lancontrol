package shellio

import (
	"slices"
	"strings"
	"unicode"
)

// Complete inserts command suffixes without replacing existing text.
func Complete(commands []string, line []rune, cursor int) ([][]rune, int) {
	if cursor < len(line) && !unicode.IsSpace(line[cursor]) {
		return nil, 0
	}
	start := cursor
	for start > 0 && !unicode.IsSpace(line[start-1]) {
		start--
	}
	words := strings.Fields(strings.ToLower(string(line[:start])))
	prefix := strings.ToLower(string(line[start:cursor]))
	seen := make(map[string]bool)
	var candidates []string
	for _, command := range commands {
		fields := strings.Fields(command)
		if len(fields) <= len(words) || !slices.Equal(fields[:len(words)], words) {
			continue
		}
		word := fields[len(words)]
		if word == strings.ToLower(word) && !strings.HasPrefix(word, "[") &&
			strings.HasPrefix(word, prefix) && !seen[word] {
			seen[word] = true
			candidates = append(candidates, word)
		}
	}
	if len(candidates) == 0 {
		return nil, 0
	}
	slices.Sort(candidates)
	matches := make([][]rune, 0, len(candidates))
	for _, word := range candidates {
		match := word[len(prefix):]
		if len(candidates) == 1 && cursor == len(line) {
			match += " "
		}
		matches = append(matches, []rune(match))
	}
	return matches, cursor - start
}
