package switches

import (
	"context"
	"fmt"
	"net/netip"
	"reflect"
	"regexp"
	"strings"
)

type SyslogConfig struct {
	Enabled      *bool               `json:"enabled,omitempty"`
	Destinations []SyslogDestination `json:"destinations"`
}

type SyslogDestination struct {
	Host      string `json:"host"`
	Port      int    `json:"port,omitempty"`      // Zero means the device did not report it.
	Transport string `json:"transport,omitempty"` // Empty means the device did not report it.
	Severity  *int   `json:"severity,omitempty"`
	Enabled   *bool  `json:"enabled,omitempty"`
}

type SyslogIntent struct {
	Host          string        `json:"host"`
	Port          *int          `json:"port,omitempty"`
	Expected      *SyslogConfig `json:"-"`
	ExpectedAfter *SyslogConfig `json:"-"`
}

type SyslogReader interface {
	Syslog(context.Context) (SyslogConfig, error)
}

var hostDNSLabel = regexp.MustCompile(`^[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)

// SyslogHostKey validates a bare address or DNS name without looking it up.
func SyslogHostKey(host string) string {
	return networkHostKey(host)
}

func networkHostKey(host string) string {
	if addr, err := netip.ParseAddr(host); err == nil && addr.Zone() == "" {
		return addr.String()
	}
	name := strings.TrimSuffix(host, ".")
	if len(name) > 253 || name == "" {
		return ""
	}
	numeric := true
	for _, label := range strings.Split(name, ".") {
		if !hostDNSLabel.MatchString(label) {
			return ""
		}
		if strings.ContainsFunc(label, func(r rune) bool { return r < '0' || r > '9' }) {
			numeric = false
		}
	}
	if numeric {
		return ""
	}
	return strings.ToLower(host)
}

func (i *SyslogIntent) Validate(action string) error {
	if i == nil || SyslogHostKey(i.Host) == "" || action != "create" && action != "delete" {
		return fmt.Errorf("%w: syslog requires create or delete and a bare IP address or DNS name", ErrInvalidRequest)
	}
	if action == "create" && strings.HasSuffix(i.Host, ".") {
		return fmt.Errorf("%w: use a syslog DNS name without a trailing dot", ErrInvalidRequest)
	}
	if i.Port != nil && (action != "create" || *i.Port < 1 || *i.Port > 65535) {
		return fmt.Errorf("%w: a syslog destination UDP port must be between 1 and 65535 and is only accepted on create", ErrInvalidRequest)
	}
	return nil
}

// Plan applies the single-destination policy to a fresh native read. The
// driver supplies the defaults for a new destination and owns native writes.
func (i SyslogIntent) Plan(action string, before SyslogConfig, defaults SyslogDestination) (Result, error) {
	if err := i.Validate(action); err != nil {
		return Result{}, err
	}
	if i.Expected != nil && !reflect.DeepEqual(before, *i.Expected) {
		return Result{}, fmt.Errorf("%w: remote syslog settings changed; abort and restage", ErrConflict)
	}
	if len(before.Destinations) > 1 || before.Enabled == nil {
		return Result{}, fmt.Errorf("%w: remote syslog requires a single configuration and at most one destination", ErrConflict)
	}
	after := before
	sameHost := len(before.Destinations) == 1 && SyslogHostKey(before.Destinations[0].Host) == SyslogHostKey(i.Host)
	switch action {
	case "create":
		after.Enabled = new(true)
		if len(before.Destinations) == 0 {
			if i.Port != nil && (defaults.Port != *i.Port || defaults.Transport != "udp") {
				return Result{}, fmt.Errorf("%w: this profile cannot create a syslog destination on the requested UDP port", ErrUnsupported)
			}
			defaults.Host = i.Host
			after.Destinations = []SyslogDestination{defaults}
		} else if !sameHost {
			return Result{}, fmt.Errorf("%w: remove the existing syslog destination before adding a different host", ErrConflict)
		} else {
			dest := before.Destinations[0]
			if i.Port != nil && (dest.Port != *i.Port || dest.Transport != "udp") {
				return Result{}, fmt.Errorf("%w: the existing syslog destination uses different port or transport settings", ErrConflict)
			}
			if dest.Enabled != nil && !*dest.Enabled {
				dest.Enabled = new(true)
				after.Destinations = []SyslogDestination{dest}
			}
		}
	case "delete":
		if sameHost {
			after.Destinations = []SyslogDestination{}
		}
	}
	if i.ExpectedAfter != nil && !reflect.DeepEqual(after, *i.ExpectedAfter) {
		return Result{}, fmt.Errorf("%w: remote syslog defaults changed; abort and restage", ErrConflict)
	}
	return Result{Before: before, After: after, Changed: !reflect.DeepEqual(before, after)}, nil
}
