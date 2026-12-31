package lancli

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

const (
	visualCommand      = "show visual"
	visualPortsCommand = visualCommand + " ports"
)

var errVisualPaneRequired = errors.New("show visual requires a pane; use ? in the connected shell or see lanctl command --help")

// The standalone consoles retain their original command vocabulary. One
// mapping keeps lanctl dispatch, help and capability labels in agreement.
var wiredVisuals = [...]struct{ name, legacy string }{
	{visualPortsCommand, visualCommand},
	{"show visual poe", "show visual poe"},
	{"show visual vlan", "show visual vlan"},
	{"show visual vlan all", "show visual vlan all"},
	{"show visual lag", "show visual lagg"},
}

func visualName(name string, wireless bool) string {
	if wireless {
		if name == visualCommand {
			return "show visual wireless"
		}
		return name
	}
	for _, view := range wiredVisuals {
		if name == view.legacy {
			return view.name
		}
	}
	return name
}

func hasCommand(d domain, name string) bool {
	return d != nil && slices.Contains(d.Commands(), name)
}

func (s *commandSession) showVisual(ctx context.Context, command string) error {
	switch command {
	case visualCommand:
		return errVisualPaneRequired
	case "show visual wireless":
		if hasCommand(s.wifi, visualCommand) {
			return s.wifi.Execute(ctx, []string{"show", "visual"})
		}
	default:
		for _, view := range wiredVisuals {
			if (command == view.name || command == view.legacy) && hasCommand(s.wired, view.legacy) {
				return s.wired.Execute(ctx, strings.Fields(view.legacy))
			}
		}
	}
	return fmt.Errorf("%s is not supported on this connection; enter ? for supported views", command)
}

func (s *commandSession) showCapabilities(ctx context.Context, words []string, all bool) error {
	for i, d := range []domain{s.wired, s.wifi} {
		if d == nil {
			continue
		}
		if all && i == 1 && s.wired != nil {
			if mode, ok := d.(interface{ ReportsOperatingMode() bool }); !ok || !mode.ReportsOperatingMode() {
				continue
			}
		}
		if renderer, ok := d.(interface {
			ShowLanCapabilities(context.Context, bool, func(string) string) error
		}); ok {
			if err := renderer.ShowLanCapabilities(ctx, all, func(name string) string { return visualName(name, i == 1) }); err != nil {
				return err
			}
		} else if hasCommand(d, strings.Join(words, " ")) {
			if err := d.Execute(ctx, words); err != nil {
				return err
			}
		}
	}
	return nil
}
