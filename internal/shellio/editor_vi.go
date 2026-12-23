package shellio

import "github.com/chzyer/readline"

const viUndoKey = 31 // Ctrl-_

// viKeys owns command-mode editing. Readline still handles Insert mode,
// completion, terminal input and redisplay.
type viKeys struct {
	operation *readline.Operation
	normal    bool
	pending   rune
	prompt    string
	history   []string
	historyAt int
	draft     viLine
	search    *viSearch
	lastQuery viQuery

	count       int
	command     viCommand
	lastFind    viCommand
	original    viLine
	hasOriginal bool
	undo        []viLine
	register    []rune
	insertion   *viInsertion
	lastChange  viChange
}

func (v *viKeys) startLine(prompt string) {
	*v = viKeys{
		operation: v.operation,
		prompt:    prompt,
		history:   v.history,
		historyAt: len(v.history),
		lastQuery: v.lastQuery,
		register:  v.register,
		insertion: &viInsertion{command: viCommand{key: 'i', count: 1}},
	}
}

func (v *viKeys) filter(key rune) (rune, bool) {
	if v.operation.IsInCompleteSelectMode() {
		switch key {
		case readline.CharPrev, readline.CharNext, readline.CharEnter, readline.CharInterrupt:
			return key, true
		case readline.CharEsc:
			v.operation.ExitCompleteMode(true)
		}
	}
	if v.search != nil {
		switch key {
		case 0, readline.CharEnter, readline.CharCtrlJ, readline.CharInterrupt, readline.CharDelete:
			return v.finishSearchInput(key)
		}
	}
	switch key {
	case readline.CharDelete:
		v.command, v.count = viCommand{}, 0
		return key, true
	case 0, readline.CharEnter, readline.CharCtrlJ, readline.CharInterrupt:
		return key, true
	case readline.CharEsc, readline.CharPrev, readline.CharNext, readline.CharBckSearch, readline.CharFwdSearch, viUndoKey:
	default:
		if !v.normal && v.search == nil {
			return key, true
		}
	}
	// A benign editor event gives the listener the actual line and cursor
	// without inserting the command key or having Readline consume a motion.
	v.pending = key
	return readline.CharBell, true
}

func (v *viKeys) change(text []rune, position int, event rune) ([]rune, int, bool) {
	// Readline also invokes the listener on the caller goroutine before a
	// read and after publishing a submitted line. Those events carry no edit.
	switch event {
	case 0, readline.CharEnter, readline.CharCtrlJ, readline.CharInterrupt, readline.CharDelete:
		return nil, 0, false
	}
	if event != readline.CharBell || v.pending == 0 {
		return nil, 0, false
	}
	key := v.pending
	v.pending = 0
	line := viLine{text, position}
	var next viLine
	switch {
	case v.search != nil:
		next = v.searchKey(line, key)
	case key == readline.CharEsc:
		next = v.escape(line)
	case key == readline.CharPrev || key == readline.CharNext:
		direction := -1
		if key == readline.CharNext {
			direction = 1
		}
		next = v.moveHistory(line, direction, v.takeCount())
	case key == readline.CharBckSearch || key == readline.CharFwdSearch:
		next = v.beginSearch(line, searchDirection(key == readline.CharBckSearch))
	case !v.normal && key == viUndoKey:
		line = v.finishInsert(line)
		next = v.undoLine(line)
		v.insertion = &viInsertion{before: next.clone(), base: next.clone(), command: viCommand{key: 'i', count: 1}}
	default:
		line.point = normalPoint(position, len(text))
		next = v.normalKey(line, key)
	}
	if v.normal {
		next.point = normalPoint(next.point, len(next.text))
	}
	return next.text, next.point, true
}

// Readline splits escape sequences into individual keystrokes in vi mode.
// Translate cursor keys before they reach the vi keymap. Keep the same
// one-byte reads as terminalInput so a following credential prompt can use stdin.
type viTerminalInput struct {
	terminalInput
	ready   func() bool
	pending [2]byte
	count   int
}

func (v *viTerminalInput) Read(buffer []byte) (int, error) {
	if len(buffer) == 0 {
		return 0, nil
	}
	var n int
	var err error
	if v.count > 0 {
		buffer[0] = v.pending[0]
		v.count = copy(v.pending[:], v.pending[1:v.count])
		n = 1
	} else {
		n, err = v.terminalInput.Read(buffer)
	}
	if n != 1 || err != nil || buffer[0] != readline.CharEsc || !v.ready() {
		return n, err
	}
	v.count, _ = v.terminalInput.Read(v.pending[:1])
	if v.count == 0 || (v.pending[0] != '[' && v.pending[0] != 'O') || !v.ready() {
		return n, nil
	}
	suffix, _ := v.terminalInput.Read(v.pending[1:])
	v.count += suffix
	if suffix != 0 {
		switch v.pending[1] {
		case 'A':
			buffer[0], v.count = readline.CharPrev, 0
		case 'B':
			buffer[0], v.count = readline.CharNext, 0
		case 'C':
			buffer[0], v.count = readline.CharForward, 0
		case 'D':
			buffer[0], v.count = readline.CharBackward, 0
		case 'F':
			buffer[0], v.count = readline.CharLineEnd, 0
		case 'H':
			buffer[0], v.count = readline.CharLineStart, 0
		}
	}
	return n, nil
}
