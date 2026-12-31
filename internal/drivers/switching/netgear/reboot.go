package netgear

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const (
	rebootVerifyWindow   = 3 * time.Minute
	rebootAttemptTimeout = 12 * time.Second
	rebootPollInterval   = 2 * time.Second
)

func (n nativeSystemInfo) rebootIdentityMAC(serial string) string {
	if n.Model != "GS308T" || n.Firmware != "1.0.5.12" || n.Boot != "1.0.0.1" ||
		strings.TrimSpace(serial) == "" || serial == "0" || n.Serial != serial {
		return ""
	}
	return n.baseMAC()
}

func (d *device) Reboot(ctx context.Context) (switches.RebootResult, error) {
	if d.rebootMAC == "" {
		return switches.RebootResult{}, switches.ErrUnsupported
	}
	token, unlock, err := d.beginConfigurationSession(ctx, true)
	if err != nil {
		return switches.RebootResult{}, err
	}
	defer unlock()
	if !validFormToken(token) {
		return switches.RebootResult{}, errors.New("NETGEAR did not issue a reboot form token")
	}
	_, password, err := d.credentials(false)
	if err != nil {
		return switches.RebootResult{}, err
	}
	if password == "" {
		return switches.RebootResult{}, errors.New("NETGEAR reboot verification requires a password")
	}
	before, err := d.readRebootUptime(ctx, d.serial, d.rebootMAC)
	if err != nil {
		return switches.RebootResult{}, err
	}
	if before == 0 {
		return switches.RebootResult{}, fmt.Errorf("%w: NETGEAR uptime is too short to verify a reboot", switches.ErrConflict)
	}
	if err := ctx.Err(); err != nil {
		return switches.RebootResult{}, err
	}

	started := time.Now()
	// Stock Device Reboot sends only the reboot checkbox. The switch may
	// drop its response before restarting; never repeat the POST.
	var ack struct{ Status string }
	sendErr := d.postForm(ctx, "sys_reboot", "reboot=on", token, &ack)
	verify, cancel := context.WithDeadline(ctx, started.Add(rebootVerifyWindow))
	defer cancel()
	after, err := d.verifyReboot(verify, password, started, before)
	if err != nil {
		if sendErr != nil || ack.Status != "ok" {
			return switches.RebootResult{}, fmt.Errorf("%w: NETGEAR did not acknowledge reboot; fresh boot verification: %v", switches.ErrApplyUncertain, err)
		}
		return switches.RebootResult{}, fmt.Errorf("%w: NETGEAR fresh boot verification: %v", switches.ErrApplyUncertain, err)
	}
	return switches.RebootResult{UptimeBeforeSeconds: before, UptimeAfterSeconds: after}, nil
}

func (d *device) readRebootUptime(ctx context.Context, serial, mac string) (uint64, error) {
	info, err := d.readSystemInfo(ctx)
	if err != nil {
		return 0, err
	}
	if info.rebootIdentityMAC(serial) != mac {
		return 0, fmt.Errorf("%w: NETGEAR reboot target identity changed or is incomplete", switches.ErrConflict)
	}
	uptime := info.uptimeSeconds()
	if uptime == nil {
		return 0, errors.New("NETGEAR did not report a complete uptime")
	}
	return *uptime, nil
}

func (d *device) verifyReboot(ctx context.Context, password string, started time.Time, before uint64) (uint64, error) {
	for {
		attempt, cancel := context.WithTimeout(ctx, rebootAttemptTimeout)
		after, err := d.rebootReadback(attempt, password, started, before)
		cancel()
		if err == nil || errors.Is(err, switches.ErrConflict) || errors.Is(err, switches.ErrLoginRejected) {
			return after, err
		}
		select {
		case <-ctx.Done():
			return 0, fmt.Errorf("%w: %v", ctx.Err(), err)
		case <-time.After(rebootPollInterval):
		}
	}
}

func (d *device) rebootReadback(ctx context.Context, password string, started time.Time, before uint64) (uint64, error) {
	fresh, err := openWeb(ctx, d.origin.String(), d.origin.Scheme == "http", func(bool) (string, string, error) {
		return "", password, nil
	})
	if err != nil {
		if errors.Is(err, switches.ErrUnsupported) {
			return 0, fmt.Errorf("%w: NETGEAR readback reached an unexpected profile", switches.ErrConflict)
		}
		return 0, err
	}
	defer fresh.Close()
	if fresh.serial != d.serial || fresh.rebootMAC != d.rebootMAC {
		return 0, fmt.Errorf("%w: NETGEAR readback reached a different device", switches.ErrConflict)
	}
	after, err := fresh.readRebootUptime(ctx, d.serial, d.rebootMAC)
	if err != nil {
		return 0, err
	}
	if after >= before || after > uint64(time.Since(started)/time.Second) {
		return 0, errors.New("NETGEAR uptime does not establish a boot since the request")
	}
	return after, ctx.Err()
}
