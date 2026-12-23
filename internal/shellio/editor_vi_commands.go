package shellio

import (
	"slices"
	"unicode"
)

const viCountLimit = 10000

type viLine struct {
	text  []rune
	point int
}

func (line viLine) clone() viLine {
	return viLine{slices.Clone(line.text), line.point}
}

func (line viLine) replace(start, end int, text []rune) viLine {
	next := make([]rune, 0, len(line.text)-(end-start)+len(text))
	next = append(next, line.text[:start]...)
	next = append(next, text...)
	next = append(next, line.text[end:]...)
	return viLine{next, start + len(text)}
}

func normalPoint(point, length int) int {
	return max(0, min(point, length-1))
}

type viCommand struct {
	key, motion, target rune
	count               int
}

type viInsertion struct {
	before, base viLine
	command      viCommand
}

type viChange struct {
	command viCommand
	insert  *viSplice
}

type viSplice struct {
	offset, deleted int
	added           []rune
}

func (v *viKeys) takeCount() int {
	count := max(1, v.count)
	v.count = 0
	return count
}

func (v *viKeys) normalKey(line viLine, key rune) viLine {
	if cmd := v.command; cmd.motion != 0 {
		v.command = viCommand{}
		if !unicode.IsPrint(key) {
			return line
		}
		cmd.target = key
		return v.runCommand(line, cmd)
	}
	if key > '0' && key <= '9' || key == '0' && v.count > 0 {
		v.count = min(viCountLimit, v.count*10+int(key-'0'))
		return line
	}
	explicitCount := v.count > 0
	count := v.takeCount()
	if cmd := v.command; cmd.key != 0 {
		cmd.motion = key
		cmd.count = min(viCountLimit, count*cmd.count)
		v.command = viCommand{}
		if viFindMotion(key) {
			v.command = cmd
			return line
		}
		return v.runCommand(line, cmd)
	}
	switch key {
	case 'd', 'c', 'y':
		v.command = viCommand{key: key, count: count}
	case 'f', 'F', 't', 'T', 'r':
		v.command = viCommand{key: key, motion: key, count: count}
	case 'k', '-':
		return v.moveHistory(line, -1, count)
	case 'j', '+':
		return v.moveHistory(line, 1, count)
	case '/', '?':
		return v.beginSearch(line, searchDirection(key == '/'))
	case 'n', 'N':
		return v.repeatSearch(line, key, count)
	case 'u', viUndoKey:
		for range min(count, len(v.undo)) {
			line = v.undoLine(line)
		}
	case 'U':
		if !slices.Equal(line.text, v.original.text) {
			v.pushUndo(line)
			return v.original.clone()
		}
	case '.':
		change := v.lastChange
		if change.command.key != 0 {
			if explicitCount {
				change.command.count = count
			}
			return v.applyEdit(line, change.command, change.insert)
		}
	default:
		return v.runCommand(line, viCommand{key: key, count: count})
	}
	return line
}

func (v *viKeys) runCommand(line viLine, cmd viCommand) viLine {
	switch cmd.key {
	case 'd', 'c', 'y', 'D', 'C', 'Y', 'i', 'I', 'a', 'A', 's', 'S', 'x', 'X', 'r', 'p', 'P':
		return v.applyEdit(line, cmd, nil)
	default:
		if cmd.motion == 0 {
			cmd.motion = cmd.key
		}
		if motion, ok := v.motion(line, cmd); ok {
			line.point = motion.point
		}
		return line
	}
}

func (v *viKeys) applyEdit(line viLine, cmd viCommand, replay *viSplice) viLine {
	next, insert := v.edit(line, cmd)
	if insert {
		if replay == nil {
			v.insertion = &viInsertion{before: line.clone(), base: next.clone(), command: cmd}
			v.normal = false
			return next
		}
		next = replay.apply(next, insertRepeat(cmd))
		next.point = max(0, next.point-1)
	}
	if !slices.Equal(line.text, next.text) {
		v.pushUndo(line)
		v.lastChange = viChange{command: cmd, insert: replay}
	}
	return next
}

func (v *viKeys) edit(line viLine, cmd viCommand) (viLine, bool) {
	size, at := len(line.text), line.point
	switch cmd.key {
	case 'i':
		return line, true
	case 'a':
		return viLine{line.text, min(at+1, size)}, true
	case 'I':
		return viLine{line.text, firstNonblank(line.text)}, true
	case 'A':
		return viLine{line.text, size}, true
	case 'r':
		if cmd.target == 0 || at+cmd.count > size {
			return line, false
		}
		next := line.replace(at, at+cmd.count, repeatRunes([]rune{cmd.target}, cmd.count))
		next.point--
		return next, false
	case 'p', 'P':
		if len(v.register) == 0 {
			return line, false
		}
		if cmd.key == 'p' {
			at = min(at+1, size)
		}
		next := line.replace(at, at, repeatRunes(v.register, cmd.count))
		next.point--
		return next, false
	}
	start, end, ok := v.editRange(line, cmd)
	if !ok {
		return line, false
	}
	if start < end {
		v.register = slices.Clone(line.text[start:end])
	}
	if cmd.key == 'y' || cmd.key == 'Y' {
		return viLine{line.text, start}, false
	}
	return line.replace(start, end, nil), cmd.key == 'c' || cmd.key == 'C' || cmd.key == 's' || cmd.key == 'S'
}

func (v *viKeys) editRange(line viLine, cmd viCommand) (start, end int, ok bool) {
	at, size := line.point, len(line.text)
	switch cmd.key {
	case 'D', 'C', 'Y':
		return at, size, true
	case 'S':
		return 0, size, true
	case 's', 'x':
		return at, min(size, at+cmd.count), true
	case 'X':
		return max(0, at-cmd.count), at, true
	}
	if cmd.motion == cmd.key {
		return 0, size, true
	}
	// Like Bash vi, cw stops at the end of the word instead of consuming
	// the whitespace before the next one.
	if cmd.key == 'c' && (cmd.motion == 'w' || cmd.motion == 'W') &&
		at < size && wordClass(line.text[at], cmd.motion == 'W') != 0 {
		big := cmd.motion == 'W'
		if cmd.motion == 'W' {
			cmd.motion = 'E'
		} else {
			cmd.motion = 'e'
		}
		if at+1 == size || wordClass(line.text[at], big) != wordClass(line.text[at+1], big) {
			if cmd.count == 1 {
				return at, at + 1, true
			}
			cmd.count--
		}
	}
	motion, ok := v.motion(line, cmd)
	if !ok {
		return 0, 0, false
	}
	if motion.point < at {
		return motion.point, at, true
	}
	end = motion.point
	if motion.inclusive {
		end = min(end+1, size)
	}
	return at, end, true
}

func (v *viKeys) escape(line viLine) viLine {
	v.command, v.count = viCommand{}, 0
	if !v.normal {
		line = v.finishInsert(line)
		line.point = max(0, line.point-1)
		v.normal = true
		if !v.hasOriginal {
			v.original, v.hasOriginal = line.clone(), true
		}
	}
	return line
}

func (v *viKeys) finishInsert(line viLine) viLine {
	insert := v.insertion
	v.insertion = nil
	if insert == nil {
		return line
	}
	splice := insertionSplice(insert.base, line)
	if count := insertRepeat(insert.command); count > 1 {
		line = splice.apply(insert.base, count)
	}
	if !slices.Equal(insert.before.text, line.text) {
		v.pushUndo(insert.before)
		v.lastChange = viChange{command: insert.command, insert: &splice}
	}
	return line
}

func insertRepeat(cmd viCommand) int {
	switch cmd.key {
	case 'i', 'I', 'a', 'A':
		return cmd.count
	}
	return 1
}

func insertionSplice(base, after viLine) viSplice {
	start := 0
	for start < min(base.point, len(after.text)) && base.text[start] == after.text[start] {
		start++
	}
	end, afterEnd := len(base.text), len(after.text)
	for end > start && afterEnd > start && base.text[end-1] == after.text[afterEnd-1] {
		end--
		afterEnd--
	}
	return viSplice{start - base.point, end - start, slices.Clone(after.text[start:afterEnd])}
}

func (edit viSplice) apply(line viLine, count int) viLine {
	start := max(0, min(len(line.text), line.point+edit.offset))
	end := min(len(line.text), start+edit.deleted)
	return line.replace(start, end, repeatRunes(edit.added, count))
}

func repeatRunes(text []rune, count int) []rune {
	if len(text) == 0 || count == 1 {
		return text
	}
	count = min(count, max(1, (1<<20)/len(text)))
	out := make([]rune, 0, count*len(text))
	for range count {
		out = append(out, text...)
	}
	return out
}

func (v *viKeys) pushUndo(line viLine) {
	const limit = 100
	if len(v.undo) == limit {
		copy(v.undo, v.undo[1:])
		v.undo = v.undo[:limit-1]
	}
	v.undo = append(v.undo, line.clone())
}

func (v *viKeys) undoLine(line viLine) viLine {
	if len(v.undo) == 0 {
		return line
	}
	at := len(v.undo) - 1
	prev := v.undo[at]
	v.undo[at] = viLine{}
	v.undo = v.undo[:at]
	return prev
}
