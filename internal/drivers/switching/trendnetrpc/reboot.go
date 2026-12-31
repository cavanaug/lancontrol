package trendnetrpc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const (
	rebootVerifyWindow = 2 * time.Minute
	rebootReadTimeout  = 5 * time.Second
	rebootPollInterval = 2 * time.Second
	uptimeTick         = 10 * time.Millisecond
)

func (s *session) rebootUptime(ctx context.Context) (uint64, error) {
	var data struct {
		nativeIdentity
		Uptime json.RawMessage `json:"sysInfoUpTime"`
	}
	if err := s.get(ctx, "sysSystemInfo", &data); err != nil {
		return 0, err
	}
	// Keep this probe from changing the session's other derived capabilities.
	identity := *s
	if _, err := identity.qualifyIdentity(ctx, data.nativeIdentity); err != nil || !identity.dualBoot {
		return 0, fmt.Errorf("%w: TRENDnet reboot profile changed", ErrConflict)
	}
	// The TEG-3284WS 1.00.003 MIB defines TimeTicks, and the Dashboard
	// converts this field to milliseconds by multiplying it by ten.
	ticks, err := strconv.ParseUint(strings.Trim(string(data.Uptime), `"`), 10, 32)
	if err != nil {
		return 0, errors.New("TRENDnet did not report valid uptime ticks")
	}
	return ticks, nil
}

func (s *session) checkRebootMAC(ctx context.Context, want string) error {
	mac, err := s.systemBaseMAC(ctx)
	if err != nil {
		return err
	}
	if mac != want {
		return fmt.Errorf("%w: TRENDnet reboot target base MAC changed or is missing", ErrConflict)
	}
	return nil
}

func (c *Client) Reboot(ctx context.Context) (switches.RebootResult, error) {
	if c.rebootMAC == "" {
		return switches.RebootResult{}, ErrUnsupportedProfile
	}
	var result switches.RebootResult
	err := c.withWriteSession(ctx, true, func(s *session) error {
		if !s.dualBoot {
			return ErrUnsupportedProfile
		}
		if err := s.qualifyWriteUI(ctx); err != nil {
			return err
		}
		if err := s.checkRebootMAC(ctx, c.rebootMAC); err != nil {
			return err
		}
		baselineStarted := time.Now()
		before, err := s.rebootUptime(ctx)
		if err != nil {
			return err
		}
		if before == 0 {
			return fmt.Errorf("%w: TRENDnet uptime is too short to verify a reset", ErrConflict)
		}
		if err := ctx.Err(); err != nil {
			return err
		}

		started := time.Now()
		// The Normal option calls RpcSet on sysReboot. A reset uses a
		// different rebRestart value; saving uses the separate sysConfig.
		sendErr := s.rpc(ctx, "Reboot device", "CommonSet", map[string]string{"Template": "sysReboot", "rebRestart": "1"}, nil)
		if errors.Is(sendErr, errRPCRejected) {
			return attempted(sendErr)
		}
		verify, cancel := context.WithDeadline(ctx, started.Add(rebootVerifyWindow))
		defer cancel()
		after, err := c.verifyReboot(verify, started, baselineStarted, before)
		if err != nil {
			return attempted(errors.Join(sendErr, err))
		}
		result = switches.RebootResult{
			UptimeBeforeSeconds: before / uint64(time.Second/uptimeTick),
			UptimeAfterSeconds:  after / uint64(time.Second/uptimeTick),
		}
		return nil
	})
	return result, err
}

func (c *Client) verifyReboot(ctx context.Context, started, baselineStarted time.Time, before uint64) (uint64, error) {
	for {
		attempt, cancel := context.WithTimeout(ctx, rebootReadTimeout)
		after, observed, err := c.readRebootState(attempt)
		cancel()
		if err == nil {
			elapsed := uint64(observed.Sub(started) / uptimeTick)
			sinceBaseline := uint64(observed.Sub(baselineStarted) / uptimeTick)
			// TimeTicks wraps at 2^32. A rollover within the observation
			// window is indistinguishable from a reboot by this counter.
			if after < before && after <= elapsed && (1<<32)-before > sinceBaseline+1 {
				return after, nil
			}
			err = errors.New("TRENDnet uptime does not establish a boot since the request")
		}
		if errors.Is(err, ErrConflict) {
			return 0, err
		}
		select {
		case <-ctx.Done():
			return 0, fmt.Errorf("TRENDnet reboot verification: %w: %v", ctx.Err(), err)
		case <-time.After(rebootPollInterval):
		}
	}
}

func (c *Client) readRebootState(ctx context.Context) (uint64, time.Time, error) {
	// Every attempt performs a native login; the write session cannot prove
	// fresh authenticated access after the reboot.
	fresh, err := c.login(ctx)
	if err != nil {
		var status requestStatus
		if errors.Is(err, errRequestTransport) || errors.Is(err, context.DeadlineExceeded) ||
			errors.As(err, &status) && status.code >= 500 {
			return 0, time.Time{}, err
		}
		return 0, time.Time{}, fmt.Errorf("%w: TRENDnet reboot readback could not authenticate: %v", ErrConflict, err)
	}
	defer fresh.close()
	uptime, err := fresh.rebootUptime(ctx)
	if err != nil {
		return 0, time.Time{}, err
	}
	observed := time.Now()
	if err := fresh.checkRebootMAC(ctx, c.rebootMAC); err != nil {
		return 0, time.Time{}, err
	}
	return uptime, observed, ctx.Err()
}
