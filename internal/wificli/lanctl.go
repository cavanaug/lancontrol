package wificli

import (
	"context"
	"io"
	"os"

	"github.com/cavanaug/lancontrol/internal/shellio"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

// LanConsole is the connected wireless command surface embedded by lanctl.
// Like the standalone console, it is driven serially by its owning shell.
type LanConsole struct {
	state         console
	promptContext context.Context
}

// NewLanConsole binds an already opened backend and takes ownership on
// success, with the same credential safeguards as the wireless console.
func NewLanConsole(ctx context.Context, backend wireless.Backend, target Target, in *os.File, out, stderr io.Writer, editor *shellio.Editor) (*LanConsole, error) {
	lan := &LanConsole{state: console{out: out, stderr: stderr, verifiedOnly: target.VerifiedOnly, lanctl: true}}
	if in != nil {
		lan.state.bindPlaintextConfirmation(in, out)
	}
	if lan.state.interactive && editor != nil {
		lan.state.readKey = func() (string, error) {
			if lan.promptContext == nil {
				return "", invalid("a passphrase requires an active console command")
			}
			return shellio.ReadPrompt(lan.promptContext, in, out, "WLAN passphrase: ", true)
		}
	}
	if err := lan.state.bindBackend(ctx, backend, target); err != nil {
		return nil, err
	}
	return lan, nil
}

func (s *LanConsole) Execute(ctx context.Context, words []string) error {
	if len(words) == 0 {
		return nil
	}
	if words[0] == "connect" || (len(words) == 1 && words[0] == "disconnect") {
		return invalid("connection commands belong to the lanctl shell")
	}
	s.promptContext = ctx
	defer func() { s.promptContext = nil }()
	return s.state.execute(ctx, words)
}

func (s *LanConsole) Commands() []string { return s.state.commands() }

func (s *LanConsole) ReportsOperatingMode() bool { return s.state.mode.name != "" }

func (s *LanConsole) ShowLanCapabilities(ctx context.Context, all bool, label func(string) string) error {
	if all && !s.ReportsOperatingMode() {
		return s.Execute(ctx, []string{"show", "capabilities", "all"})
	}
	return s.state.showCapabilities(label)
}

// RestrictedModeError supplies the wireless mode diagnostic for composed
// commands that lanctl handles before dispatch to the wireless console.
func (s *LanConsole) RestrictedModeError() error {
	if s.state.mode.restriction != "" {
		return s.state.mode.unsupported()
	}
	return nil
}

func (s *LanConsole) Prompt() string    { return s.state.prompt() }
func (s *LanConsole) Pending() bool     { return s.state.draft != nil }
func (s *LanConsole) Configuring() bool { return s.state.configuring }
func (s *LanConsole) Close()            { s.state.disconnect() }

// Backend exposes current typed services for composed operations.
func (s *LanConsole) Backend() wireless.Backend { return s.state.backend }

func LanHistoryAllowed(line string) bool { return rememberWiFiCommand(line) }
