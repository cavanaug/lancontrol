package shellio

import (
	"bytes"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/chzyer/readline"
)

func TestEditorSeparatesTheNextPromptAfterACommand(t *testing.T) {
	var out bytes.Buffer
	in := readline.NewCancelableStdin(strings.NewReader(" show status\r  \rnext\r"))
	line, err := readline.NewEx(&readline.Config{
		Stdin:                  in,
		Stdout:                 &out,
		Stderr:                 io.Discard,
		ForceUseInteractive:    true,
		DisableAutoSaveHistory: true,
		FuncGetWidth:           func() int { return 80 },
		FuncMakeRaw:            func() error { return nil },
		FuncExitRaw:            func() error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	editor := &Editor{line: line, cancelInput: func() { in.Close() }, out: &out}
	t.Cleanup(editor.Close)

	for _, want := range []struct {
		command string
		prefix  string
	}{
		{" show status", ""},
		{"  ", "command output\n\n"},
		{"next", ""},
	} {
		got, err := editor.ReadLine(t.Context(), "test# ")
		if err != nil || got != want.command {
			t.Fatalf("ReadLine() = %q, %v; want %q", got, err, want.command)
		}
		promptStart := strings.Index(out.String(), "test# ")
		if promptStart < 0 {
			t.Fatalf("missing prompt before %q in %q", want.command, &out)
		}
		before, _, _ := strings.Cut(out.String()[:promptStart], "\x1b")
		if before != want.prefix {
			t.Errorf("output before prompt for %q = %q; want %q", want.command, before, want.prefix)
		}
		out.Reset()
		if want.command == " show status" {
			out.WriteString("command output\n")
		}
	}
}

func TestHistoryRecordsSubmittedLinesUnlessPrefixedBySpace(t *testing.T) {
	// Recall the older command, replace it with a spaced command, then
	// check that history starts at the latest recorded command.
	const input = "help\rinvalid\rexit \"\r\x1b[A\x1b[A\x05\x15 private\r\x1b[A\r"
	in := readline.NewCancelableStdin(strings.NewReader(input))
	line, err := readline.NewEx(&readline.Config{
		Stdin:                  in,
		Stdout:                 io.Discard,
		Stderr:                 io.Discard,
		ForceUseInteractive:    true,
		DisableAutoSaveHistory: true,
		HistoryLimit:           shellHistoryLimit,
		FuncMakeRaw:            func() error { return nil },
		FuncExitRaw:            func() error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "history.json")
	editor := &Editor{line: line, cancelInput: func() { in.Close() }, out: io.Discard, historyPath: path}
	t.Cleanup(func() {
		editor.Close()
		got, err := loadShellHistory(path)
		want := []string{"help", "invalid", `exit "`, `exit "`}
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("saved history = %q, %v; want %q", got, err, want)
		}
	})
	for _, want := range []string{"help", "invalid", `exit "`, " private", `exit "`} {
		got, err := editor.ReadLine(t.Context(), "test# ")
		if err != nil || got != want {
			t.Fatalf("ReadLine() = %q, %v; want %q", got, err, want)
		}
	}
}

func TestViHistoryNavigation(t *testing.T) {
	for _, tc := range []struct {
		name string
		keys string
		want string
	}{
		{"insert arrows", "\x1b[A\x1b[A\x1b[B!\r", "newer界!"},
		{"insert control keys", "\x10\x10\x0e!\r", "newer界!"},
		{"normal arrows", "\x1b\x1b[A\x1b[A\x1b[Bx\r", "newer"},
		{"normal application arrows", "\x1b\x1bOA\x1bOA\x1bOBx\r", "newer"},
		{"normal control keys", "\x1b\x10\x10\x0ex\r", "newer"},
		{"normal vi keys", "\x1bkkjx\r", "newer"},
		{"normal restore empty draft", "\x1bkjix\r", "x"},
		{"normal append to recalled line", "\x1bka!\r", "newer界!"},
		{"insert after normal recall", "\x1bka\x1b[A!\r", "older界!"},
		{"normal slash recalls an older match without submitting it", "\x1b/ol\rA!\r", "older界!"},
		{"normal question mark recalls a newer match", "\x1bkk?new\rA!\r", "newer界!"},
		{"escape cancels search and restores draft", "draft\x1b/ol\x1bA!\r", "draft!"},
		{"escape from insert search returns to normal search keys", "\x12new\x1b/ol\rA!\r", "older界!"},
		{"insert mode keeps slash and question mark literal", "/?\r", "/?"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := strings.NewReader("older界\rnewer界\r" + tc.keys)
			in := readline.NewCancelableStdin(&viTerminalInput{
				terminalInput: terminalInput{input}, ready: func() bool { return input.Len() > 0 },
			})
			line, err := newReadline(&readline.Config{
				Stdin:                  in,
				Stdout:                 io.Discard,
				Stderr:                 io.Discard,
				VimMode:                true,
				ForceUseInteractive:    true,
				DisableAutoSaveHistory: true,
				FuncGetWidth:           func() int { return 80 },
				FuncMakeRaw:            func() error { return nil },
				FuncExitRaw:            func() error { return nil },
			})
			if err != nil {
				t.Fatal(err)
			}
			editor := &Editor{line: line, cancelInput: func() { in.Close() }, out: io.Discard}
			t.Cleanup(editor.Close)
			for _, want := range []string{"older界", "newer界", tc.want} {
				got, err := editor.ReadLine(t.Context(), "test# ")
				if err != nil || got != want {
					t.Fatalf("ReadLine() = %q, %v; want %q", got, err, want)
				}
			}
		})
	}
}

func TestViTerminalInputLeavesPromptInputUnread(t *testing.T) {
	const command = "connect lab\x1b\r"
	input := strings.NewReader(command + "prompt response")
	keys := viTerminalInput{terminalInput: terminalInput{input}, ready: func() bool { return input.Len() > 0 }}
	line := make([]byte, len(command))
	if _, err := io.ReadFull(&keys, line); err != nil || string(line) != command {
		t.Fatalf("command input = %q, %v", line, err)
	}
	if rest, err := io.ReadAll(input); err != nil || string(rest) != "prompt response" {
		t.Fatalf("remaining input = %q, %v", rest, err)
	}
}
