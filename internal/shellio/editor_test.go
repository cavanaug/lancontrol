package shellio

import (
	"bytes"
	"errors"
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
		{"n repeats the previous search", "\x1b/er\rnA!\r", "older界!"},
		{"N reverses the previous search", "\x1b/er\rnNA!\r", "newer界!"},
		{"empty slash repeats the accepted pattern", "\x1b/er\r/\rA!\r", "older界!"},
		{"escape cancels search and restores draft", "draft\x1b/ol\x1bA!\r", "draft!"},
		{"escape from insert search returns to normal search keys", "\x12new\x1b/ol\rA!\r", "older界!"},
		{"insert mode keeps slash and question mark literal", "/?\r", "/?"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			editor := testViEditor(t, "older界\rnewer界\r"+tc.keys)
			for _, want := range []string{"older界", "newer界", tc.want} {
				got, err := editor.ReadLine(t.Context(), "test# ")
				if err != nil || got != want {
					t.Fatalf("ReadLine() = %q, %v; want %q", got, err, want)
				}
			}
		})
	}
}

func TestViEditingKeys(t *testing.T) {
	for _, tc := range []struct {
		name, keys, want string
		wantErr          error
	}{
		{name: "D deletes the suffix and stays in Normal mode", keys: "ab界suffix\x1b0llDx\r", want: "a"},
		{name: "D in Insert mode remains literal", keys: "D\r", want: "D"},
		{name: "Ctrl-D exits from empty Insert mode", keys: "\x04unsubmitted\r", wantErr: io.EOF},
		{name: "Ctrl-D exits from empty Normal mode", keys: "\x1b\x04iunsubmitted\r", wantErr: io.EOF},
		{name: "Ctrl-D forward deletes in Insert mode", keys: "abc\x02\x04\r", want: "ab"},
		{name: "Ctrl-D forward deletes and stays in Normal mode", keys: "abc\x1b0\x04x\r", want: "c"},
		{name: "u undoes the last edit", keys: "one two\x1b0wDu\r", want: "one two"},
		{name: "U restores the editable line", keys: "abc\x1b0xxU\r", want: "abc"},
		{name: "C changes through the end", keys: "one two\x1b0wCthree\x1b\r", want: "one three"},
		{name: "X deletes backwards", keys: "abc\x1b$X\r", want: "ac"},
		{name: "d dollar deletes through the end", keys: "ab界\x1b0ld$\r", want: "a"},
		{name: "db deletes back to the previous word", keys: "one two\x1b0wdb\r", want: "two"},
		{name: "yw and P put a word before the cursor", keys: "one two\x1b0ywwP\r", want: "one one two"},
		{name: "yy and p put a line after the cursor", keys: "ab\x1b0yyp\r", want: "aabb"},
		{name: "Y copies through the end", keys: "abcd\x1b0lY0P\r", want: "bcdabcd"},
		{name: "semicolon repeats a find", keys: "a:b:c\x1b0f:;x\r", want: "a:bc"},
		{name: "comma reverses a find", keys: "a:b:c\x1b0f:;,x\r", want: "ab:c"},
		{name: "counted delete and dot repeat", keys: "one two three four five\x1b02dw.\r", want: "five"},
		{name: "counts combine on both sides of an operator", keys: "a b c d e f g\x1b02d3w\r", want: "g"},
		{name: "dot repeats a change with its inserted text", keys: "one two three\x1b0cwred\x1bw.\r", want: "red red three"},
		{name: "counted change includes the word under the cursor", keys: "a b c\x1b0c2wX\x1b\r", want: "X c"},
		{name: "dot repeats an insertion", keys: "abc\x1b0iX\x1bl.\r", want: "XXabc"},
		{name: "a count on dot overrides the previous count", keys: "abcdef\x1b02x3.\r", want: "f"},
		{name: "uppercase word motion skips punctuation within a group", keys: "a-b c\x1b0WD\r", want: "a-b "},
		{name: "lowercase word motion stops at a punctuation group", keys: "a-b c\x1b0wD\r", want: "a"},
		{name: "caret moves to first nonblank", keys: "  abc\x1b^D\r", want: "  "},
		{name: "Left arrow stays a motion in Normal mode", keys: "abcd\x1b\x1b[DD\r", want: "ab"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			editor := testViEditor(t, tc.keys)
			got, err := editor.ReadLine(t.Context(), "test# ")
			if got != tc.want || !errors.Is(err, tc.wantErr) {
				t.Fatalf("ReadLine() = %q, %v; want %q, %v", got, err, tc.want, tc.wantErr)
			}
		})
	}
}

func TestViHistoryOmitsFilteredCommands(t *testing.T) {
	editor := testViEditor(t, "remembered\rfiltered\r\x1bk\r")
	for _, want := range []string{"remembered", "filtered", "remembered"} {
		line, err := editor.ReadLineFiltered(t.Context(), "test# ", func(command string) bool {
			return command != "filtered"
		})
		if err != nil || line != want {
			t.Fatalf("ReadLineFiltered() = %q, %v; want %q", line, err, want)
		}
	}
}

func testViEditor(t *testing.T, keys string) *Editor {
	t.Helper()
	input := strings.NewReader(keys)
	in := readline.NewCancelableStdin(&viTerminalInput{
		terminalInput: terminalInput{input}, ready: func() bool { return input.Len() > 0 },
	})
	line, vi, err := newReadline(&readline.Config{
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
	editor := &Editor{line: line, vi: vi, cancelInput: func() { in.Close() }, out: io.Discard}
	t.Cleanup(editor.Close)
	return editor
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
