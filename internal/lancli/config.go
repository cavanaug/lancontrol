package lancli

import (
	"context"
	"errors"
	"io"
	"net/url"
	"strings"

	"github.com/cavanaug/lancontrol/internal/lanconfig"
)

func runConfiguration(ctx context.Context, dev *device, words []string, out, stderr io.Writer) error {
	if len(words) >= 2 && strings.EqualFold(words[0], "show") && strings.EqualFold(words[1], "running-config") {
		return showRunningConfig(ctx, dev, words[2:], out)
	}
	req, err := parseCopy(words)
	if err != nil {
		return err
	}
	if req.profile != "" && dev.Wireless == nil {
		return errors.New("a Wi-Fi backup key profile is not applicable to this connection")
	}
	domains := copyDomains(dev, req.profile)
	if req.restore {
		return lanconfig.Restore(ctx, out, req.path, domains, req.apply)
	}
	return lanconfig.Export(ctx, out, stderr, req.path, domains)
}

func copyDomains(dev *device, profile string) []lanconfig.Domain {
	wired := dev.Wired.RunningConfigDomain()
	wireless := dev.Wireless.RunningConfigDomain(profile)
	// Show may include a read-only wired section on mixed devices. Never
	// include it in or accept it from a wireless-scoped backup.
	if wireless.Export != nil && wired.Export == nil && wired.Preview == nil {
		return []lanconfig.Domain{wireless}
	}
	return []lanconfig.Domain{wired, wireless}
}

func configurationCopyCapabilities(dev *device) (export, restore bool) {
	export = true
	var hasConfig bool
	for _, domain := range copyDomains(dev, "") {
		if domain.Show == nil {
			continue
		}
		hasConfig = true
		export = export && domain.Export != nil
		restore = restore || domain.Preview != nil
	}
	return hasConfig && export, restore
}

type copyRequest struct {
	path, profile  string
	apply, restore bool
}

func validKeyProfile(alias string) bool {
	return strings.TrimSpace(alias) != "" && !strings.HasPrefix(alias, "-")
}

func parseCopy(words []string) (copyRequest, error) {
	usage := errors.New("usage: copy running-config client:PATH [--key-profile ALIAS], or copy client:PATH running-config {--dry-run|--apply} [--key-profile ALIAS]")
	var req copyRequest
	if len(words) < 3 || !strings.EqualFold(words[0], "copy") {
		return req, usage
	}
	var operand string
	switch {
	case strings.EqualFold(words[1], "running-config"):
		operand = words[2]
	case strings.EqualFold(words[2], "running-config"):
		operand, req.restore = words[1], true
	default:
		return req, usage
	}
	path, ok := strings.CutPrefix(operand, "client:")
	if !ok || path == "" || path == "-" || strings.HasPrefix(path, "//") || strings.Contains(path, "\x00") {
		return req, usage
	}
	// Keep client:PATH a local path; never reinterpret an embedded URL as a
	// local destination or pass it along to a device transport.
	if scheme, _, found := strings.Cut(path, "://"); found && scheme != "" {
		if u, err := url.Parse(path); err != nil || u.IsAbs() {
			return req, usage
		}
	}
	req.path = path
	mode := false
	for args := words[3:]; len(args) != 0; {
		switch args[0] {
		case "--dry-run", "--apply":
			if mode || !req.restore {
				return req, usage
			}
			mode, req.apply = true, args[0] == "--apply"
			args = args[1:]
		case "--key-profile":
			if len(args) < 2 || req.profile != "" || !validKeyProfile(args[1]) {
				return req, usage
			}
			req.profile, args = args[1], args[2:]
		default:
			return req, usage
		}
	}
	if req.restore && !mode {
		return req, usage
	}
	return req, nil
}
