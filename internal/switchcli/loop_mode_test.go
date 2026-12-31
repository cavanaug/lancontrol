package switchcli

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestLoopProtectionModeIsExplicit(t *testing.T) {
	for _, tc := range []struct {
		command, want string
	}{
		{"loop-protection mode detection", `{"mode":"detection"}`},
		{"loop-protection mode prevention", `{"mode":"prevention"}`},
		{"loop-protection mode disabled", `{"mode":"disabled"}`},
		{"no loop-protection enable", `{"enabled":false}`},
	} {
		request, handled, err := parseTopologyCommand("", strings.Fields(tc.command))
		if err != nil || !handled || request.LoopDetection == nil {
			t.Fatalf("%s: handled=%v, err=%v", tc.command, handled, err)
		}
		body, err := json.Marshal(request.LoopDetection)
		if err != nil || string(body) != tc.want {
			t.Errorf("%s encoded as %q, want %s (%v)", tc.command, body, tc.want, err)
		}
	}
	for _, command := range []string{"loop-protection mode stp", "no loop-protection mode detection"} {
		if _, _, err := parseTopologyCommand("", strings.Fields(command)); err == nil {
			t.Errorf("accepted %q", command)
		}
	}
}

type loopModeWriterFixture struct {
	intents []switches.LoopDetectionIntent
}

func (f *loopModeWriterFixture) MutateLoopDetection(_ context.Context, intent switches.LoopDetectionIntent, _ bool) (switches.Result, error) {
	f.intents = append(f.intents, intent)
	return switches.Result{}, nil
}

func TestLoopModeDoesNotFallThroughToBooleanWriter(t *testing.T) {
	request, err := decodeTestIntent("PATCH", "/loop-detection", `{"mode":"prevention"}`)
	if err != nil {
		t.Fatal(err)
	}
	writer := &loopModeWriterFixture{}
	conn := switches.Connection{Services: switches.Services{LoopConfigWrite: writer}}
	if _, err := conn.Mutate(t.Context(), request, true); !errors.Is(err, switches.ErrUnsupported) {
		t.Fatalf("Boolean writer returned %v", err)
	}
	if len(writer.intents) != 0 {
		t.Fatal("explicit prevention reached a Boolean-only writer")
	}
	conn.LoopModeWrite = true
	if _, err := conn.Mutate(t.Context(), request, true); err != nil {
		t.Fatal(err)
	}
	if len(writer.intents) != 1 || writer.intents[0].Mode == nil || *writer.intents[0].Mode != switches.LoopDetectionPrevent {
		t.Fatalf("mode writer received %+v", writer.intents)
	}
}
