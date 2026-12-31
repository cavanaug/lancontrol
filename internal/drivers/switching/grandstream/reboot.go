package grandstream

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

var (
	rebootVerifyWindow   = 2 * time.Minute
	rebootAttemptTimeout = 5 * time.Second
	rebootPollInterval   = 2 * time.Second
)

func (d *device) readRebootUptime(ctx context.Context) (uint64, error) {
	info, err := d.readSysInfo(ctx)
	if err != nil {
		return 0, err
	}
	if info.Hardware != d.profile.hardware || info.Firmware != d.profile.firmware ||
		normalizeMAC(info.MAC) != d.mac || (d.serial != "" && info.Serial != d.serial) {
		return 0, fmt.Errorf("%w: Grandstream reboot target identity changed", switches.ErrConflict)
	}
	if info.Uptime == nil {
		return 0, errors.New("Grandstream did not report uptime")
	}
	return *info.Uptime, nil
}

func (d *device) Reboot(ctx context.Context) (switches.RebootResult, error) {
	if d.mac == "" || d.serial == "" || d.credentials == nil {
		return switches.RebootResult{}, switches.ErrUnsupported
	}
	lock, err := lockDevice("apply", d.mac)
	if err != nil {
		return switches.RebootResult{}, err
	}
	defer lock.Close()

	username, password, err := d.credentials(true)
	if err != nil {
		return switches.RebootResult{}, err
	}
	before, err := d.readRebootUptime(ctx)
	if err != nil {
		return switches.RebootResult{}, err
	}
	if before == 0 {
		return switches.RebootResult{}, fmt.Errorf("%w: Grandstream uptime is too short to verify a fresh boot", switches.ErrConflict)
	}
	if err := ctx.Err(); err != nil {
		return switches.RebootResult{}, err
	}

	started := time.Now()
	sendErr := d.postJSON(ctx, "reboot", map[string]any{}, nil, true)
	// Do not replay reboot if the switch drops the HTTP response while restarting.
	d.authenticated = false
	d.token = ""

	verifyCtx, cancel := context.WithDeadline(ctx, started.Add(rebootVerifyWindow))
	defer cancel()
	after, verifyErr := d.verifyReboot(verifyCtx, username, password, started, before)
	if verifyErr != nil {
		if sendErr != nil {
			return switches.RebootResult{}, fmt.Errorf("%w: Grandstream reboot submission: %v; fresh boot verification: %v",
				switches.ErrApplyUncertain, sendErr, verifyErr)
		}
		return switches.RebootResult{}, fmt.Errorf("%w: Grandstream fresh boot verification: %v", switches.ErrApplyUncertain, verifyErr)
	}
	return switches.RebootResult{UptimeBeforeSeconds: before, UptimeAfterSeconds: after}, nil
}

func (d *device) verifyReboot(ctx context.Context, username, password string, started time.Time, before uint64) (uint64, error) {
	for {
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(rebootPollInterval):
		}
		attemptCtx, cancel := context.WithTimeout(ctx, rebootAttemptTimeout)
		after, err := d.rebootReadback(attemptCtx, username, password, started, before)
		cancel()
		if err == nil || errors.Is(err, switches.ErrConflict) || errors.Is(err, switches.ErrLoginRejected) {
			return after, err
		}
	}
}

func (d *device) rebootReadback(ctx context.Context, username, password string, started time.Time, before uint64) (uint64, error) {
	client, err := webmgmt.Client(ctx, true)
	if err != nil {
		return 0, err
	}
	defer client.CloseIdleConnections()
	fresh := &device{
		origin:  d.origin,
		client:  client,
		profile: d.profile,
		mac:     d.mac,
		serial:  d.serial,
	}
	productName, err := fresh.probeProductName(ctx)
	if err != nil {
		return 0, err
	}
	if productName != d.profile.model {
		return 0, fmt.Errorf("%w: Grandstream reboot readback reached model %q", switches.ErrConflict, productName)
	}
	nonce, err := fresh.probeNonce(ctx)
	if err != nil {
		return 0, err
	}
	if err := fresh.login(ctx, username, password, nonce); err != nil {
		return 0, err
	}
	defer func() {
		loCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = fresh.postJSON(loCtx, "logout", map[string]string{"token": fresh.token}, nil, true)
	}()
	after, err := fresh.readRebootUptime(ctx)
	if err != nil {
		return 0, err
	}
	elapsed := uint64(time.Since(started).Seconds()) + 5
	if after >= before || after > elapsed+60 {
		return 0, errors.New("Grandstream uptime has not reset yet")
	}
	return after, nil
}
