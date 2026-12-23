// Package shellio handles terminal editing, history, and tables for the two consoles.
package shellio

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/chzyer/readline"
	"golang.org/x/term"
)

var ErrInterrupt = readline.ErrInterrupt

type Completer func([]rune, int) ([][]rune, int)

func (complete Completer) Do(line []rune, cursor int) ([][]rune, int) {
	return complete(line, cursor)
}

func ViMode(mode, editor string) (bool, error) {
	switch mode {
	case "vi":
		return true, nil
	case "emacs":
		return false, nil
	case "auto":
		editor = strings.TrimSpace(editor)
		if len(editor) > 0 && (editor[0] == '"' || editor[0] == '\'') {
			editor, _, _ = strings.Cut(editor[1:], editor[:1])
		} else if end := strings.IndexFunc(editor, unicode.IsSpace); end >= 0 {
			editor = editor[:end]
		}
		name := strings.TrimSuffix(strings.ToLower(filepath.Base(editor)), ".exe")
		switch name {
		case "vi", "vim", "nvim", "gvim", "mvim", "view", "vimdiff", "gvimdiff",
			"vim.basic", "vim.tiny", "vim.nox":
			return true, nil
		}
		return false, nil
	default:
		return false, fmt.Errorf("invalid editing mode %q; use auto, emacs, or vi", mode)
	}
}

type Editor struct {
	line           *readline.Instance
	vi             *viKeys
	cancelInput    func()
	out            io.Writer
	errOut         io.Writer
	name           string
	historyPath    string
	pending        []string
	hasHistory     bool
	separatePrompt bool
}

func IsTerminal(stream any) bool {
	file, ok := stream.(*os.File)
	return ok && term.IsTerminal(int(file.Fd()))
}

func Open(in io.Reader, out, errOut io.Writer, name string, vi bool, complete Completer) (*Editor, error) {
	if !IsTerminal(in) || !IsTerminal(out) {
		return nil, nil
	}
	stdin, stdout := in.(*os.File), out.(*os.File)
	fd := int(stdin.Fd())
	var keys io.Reader = terminalInput{stdin}
	if vi {
		keys = &viTerminalInput{terminalInput: terminalInput{stdin}, ready: func() bool { return terminalKeyReady(fd) }}
	}
	input := readline.NewCancelableStdin(keys)
	var raw *readline.State
	line, viKeys, err := newReadline(&readline.Config{
		Stdin:                  input,
		Stdout:                 stdout,
		Stderr:                 errOut,
		VimMode:                vi,
		HistoryLimit:           shellHistoryLimit,
		DisableAutoSaveHistory: true,
		ForceUseInteractive:    true,
		AutoComplete:           complete,
		FuncGetWidth: func() int {
			width, _, err := term.GetSize(int(stdout.Fd()))
			if err != nil {
				return 80
			}
			return max(20, width)
		},
		FuncMakeRaw: func() error {
			state, err := readline.MakeRaw(fd)
			raw = state
			return err
		},
		FuncExitRaw: func() error {
			if raw == nil {
				return nil
			}
			state := raw
			raw = nil
			return readline.Restore(fd, state)
		},
	})
	if err != nil {
		input.Close()
		return nil, fmt.Errorf("initialize console editor: %w", err)
	}
	editor := &Editor{line: line, vi: viKeys, cancelInput: func() { input.Close() }, out: stdout, errOut: errOut, name: name}
	if err := editor.restoreHistory(); err != nil {
		fmt.Fprintf(errOut, "%s: could not load command history: %v\n", name, err)
	}
	return editor, nil
}

func newReadline(config *readline.Config) (*readline.Instance, *viKeys, error) {
	if !config.VimMode {
		line, err := readline.NewEx(config)
		return line, nil, err
	}
	keys := &viKeys{}
	config.FuncFilterInputRune = keys.filter
	config.Listener = readline.FuncListener(keys.change)
	line, err := readline.NewEx(config)
	if err == nil {
		keys.operation = line.Operation
	}
	return line, keys, err
}

func (e *Editor) ReadLine(ctx context.Context, prompt string) (string, error) {
	return e.ReadLineFiltered(ctx, prompt, nil)
}

// ReadLineFiltered excludes rejected lines from both interactive and persisted history.
func (e *Editor) ReadLineFiltered(ctx context.Context, prompt string, remember func(string) bool) (string, error) {
	if e.separatePrompt {
		fmt.Fprintln(e.out)
	}
	stop := context.AfterFunc(ctx, e.cancelInput)
	defer stop()
	if e.vi != nil {
		e.vi.startLine(prompt)
	}
	e.line.SetPrompt(prompt)
	line, err := e.line.Readline()
	if err == nil && e.vi == nil && e.hasHistory {
		// Manual history mode leaves the cursor on the recalled entry
		// after Enter. Reset it without recording the submitted text.
		_ = e.line.SaveHistory("")
	}
	if err == nil && line != "" && line[0] != ' ' && (remember == nil || remember(line)) {
		e.record(line)
	} else if e.vi != nil && (err == ErrInterrupt || line != "") {
		e.vi.register = nil
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	e.separatePrompt = err == nil && strings.TrimSpace(line) != ""
	return line, err
}

func (e *Editor) record(line string) {
	_ = e.remember(line)
	if e.historyPath != "" {
		e.pending = appendShellHistory(e.pending, line)
	}
}

func (e *Editor) remember(line string) error {
	if e.vi != nil {
		e.vi.history = appendShellHistory(e.vi.history, line)
		return nil
	}
	if err := e.line.SaveHistory(line); err != nil {
		return err
	}
	e.hasHistory = true
	return nil
}

func (e *Editor) Close() {
	e.cancelInput()
	e.line.Close()
	if len(e.pending) > 0 {
		if err := saveShellHistory(e.historyPath, e.pending); err != nil {
			fmt.Fprintf(e.errOut, "%s: could not save command history: %v\n", e.name, err)
		}
	}
}

func (e *Editor) restoreHistory() error {
	path, err := shellHistoryPath(e.name)
	if err != nil {
		return err
	}
	lines, err := loadShellHistory(path)
	if err != nil {
		return err
	}
	for _, line := range lines {
		if strings.TrimSpace(line) != "" {
			if err := e.remember(line); err != nil {
				return err
			}
		}
	}
	e.historyPath = path
	return nil
}

// Limit reads so the editor and credential prompt cannot consume one
// another's input when they take turns reading the same terminal.
type terminalInput struct{ io.Reader }

func (input terminalInput) Read(buffer []byte) (int, error) {
	return input.Reader.Read(buffer[:min(1, len(buffer))])
}

// InterruptibleInput unblocks the caller's read on cancellation without
// taking ownership of the underlying stream.
func InterruptibleInput(ctx context.Context, reader io.Reader) (io.Reader, func()) {
	input := readline.NewCancelableStdin(reader)
	stop := context.AfterFunc(ctx, func() { input.Close() })
	return input, func() {
		stop()
		input.Close()
	}
}

func ReadPrompt(ctx context.Context, in *os.File, out io.Writer, prompt string, secret bool) (string, error) {
	fd := int(in.Fd())
	state, err := term.MakeRaw(fd)
	if err != nil {
		return "", fmt.Errorf("set terminal input mode: %w", err)
	}
	input, closeInput := InterruptibleInput(ctx, terminalInput{in})
	defer closeInput()
	terminal := term.NewTerminal(struct {
		io.Reader
		io.Writer
	}{input, out}, prompt)
	var line string
	if secret {
		line, err = terminal.ReadPassword(prompt)
	} else {
		line, err = terminal.ReadLine()
	}
	if restoreErr := term.Restore(fd, state); restoreErr != nil {
		return "", fmt.Errorf("restore terminal mode: %w", restoreErr)
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	return line, err
}
