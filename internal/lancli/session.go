package lancli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

// A session may inspect all its services, but a staged edit is pinned to one
// existing writer until it is committed or aborted. No cross-writer transaction
// is inferred from the fact that both services belong to the same endpoint.
type commandSession struct {
	wired, wifi, active domain
	staging             bool // Waiting for the first edit to identify its writer.
	out                 io.Writer
	configuration       func(context.Context, []string) error
	configCopy          func() (export, restore bool)
	ssh                 shellSSH
}

func (s *commandSession) pending() bool {
	return s.active != nil && s.active.Pending()
}

func (s *commandSession) configuring() bool {
	return s.staging || s.active != nil && s.active.Configuring()
}

func (s *commandSession) close() {
	for _, d := range []domain{s.wired, s.wifi} {
		if d != nil {
			d.Close()
		}
	}
}

func (s *commandSession) prompt() string {
	if s.active != nil {
		return s.active.Prompt()
	}
	for _, d := range []domain{s.wired, s.wifi} {
		if d == nil {
			continue
		}
		p := d.Prompt()
		if s.staging {
			return strings.TrimSuffix(p, "# ") + "(config)# "
		}
		return p
	}
	return "lanctl> "
}

func (s *commandSession) commands() []string {
	var commands []string
	seen := map[string]bool{}
	add := func(cmd string) {
		if !seen[cmd] {
			seen[cmd] = true
			commands = append(commands, cmd)
		}
	}
	for i, d := range []domain{s.wired, s.wifi} {
		if d == nil {
			continue
		}
		for _, cmd := range d.Commands() {
			if strings.HasPrefix(cmd, "copy ") {
				continue
			}
			add(visualName(cmd, i == 1))
			if cmd == "show running-config" && s.configuration != nil {
				for _, selector := range runningConfigSelectors(i == 1) {
					add(selector)
				}
				if ap, ok := d.(interface{ SupportsRunningWLANConfigSecrets() bool }); ok && ap.SupportsRunningWLANConfigSecrets() {
					add("show running-config wlan SSID --key-profile ALIAS")
				}
			}
		}
	}
	if s.staging {
		add("end")
		add("abort")
		if s.canStage(s.wired) {
			add("interface PORT")
			add("vlan ID")
		}
		if s.canStage(s.wifi) {
			add("wlan SSID")
			add("radio BAND")
		}
	}
	if s.configCopy != nil {
		export, restore := s.configCopy()
		if export {
			add("copy running-config client:PATH")
		}
		if restore {
			add("copy client:PATH running-config {--dry-run|--apply}")
		}
	}
	return commands
}

func (*commandSession) canStage(d domain) bool {
	return connectedCommand([]string{"configure", "session"}, d) != nil
}

func (s *commandSession) execute(ctx context.Context, words []string) error {
	if len(words) == 0 {
		return nil
	}
	if s.wired == nil {
		// A sole wireless domain may be identity-only. Diagnose excluded
		// commands before the composed copy, config and visual handlers.
		if d, ok := s.wifi.(interface{ RestrictedModeError() error }); ok {
			if err := d.RestrictedModeError(); err != nil && connectedCommand(words, s.wifi) == nil {
				return err
			}
		}
	}
	verb := strings.ToLower(words[0])
	switch verb {
	case "copy":
		if s.configuration == nil {
			return errors.New("configuration copy is not available")
		}
		if s.configuring() || s.pending() {
			return errors.New("finish or abort the configuration session before copying")
		}
		return s.configuration(ctx, words)
	case "show":
		if len(words) >= 2 && strings.EqualFold(words[1], "running-config") && s.configuration != nil {
			return s.configuration(ctx, words)
		}
		if len(words) == 2 && strings.EqualFold(words[1], "pending") && s.active != nil {
			if s.active == s.wired {
				return s.active.Execute(ctx, []string{"show", "session-config", "diffs"})
			}
			return s.active.Execute(ctx, words)
		}
		if len(words) >= 2 && strings.EqualFold(words[1], "visual") {
			return s.showVisual(ctx, strings.ToLower(strings.Join(words, " ")))
		}
		if len(words) >= 2 && strings.EqualFold(words[1], "capabilities") {
			if len(words) == 2 || len(words) == 3 && strings.EqualFold(words[2], "all") {
				return s.showCapabilities(ctx, words, len(words) == 3)
			}
		}
		return s.read(ctx, words)
	case "configure":
		return s.begin(ctx, words)
	case "commit", "abort", "end", "exit", "quit":
		if s.active != nil {
			forward := words
			if verb == "quit" {
				forward = []string{"exit"}
			}
			d := s.active
			err := d.Execute(ctx, forward)
			if !d.Configuring() && !d.Pending() && (verb != "commit" || len(words) == 1) {
				s.active = nil
			}
			return err
		}
		if s.staging && len(words) == 1 && verb != "commit" {
			s.staging = false
			return nil
		}
		return errors.New("no pending configuration session")
	}
	if verb == "scan" || verb == "disconnect" {
		if s.configuring() || s.pending() {
			return errors.New("finish or abort the configuration session before running this operation")
		}
		return s.read(ctx, words)
	}
	if s.staging {
		d := s.editOwner(words)
		if !s.canStage(d) {
			return errors.New("configuration is not supported for this resource")
		}
		if err := d.Execute(ctx, []string{"configure", "session"}); err != nil {
			return err
		}
		s.active, s.staging = d, false
	}
	if s.active != nil {
		if !s.active.Configuring() {
			return errors.New("resume or commit the pending configuration session before editing")
		}
		if verb == "wlan" || verb == "radio" || verb == "no" && len(words) > 1 && strings.EqualFold(words[1], "wlan") {
			if s.active != s.wifi {
				return errors.New("a configuration session cannot span independent writers; finish or abort it first")
			}
		} else if verb == "interface" && s.active != s.wired {
			return errors.New("a configuration session cannot span independent writers; finish or abort it first")
		}
		return s.active.Execute(ctx, words)
	}
	return s.read(ctx, words)
}

func (s *commandSession) editOwner(words []string) domain {
	switch {
	case strings.EqualFold(words[0], "wlan"), strings.EqualFold(words[0], "radio"),
		len(words) >= 2 && strings.EqualFold(words[0], "no") && strings.EqualFold(words[1], "wlan"):
		return s.wifi
	default:
		return s.wired
	}
}

func (s *commandSession) begin(ctx context.Context, words []string) error {
	if s.active != nil {
		return s.active.Execute(ctx, words)
	}
	if slices.Equal(words, []string{"configure", "session"}) {
		wired, wifi := s.canStage(s.wired), s.canStage(s.wifi)
		if wired && wifi {
			s.staging = true
			return nil
		}
		if wifi {
			s.active = s.wifi
		} else if wired {
			s.active = s.wired
		}
	} else if len(words) >= 2 && (words[1] == "terminal" || words[1] == "session") && s.wired != nil {
		s.active = s.wired
	}
	if s.active == nil {
		return errors.New("configure is not supported on this connection")
	}
	if err := s.active.Execute(ctx, words); err != nil {
		s.active = nil
		return err
	}
	return nil
}

func (s *commandSession) read(ctx context.Context, words []string) error {
	if len(words) == 2 && strings.EqualFold(words[0], "show") && strings.EqualFold(words[1], "version") {
		if d, ok := s.wifi.(interface{ ReportsOperatingMode() bool }); ok && d.ReportsOperatingMode() {
			return s.wifi.Execute(ctx, []string{"show", "version"})
		}
	}
	if d := connectedCommand(words, s.wired, s.wifi); d != nil {
		return d.Execute(ctx, words)
	}
	// A sole qualified adapter also knows its aliases and the exact diagnostics
	// for an unsupported command. Never use a failure to try a second writer.
	if s.wired == nil && s.wifi != nil {
		return s.wifi.Execute(ctx, words)
	}
	if s.wifi == nil && s.wired != nil {
		return s.wired.Execute(ctx, words)
	}
	return fmt.Errorf("command unavailable on this connection; enter ? for supported commands")
}
