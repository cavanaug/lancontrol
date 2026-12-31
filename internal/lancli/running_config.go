package lancli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/cavanaug/lancontrol/internal/lanconfig"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

const runningConfigUsage = `  show running-config [sanitized|plaintext|--key-profile ALIAS]
  show running-config interfaces [PORT]
  show running-config section COMMAND
  show running-config wlan [sanitized|plaintext|--key-profile ALIAS]
  show running-config wlan [--] SSID [sanitized|--key-profile ALIAS]`

func showRunningConfig(ctx context.Context, dev *device, args []string, out io.Writer) error {
	errUsage := errors.New("usage:\n" + runningConfigUsage)
	if len(args) != 0 {
		switch strings.ToLower(args[0]) {
		case "interfaces", "section":
			selector := strings.ToLower(args[0])
			domain, err := dev.Wired.RunningConfigSelectionDomain(selector, args[1:])
			if err != nil {
				return err
			}
			if domain.Show == nil {
				return runningConfigSelectionUnavailable(selector)
			}
			return lanconfig.Show(ctx, out, []lanconfig.Domain{domain})
		case "wlan":
			ssid, options, ok := parseWLANConfigSelection(args[1:])
			if !ok {
				return errUsage
			}
			domain := dev.Wireless.RunningWLANConfigDisplayDomain(options, ssid)
			if domain.Show == nil {
				return runningConfigSelectionUnavailable("wlan")
			}
			return lanconfig.Show(ctx, out, []lanconfig.Domain{domain})
		}
	}
	if !validRunningConfigOptions(args) {
		return errUsage
	}
	if dev.Wireless == nil && len(args) != 0 && args[0] != "sanitized" {
		return errors.New("Wi-Fi credential display is not available on this connection")
	}
	return lanconfig.Show(ctx, out, []lanconfig.Domain{
		dev.Wired.RunningConfigDomain(), dev.Wireless.RunningConfigDisplayDomain(args),
	})
}

func validRunningConfigOptions(args []string) bool {
	switch len(args) {
	case 0:
		return true
	case 1:
		return args[0] == "sanitized" || args[0] == "plaintext"
	case 2:
		return args[0] == "--key-profile" && validKeyProfile(args[1])
	default:
		return false
	}
}

func parseWLANConfigSelection(args []string) (ssid string, options []string, ok bool) {
	if validRunningConfigOptions(args) {
		return "", args, true
	}
	if args[0] == "--" {
		// Force the next argument to be an SSID, even if it is a display option.
		args = args[1:]
	} else if args[0] == "sanitized" || args[0] == "plaintext" || strings.HasPrefix(args[0], "-") {
		return "", nil, false
	}
	if len(args) == 0 || !wireless.ValidSSID(args[0]) || !validRunningConfigOptions(args[1:]) {
		return "", nil, false
	}
	return args[0], args[1:], true
}

func runningConfigSelectors(wifi bool) []string {
	if wifi {
		return []string{"show running-config wlan [SSID]", "show running-config wlan sanitized"}
	}
	return []string{"show running-config interfaces [PORT]", "show running-config section COMMAND"}
}

func runningConfigSelectionUnavailable(selector string) error {
	return fmt.Errorf("show running-config %s is not available on this connection: %w", selector, lanconfig.ErrUnsupported)
}
