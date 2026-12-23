package trendnetrest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/cavanaug/switchctl/internal/switches"
)

const (
	rebootPath           = "/api/system/reboot"
	rebootVerifyWindow   = 2 * time.Minute
	rebootAttemptTimeout = 5 * time.Second
	rebootPollInterval   = 2 * time.Second
)

var errRebootLoginRejected = errors.New("TRENDnet rejected reboot verification login")

func (d *device) canReboot(info nativeSystemInfo) bool {
	if !d.hasStockSystemReads() || d.mac == "" ||
		strings.TrimSpace(d.serial) == "" || d.serial == "0" || d.credentials == nil {
		return false
	}
	// The connect response already established the identity. Uptime is
	// optional here; reboot itself always reads it again under the lock.
	uptime, err := info.rebootUptime()
	return err == nil && uptime != nil && *uptime > 0
}

func (info nativeSystemInfo) rebootUptime() (*uint64, error) {
	var uptime *uint64
	if len(info.Uptime) != 0 && json.Unmarshal(info.Uptime, &uptime) != nil {
		return nil, fmt.Errorf("TRENDnet %s returned an invalid response payload", systemStatusPath)
	}
	return uptime, nil
}

func (d *device) readRebootUptime(ctx context.Context) (uint64, error) {
	status, err := d.systemInfo(ctx)
	if err != nil {
		return 0, err
	}
	uptime, err := status.rebootUptime()
	if err != nil {
		return 0, err
	}
	if !d.profile.matchesIdentity(status) || !d.profile.matchesProtocol(status) ||
		status.deviceMAC() != d.mac || status.Serial != d.serial {
		return 0, fmt.Errorf("%w: TRENDnet reboot target identity changed", switches.ErrConflict)
	}
	if uptime == nil {
		return 0, errors.New("TRENDnet did not report uptime")
	}
	return *uptime, nil
}

func (d *device) Reboot(ctx context.Context) (switches.RebootResult, error) {
	if !d.rebootAvailable {
		return switches.RebootResult{}, switches.ErrUnsupported
	}
	lock, err := lockApply(d.mac)
	if err != nil {
		return switches.RebootResult{}, err
	}
	defer lock.Close()
	username, password, err := d.credentials(true)
	if err != nil {
		return switches.RebootResult{}, err
	}
	if err := d.checkLayout(ctx); err != nil {
		return switches.RebootResult{}, err
	}
	before, err := d.readRebootUptime(ctx)
	if err != nil {
		return switches.RebootResult{}, err
	}
	if before == 0 {
		return switches.RebootResult{}, fmt.Errorf("%w: TRENDnet uptime is too short to verify a reset", switches.ErrConflict)
	}

	d.mu.RLock()
	token := d.token
	if token == "" {
		d.mu.RUnlock()
		return switches.RebootResult{}, switches.ErrSessionExpired
	}
	if err := ctx.Err(); err != nil {
		d.mu.RUnlock()
		return switches.RebootResult{}, err
	}
	started := time.Now()
	// The normal stock UI action uses factoryReset:false on this endpoint.
	// Factory reset changes that field; continuous-PoE reboot uses /system/flickreboot.
	sendErr := d.rest(ctx, http.MethodPost, rebootPath, token, []byte(`{"factoryReset":false}`), nil)
	d.mu.RUnlock()

	// The switch can drop the response during restart. Never replay the POST.
	verify, cancel := context.WithDeadline(ctx, started.Add(rebootVerifyWindow))
	defer cancel()
	after, err := d.verifyReboot(verify, username, password, token, started, before)
	if err != nil {
		if sendErr != nil {
			return switches.RebootResult{}, fmt.Errorf("%w: TRENDnet reboot submission: %v; fresh boot verification: %v",
				switches.ErrApplyUncertain, sendErr, err)
		}
		return switches.RebootResult{}, fmt.Errorf("%w: TRENDnet fresh boot verification: %v", switches.ErrApplyUncertain, err)
	}
	return switches.RebootResult{UptimeBeforeSeconds: before, UptimeAfterSeconds: after}, nil
}

func (d *device) verifyReboot(ctx context.Context, username, password, originalToken string, started time.Time, before uint64) (uint64, error) {
	for {
		attempt, cancel := context.WithTimeout(ctx, rebootAttemptTimeout)
		after, err := d.rebootReadback(attempt, username, password, originalToken, started, before)
		cancel()
		if err == nil || errors.Is(err, switches.ErrConflict) || errors.Is(err, errRebootLoginRejected) {
			return after, err
		}
		select {
		case <-ctx.Done():
			return 0, fmt.Errorf("%w: %v", ctx.Err(), err)
		case <-time.After(rebootPollInterval):
		}
	}
}

func (d *device) rebootReadback(ctx context.Context, username, password, originalToken string, started time.Time, before uint64) (uint64, error) {
	fresh := &device{origin: d.origin, client: d.client, profile: d.profile, mac: d.mac, serial: d.serial}
	if _, _, demo, err := fresh.probe(ctx, []profile{d.profile}); err != nil {
		return 0, err
	} else if demo {
		return 0, switches.ErrNoMatch
	}
	defer func() {
		if fresh.token != "" && fresh.token != originalToken {
			_ = fresh.rest(ctx, http.MethodPatch, "/api/system/logout", fresh.token, nil, nil)
		}
	}()
	if err := fresh.login(ctx, username, password); err != nil {
		var transport *url.Error
		var status responseStatus
		if errors.As(err, &transport) || errors.As(err, &status) && status >= 500 {
			return 0, err
		}
		return 0, fmt.Errorf("%w: %v", errRebootLoginRejected, err)
	}
	after, err := fresh.readRebootUptime(ctx)
	if err != nil {
		return 0, err
	}
	elapsed := uint64(time.Since(started) / time.Second)
	if after >= before || after > elapsed {
		return 0, errors.New("TRENDnet uptime does not establish a boot since the request")
	}
	if err := fresh.checkLayout(ctx); err != nil {
		return 0, err
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	d.mu.Lock()
	if d.token == originalToken {
		d.token, fresh.token = fresh.token, ""
	}
	d.mu.Unlock()
	return after, nil
}
