package arubainstant

import (
	"context"
	"net/netip"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const (
	instantSyslogCollectors = `show running-config | include ^(version|syslog-server)([[:space:]]|$)`
	instantSyslogVersion    = "version " + instantConfigVersion
)

var _ switches.SyslogReader = (*AP)(nil)

// Syslog reads configured remote collectors, not facility thresholds or delivery state.
func (ap *AP) Syslog(ctx context.Context) (switches.SyslogConfig, error) {
	ap.mu.Lock()
	defer ap.mu.Unlock()
	if _, err := ap.localInventory(ctx); err != nil {
		return switches.SyslogConfig{}, err
	}
	bad := func() (switches.SyslogConfig, error) {
		return switches.SyslogConfig{}, instantReadUnavailable("did not verify the configured syslog collectors")
	}
	out, err := ap.command(ctx, "Read syslog collectors", instantSyslogCollectors)
	if err != nil {
		return bad()
	}
	// Require the running-config header in the same filtered response. A
	// completed response containing only this header means no collectors.
	doc, ok := parseInstantConfig(out)
	if !ok || len(doc) == 0 || len(doc) > 2 || doc[0].command != "version" || doc[0].args != instantConfigVersion || len(doc[0].children) != 0 {
		return bad()
	}
	cfg, ok := decodeInstantSyslogCollectors(doc[1:])
	if !ok {
		return bad()
	}
	return cfg, nil
}

func decodeInstantSyslogCollectors(doc []instantConfigStatement) (switches.SyslogConfig, bool) {
	cfg := switches.SyslogConfig{Destinations: []switches.SyslogDestination{}}
	if len(doc) == 0 {
		return cfg, true
	}
	if len(doc) != 1 || doc[0].command != "syslog-server" || len(doc[0].children) != 0 {
		return switches.SyslogConfig{}, false
	}
	hosts := strings.Fields(doc[0].args)
	if len(hosts) == 0 || len(hosts) > 3 {
		return switches.SyslogConfig{}, false
	}
	seen := make(map[netip.Addr]bool, len(hosts))
	for _, host := range hosts {
		addr, err := netip.ParseAddr(host)
		if err != nil || !addr.Is4() || seen[addr] {
			return switches.SyslogConfig{}, false
		}
		seen[addr] = true
		cfg.Destinations = append(cfg.Destinations, switches.SyslogDestination{Host: host})
	}
	return cfg, true
}
