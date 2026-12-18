package shellio

import (
	"unicode"

	"github.com/chzyer/readline"
)

type viHistoryKeys struct {
	operation *readline.Operation
	normal    bool
}

func (v *viHistoryKeys) filter(key rune) (rune, bool) {
	if v.normal && v.operation.IsSearchMode() {
		return v.searchKey(key)
	}
	if key == readline.CharDelete {
		// Readline's vi handler can swallow Ctrl-D without restarting input.
		return key, false
	}
	if v.operation.IsInCompleteSelectMode() {
		// The completion picker handles these keys before the vi keymap.
		switch key {
		case readline.CharPrev, readline.CharNext, readline.CharEnter, readline.CharInterrupt:
			return key, true
		}
	}
	switch key {
	case '/', '?':
		if v.normal {
			// Let Readline's search handle the query as text instead of
			// interpreting its characters as vi commands.
			v.operation.EnterVimInsertMode()
			if key == '/' {
				return readline.CharBckSearch, true
			}
			return readline.CharFwdSearch, true
		}
	case readline.CharEsc:
		v.normal = true
		if v.operation.IsSearchMode() {
			// Cancel an insert-mode Ctrl-R/Ctrl-S search before going
			// back to the normal keymap.
			return v.searchKey(key)
		}
	case readline.CharPrev:
		if v.normal {
			return 'k', true
		}
	case readline.CharNext:
		if v.normal {
			return 'j', true
		}
	case readline.CharEnter, readline.CharInterrupt, 'i', 'I', 'a', 'A', 's', 'S', 'c':
		v.normal = false
	}
	return key, true
}

func (v *viHistoryKeys) searchKey(key rune) (rune, bool) {
	switch key {
	case readline.CharEnter, readline.CharCtrlJ, readline.CharEsc, readline.CharInterrupt, 0:
		accept := key == readline.CharEnter || key == readline.CharCtrlJ
		v.operation.ExitSearchMode(!accept)
		v.operation.ExitVimInsertMode()
		// Consume Enter so it recalls the match without running the command.
		return key, key == 0
	case readline.CharBackspace, readline.CharCtrlH:
		return key, true
	default:
		return key, unicode.IsPrint(key)
	}
}

func (v *viHistoryKeys) placeCursor(line []rune, position int, key rune) ([]rune, int, bool) {
	if v.normal && len(line) != 0 && position == len(line) &&
		(key == readline.CharPrev || key == readline.CharNext) {
		return line, position - 1, true
	}
	return nil, 0, false
}

// Readline splits arrow sequences into individual keystrokes in vi mode.
// Translate vertical arrows before they reach the vi keymap. Keep the same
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
		}
	}
	return n, nil
}
