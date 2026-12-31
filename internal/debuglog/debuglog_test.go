package debuglog

import (
	"bytes"
	"regexp"
	"strings"
	"testing"
)

func TestDebugOutputUsesSeverityAndLocalTime(t *testing.T) {
	var stderr bytes.Buffer
	ctx, _, finish, err := Start(t.Context(), []string{"--debug", "2", "--debug-output", "stderr"}, "fixture", &stderr)
	if err != nil {
		t.Fatal(err)
	}
	logger := FromContext(ctx)
	logger.Printf(2, "transport success")
	logger.Printf(3, "hidden detail")
	finish(true)

	text := stderr.String()
	for _, want := range []string{
		`(?m)^INFO  [0-9]{2}:[0-9]{2}:[0-9]{2} start program=fixture`,
		`(?m)^DEBUG [0-9]{2}:[0-9]{2}:[0-9]{2} transport success$`,
	} {
		if !regexp.MustCompile(want).MatchString(text) {
			t.Errorf("output doesn't match %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "hidden detail") || strings.ContainsRune(text, '\x1b') {
		t.Fatalf("redirected output includes hidden detail or ANSI color:\n%s", text)
	}
}

func TestTransportDescriptionFits25CharacterColumn(t *testing.T) {
	var stderr bytes.Buffer
	ctx, _, finish, err := Start(t.Context(), []string{"--debug", "2", "--debug-output", "stderr"}, "fixture", &stderr)
	if err != nil {
		t.Fatal(err)
	}
	logger := FromContext(ctx)
	logger.Transportf(2, Debug, "ssh", "command", "Read state", "outcome=ok")
	logger.Transportf(2, Debug, "ssh", "command", "Read active configuration from fixture", "outcome=ok")
	finish(true)

	text := stderr.String()
	for _, want := range []string{
		"Read state" + strings.Repeat(" ", 16) + "outcome=ok",
		"Read active configuration outcome=ok",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in trace:\n%s", want, text)
		}
	}
}
