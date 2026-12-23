package shellio

import (
	"unicode"

	"github.com/chzyer/readline"
)

type viMotion struct {
	point     int
	inclusive bool
}

func (v *viKeys) motion(line viLine, cmd viCommand) (viMotion, bool) {
	at, size := line.point, len(line.text)
	switch cmd.motion {
	case 'h', readline.CharBackward:
		return viMotion{point: max(0, at-cmd.count)}, true
	case 'l', ' ', readline.CharForward:
		return viMotion{point: min(size, at+cmd.count)}, true
	case '0', readline.CharLineStart:
		return viMotion{}, true
	case '^':
		return viMotion{point: firstNonblank(line.text)}, true
	case '$', readline.CharLineEnd:
		return viMotion{point: size}, true
	case 'w', 'W', 'b', 'B', 'e', 'E':
		return wordMotion(line, cmd), true
	case 'f', 'F', 't', 'T', ';', ',':
		return v.findMotion(line, cmd)
	}
	return viMotion{}, false
}

func firstNonblank(text []rune) int {
	for i, r := range text {
		if !unicode.IsSpace(r) {
			return i
		}
	}
	return len(text)
}

// Vi's lowercase motions distinguish words and punctuation; uppercase
// motions treat each group of non-whitespace characters as one word.
func wordClass(r rune, big bool) int {
	switch {
	case unicode.IsSpace(r):
		return 0
	case big, r == '_', unicode.IsLetter(r), unicode.IsNumber(r), unicode.IsMark(r):
		return 1
	default:
		return 2
	}
}

func wordMotion(line viLine, cmd viCommand) viMotion {
	text, at := line.text, line.point
	big := cmd.motion == 'W' || cmd.motion == 'B' || cmd.motion == 'E'
	wordEnd := cmd.motion == 'e' || cmd.motion == 'E'
	for range min(cmd.count, len(text)+1) {
		switch cmd.motion {
		case 'w', 'W':
			if at < len(text) && wordClass(text[at], big) != 0 {
				class := wordClass(text[at], big)
				for at < len(text) && wordClass(text[at], big) == class {
					at++
				}
			}
			for at < len(text) && wordClass(text[at], big) == 0 {
				at++
			}
		case 'b', 'B':
			at = max(0, at-1)
			for at > 0 && wordClass(text[at], big) == 0 {
				at--
			}
			if len(text) > 0 {
				class := wordClass(text[at], big)
				for at > 0 && wordClass(text[at-1], big) == class {
					at--
				}
			}
		default:
			if at+1 < len(text) {
				at++
			}
			for at < len(text) && wordClass(text[at], big) == 0 {
				at++
			}
			if at < len(text) {
				class := wordClass(text[at], big)
				for at+1 < len(text) && wordClass(text[at+1], big) == class {
					at++
				}
			}
		}
	}
	return viMotion{point: at, inclusive: wordEnd}
}

func viFindMotion(key rune) bool {
	return key == 'f' || key == 'F' || key == 't' || key == 'T'
}

func (v *viKeys) findMotion(line viLine, cmd viCommand) (viMotion, bool) {
	repeat := cmd.motion == ';' || cmd.motion == ','
	find := cmd
	if repeat {
		find = v.lastFind
	}
	if find.target == 0 {
		return viMotion{}, false
	}
	direction := 1
	if find.motion == 'F' || find.motion == 'T' {
		direction = -1
	}
	if cmd.motion == ',' {
		direction = -direction
	}
	till := find.motion == 't' || find.motion == 'T'
	count := cmd.count
	for at := line.point + direction; at >= 0 && at < len(line.text); at += direction {
		if line.text[at] != find.target || repeat && till && at == line.point+direction {
			continue
		}
		count--
		if count == 0 {
			if !repeat {
				v.lastFind = find
			}
			if till {
				at -= direction
			}
			return viMotion{point: at, inclusive: direction > 0}, true
		}
	}
	return viMotion{}, false
}
