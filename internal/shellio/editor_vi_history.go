package shellio

import (
	"strings"
	"unicode"

	"github.com/chzyer/readline"
)

type viQuery struct {
	text      []rune
	direction int
}

type viSearch struct {
	query viQuery
	draft viLine
	start int
	match int
}

func searchDirection(backward bool) int {
	if backward {
		return -1
	}
	return 1
}

func (v *viKeys) moveHistory(line viLine, direction, count int) viLine {
	if v.historyAt == len(v.history) {
		v.draft = line.clone()
	}
	next := max(0, min(len(v.history), v.historyAt+direction*count))
	if next == v.historyAt {
		return line
	}
	return v.recall(next)
}

func (v *viKeys) recall(at int) viLine {
	v.historyAt = at
	line := v.draft.clone()
	if at < len(v.history) {
		text := []rune(v.history[at])
		line = viLine{text, len(text)}
	}
	v.original, v.hasOriginal, v.undo = line.clone(), true, nil
	v.insertion = nil
	if !v.normal {
		v.insertion = &viInsertion{before: line.clone(), base: line.clone(), command: viCommand{key: 'i', count: 1}}
	}
	return line
}

func (v *viKeys) beginSearch(line viLine, direction int) viLine {
	v.search = &viSearch{
		query: viQuery{direction: direction}, draft: line.clone(), start: v.historyAt, match: -1,
	}
	v.showSearchPrompt()
	return line
}

func (v *viKeys) showSearchPrompt() {
	direction := "/"
	if v.search.query.direction > 0 {
		direction = "?"
	}
	v.operation.SetPrompt(direction + string(v.search.query.text) + ": ")
}

func (v *viKeys) searchKey(line viLine, key rune) viLine {
	s := v.search
	start := s.start
	switch key {
	case readline.CharEsc:
		v.search, v.normal = nil, true
		v.operation.SetPrompt(v.prompt)
		return s.draft
	case readline.CharBackspace, readline.CharCtrlH:
		if len(s.query.text) > 0 {
			s.query.text = s.query.text[:len(s.query.text)-1]
		}
	case readline.CharBckSearch, readline.CharFwdSearch:
		s.query.direction = searchDirection(key == readline.CharBckSearch)
		if s.match >= 0 {
			start = s.match
		}
		if len(s.query.text) == 0 {
			s.query.text = append([]rune(nil), v.lastQuery.text...)
		}
	default:
		if !unicode.IsPrint(key) {
			return line
		}
		s.query.text = append(s.query.text, key)
	}
	v.showSearchPrompt()
	s.match = v.findHistory(start, s.query, 1)
	if s.match >= 0 {
		text := []rune(v.history[s.match])
		return viLine{text, len(text)}
	}
	return s.draft
}

func (v *viKeys) finishSearchInput(key rune) (rune, bool) {
	if key == readline.CharDelete {
		return key, false
	}
	s := v.search
	v.search = nil
	v.operation.SetPrompt(v.prompt)
	accept := key == readline.CharEnter || key == readline.CharCtrlJ
	if accept && len(s.query.text) == 0 {
		s.query.text = v.lastQuery.text
		s.match = v.findHistory(s.start, s.query, 1)
	}
	line := s.draft
	if accept && s.match >= 0 {
		if v.historyAt == len(v.history) {
			v.draft = s.draft
		}
		v.lastQuery = s.query
		line = v.recall(s.match)
	}
	v.operation.SetBuffer(string(line.text))
	// Normal-mode search recalls a line for editing, without executing it.
	return key, key == 0 || (accept && !v.normal)
}

func (v *viKeys) findHistory(from int, query viQuery, count int) int {
	if len(query.text) == 0 {
		return -1
	}
	text := string(query.text)
	for i := from + query.direction; i >= 0 && i < len(v.history); i += query.direction {
		if strings.Contains(v.history[i], text) {
			count--
			if count == 0 {
				return i
			}
		}
	}
	return -1
}

func (v *viKeys) repeatSearch(line viLine, key rune, count int) viLine {
	query := v.lastQuery
	if key == 'N' {
		query.direction = -query.direction
	}
	if at := v.findHistory(v.historyAt, query, count); at >= 0 {
		if v.historyAt == len(v.history) {
			v.draft = line.clone()
		}
		return v.recall(at)
	}
	return line
}
