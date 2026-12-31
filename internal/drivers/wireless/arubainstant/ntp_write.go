package arubainstant

import (
	"context"
	"fmt"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func (ap *AP) MutateNTP(ctx context.Context, intent switches.NTPIntent, apply bool) (switches.Result, error) {
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	if intent.Mode != "" || intent.Add != nil && (intent.Add.Role != "" || intent.Add.Port != 0 || intent.Add.Priority != 0 || intent.Add.Version != 0) {
		return switches.Result{}, switches.NTPUnqualified()
	}
	ap.mu.Lock()
	defer ap.mu.Unlock()
	local, err := ap.localInventory(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if apply {
		lock, err := lockInstantWLAN(local.address)
		if err != nil {
			return switches.Result{}, err
		}
		defer lock.Unlock()
	}
	if err := ap.checkInstantPending(ctx, nil); err != nil {
		return switches.Result{}, fmt.Errorf("%w: Aruba Instant pending configuration is not empty", switches.ErrConflict)
	}
	before, err := ap.readNTP(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	result, err := intent.Plan(before, switches.NTPServer{}, 3)
	if err != nil || !result.Changed {
		return result, err
	}
	after := result.After.(switches.NTPConfig)
	cmd := "no ntp-server"
	var hosts []string
	for _, peer := range after.Servers {
		if !instantNTPWriteHost(peer.Host) {
			return switches.Result{}, fmt.Errorf("%w: Aruba Instant NTP writes require DNS names or IPv4 addresses", switches.ErrUnsupported)
		}
		hosts = append(hosts, peer.Host)
	}
	if len(hosts) != 0 {
		cmd = "ntp-server " + strings.Join(hosts, ",")
		if len(cmd) > 240 {
			return switches.Result{}, fmt.Errorf("%w: Aruba Instant NTP peer list exceeds the qualified command length", switches.ErrUnsupported)
		}
	}
	if !apply {
		return result, nil
	}
	current, err := ap.localInventory(ctx)
	if err != nil || current.address != local.address || ap.checkInstantPending(ctx, nil) != nil {
		return switches.Result{}, fmt.Errorf("%w: Aruba Instant identity or pending state changed", switches.ErrConflict)
	}
	uncertain := func() (switches.Result, error) {
		ap.ssh.Close()
		return switches.Result{}, fmt.Errorf("%w: Aruba Instant NTP delta or readback was not verified", switches.ErrApplyUncertain)
	}
	pending := []string{cmd}
	if err := ap.stageInstantWLAN(ctx, pending); err != nil {
		return uncertain()
	}
	baseline, err := ap.readNTP(ctx)
	if err != nil || !before.SameConfiguration(baseline) || ap.checkInstantPending(ctx, pending) != nil {
		return uncertain()
	}
	if err := ap.sendInstantWLANCommit(ctx); err != nil {
		return uncertain()
	}
	actual, err := ap.readNTP(ctx)
	current, identityErr := ap.localInventory(ctx)
	if err != nil || identityErr != nil || current.address != local.address || !after.SameConfiguration(actual) || ap.checkInstantPending(ctx, nil) != nil {
		return uncertain()
	}
	result.Verification = "running_ntp_configuration"
	return result, nil
}

func instantNTPWriteHost(host string) bool {
	return switches.NTPHostKey(host) != "" && !strings.Contains(host, ":")
}
