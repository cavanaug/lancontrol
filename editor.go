package main

import (
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/chzyer/readline"
	"golang.org/x/term"

	"github.com/cavanaug/switchctl/internal/webmgmt"
)

func promptHost(target string) string {
	var origin *url.URL
	if strings.Contains(target, "://") {
		origin, _ = url.Parse(target)
	} else {
		origin, _ = webmgmt.Origin(target, true)
	}
	if origin == nil {
		return ""
	}
	return origin.Host
}

func (c *console) prompt() string {
	if c.device == nil {
		return "switchctl# "
	}
	identity := c.device.Identity()
	label := identity.Model
	if identity.Brand == "OpenWrt" {
		label = "openwrt"
	}
	if c.promptHost != "" {
		label += ":"
		if c.promptUser != "" {
			label += c.promptUser + "@"
		}
		label += c.promptHost
	}
	if c.configuring {
		mode := c.configMode
		if c.configSession != "" {
			name := []rune(c.configSession)
			if len(name) > 6 {
				name = name[:6]
			}
			mode = "config-s-" + string(name) + strings.TrimPrefix(mode, "config")
		}
		if mode == "" {
			mode = "config"
		}
		label += "(" + mode + ")"
	}
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, label) + "# "
}

func shellViMode(mode, editor string) (bool, error) {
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

func (c *console) startEditor(vi bool, errOut io.Writer) (cleanup func(), err error) {
	out, ok := c.out.(*os.File)
	fd := int(c.stdin.Fd())
	if !ok || !term.IsTerminal(fd) || !term.IsTerminal(int(out.Fd())) {
		return nil, nil
	}

	input := readline.NewCancelableStdin(terminalInput{c.stdin})
	var raw *readline.State
	c.editor, err = readline.NewEx(&readline.Config{
		Stdin:                  input,
		Stdout:                 out,
		Stderr:                 errOut,
		VimMode:                vi,
		HistoryLimit:           shellHistoryLimit,
		DisableAutoSaveHistory: true,
		ForceUseInteractive:    true,
		AutoComplete:           consoleCompleter(c.complete),
		FuncGetWidth: func() int {
			width, _, err := term.GetSize(int(out.Fd()))
			if err != nil {
				return 80
			}
			// The completion menu needs room for at least one command word.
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
	if err := c.restoreHistory(); err != nil {
		fmt.Fprintf(errOut, "switchctl: could not load command history: %v\n", err)
	}
	return func() {
		input.Close()
		c.editor.Close()
		if len(c.historyPending) > 0 {
			if err := saveShellHistory(c.historyPath, c.historyPending); err != nil {
				fmt.Fprintf(errOut, "switchctl: could not save command history: %v\n", err)
			}
		}
	}, nil
}

func (c *console) restoreHistory() error {
	path, err := shellHistoryPath()
	if err != nil {
		return err
	}
	lines, err := loadShellHistory(path)
	if err != nil {
		return err
	}
	for _, line := range lines {
		if strings.TrimSpace(line) != "" {
			if err := c.editor.SaveHistory(line); err != nil {
				return err
			}
		}
	}
	c.historyPath = path
	return nil
}

func (c *console) recordHistory(line string) {
	c.editor.SaveHistory(line)
	if c.historyPath != "" {
		c.historyPending = appendShellHistory(c.historyPending, line)
	}
}

func (c *console) readLine(prompt string) (string, error) {
	if c.editor != nil {
		c.editor.SetPrompt(prompt)
		return c.editor.Readline()
	}
	if prompt != "" {
		fmt.Fprint(c.out, prompt)
	}
	if c.in.Scan() {
		return c.in.Text(), nil
	}
	if err := c.in.Err(); err != nil {
		return "", err
	}
	return "", io.EOF
}

// The command editor and credential prompts take turns reading the same TTY.
// Limit reads so neither editor buffers input meant for the next prompt.
type terminalInput struct{ io.Reader }

func (input terminalInput) Read(buffer []byte) (int, error) {
	return input.Reader.Read(buffer[:min(1, len(buffer))])
}

func (c *console) readTerminalPrompt(prompt string, secret bool) (string, error) {
	fd := int(c.stdin.Fd())
	state, err := term.MakeRaw(fd)
	if err != nil {
		return "", fmt.Errorf("set terminal input mode: %w", err)
	}
	// Use a fresh reader and editor state for credentials, including the
	// password's masked buffer, rather than reconfiguring readline in place.
	terminal := term.NewTerminal(struct {
		io.Reader
		io.Writer
	}{terminalInput{c.stdin}, c.out}, prompt)
	var line string
	if secret {
		line, err = terminal.ReadPassword(prompt)
	} else {
		line, err = terminal.ReadLine()
	}
	if restoreErr := term.Restore(fd, state); restoreErr != nil {
		return "", fmt.Errorf("restore terminal mode: %w", restoreErr)
	}
	return line, err
}
