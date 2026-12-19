package switchcli

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"strings"
	"unicode"

	"github.com/cavanaug/switchctl/internal/transport/webmgmt"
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

func (c *console) readLine(ctx context.Context, prompt string) (string, error) {
	if c.editor != nil {
		return c.editor.ReadLineFiltered(ctx, prompt, snmpHistoryAllowed)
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
