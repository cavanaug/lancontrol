package switchcli

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/cavanaug/switchctl/internal/switches"
)

type stubManagementWebDriver struct {
	id  switches.Identity
	cfg switches.ManagementWeb
}

func (s *stubManagementWebDriver) Identity() switches.Identity { return s.id }
func (s *stubManagementWebDriver) Close()                      {}

func (s *stubManagementWebDriver) ManagementWeb(context.Context) (switches.ManagementWeb, error) {
	return s.cfg, nil
}

func (s *stubManagementWebDriver) MutateManagementWeb(_ context.Context, intent switches.ManagementWebIntent, apply bool) (switches.Result, error) {
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	if err := validateManagementWebTarget(s.cfg, *intent.IdleTimeoutMinutes); err != nil {
		return switches.Result{}, err
	}
	before := s.cfg
	after := intent.Overlay(before)
	if apply {
		s.cfg = after
	}
	return switches.Result{Changed: before != after, Before: before, After: after}, nil
}

func TestManagementWebShellRunningConfigAndSession(t *testing.T) {
	driver := &stubManagementWebDriver{
		id: switches.Identity{Brand: "TRENDnet", Model: "TEG-3102WS", Hardware: "v1.0R", Firmware: "v1.00.16"},
		cfg: switches.ManagementWeb{
			IdleTimeoutMinutes:    5,
			MinIdleTimeoutMinutes: 1,
			MaxIdleTimeoutMinutes: 10000,
			DisableSupported:      true,
		},
	}
	var out bytes.Buffer
	c := console{
		out: &out,
		device: &switches.Connection{
			Session: driver,
			Services: switches.Services{
				ManagementWebRead:  driver,
				ManagementWebWrite: driver,
			},
		},
	}
	ctx := t.Context()

	if err := c.execute(ctx, strings.Fields("show management web")); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "5 minutes") || strings.Contains(out.String(), "Allowed range") {
		t.Fatalf("unexpected show management web output:\n%s", out.String())
	}

	out.Reset()
	if err := c.execute(ctx, strings.Fields("show running-config")); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "management web idle-timeout 5") {
		t.Fatalf("running-config missing management web line:\n%s", out.String())
	}

	// Staged configure session edit + diff + commit
	for _, cmd := range []string{
		"configure session web-timeout",
		"management web idle-timeout 15",
		"show session-config diffs",
		"commit",
	} {
		out.Reset()
		if err := c.execute(ctx, strings.Fields(cmd)); err != nil {
			t.Fatalf("%q failed: %v", cmd, err)
		}
		if cmd == "show session-config diffs" && !strings.Contains(out.String(), "+management web idle-timeout 15") {
			t.Fatalf("unexpected diff:\n%s", out.String())
		}
	}
	if driver.cfg.IdleTimeoutMinutes != 15 {
		t.Fatalf("idle timeout = %d, want 15", driver.cfg.IdleTimeoutMinutes)
	}

	// `no management web idle-timeout` sets 0 where disable is supported.
	for _, cmd := range []string{"configure terminal", "no management web idle-timeout", "exit"} {
		if err := c.execute(ctx, strings.Fields(cmd)); err != nil {
			t.Fatalf("%q failed: %v", cmd, err)
		}
	}
	if driver.cfg.IdleTimeoutMinutes != 0 {
		t.Fatalf("idle timeout after no = %d, want 0", driver.cfg.IdleTimeoutMinutes)
	}

	// Disable rejected cleanly when profile does not support disable.
	driver.cfg = switches.ManagementWeb{IdleTimeoutMinutes: 10, MinIdleTimeoutMinutes: 3, MaxIdleTimeoutMinutes: 60, DisableSupported: false}
	if err := c.execute(ctx, strings.Fields("configure terminal")); err != nil {
		t.Fatal(err)
	}
	if err := c.execute(ctx, strings.Fields("no management web idle-timeout")); !errors.Is(err, switches.ErrUnsupported) {
		t.Fatalf("disable on non-disableable switch: got %v, want ErrUnsupported", err)
	}
	if err := c.execute(ctx, strings.Fields("management web idle-timeout 2")); !errors.Is(err, switches.ErrInvalidRequest) {
		t.Fatalf("below min timeout: got %v, want ErrInvalidRequest", err)
	}

	// Fixed firmware timeout renders as an EOS comment in running-config (not a replayable command).
	fixedDriver := &stubManagementWebDriver{
		id:  switches.Identity{Brand: "Grandstream", Model: "GWN7721P", Hardware: "V1.1A", Firmware: "1.0.7.128"},
		cfg: switches.ManagementWeb{IdleTimeoutMinutes: 1, MinIdleTimeoutMinutes: 1, MaxIdleTimeoutMinutes: 1},
	}
	out.Reset()
	fixedConsole := console{
		out: &out,
		device: &switches.Connection{
			Session:             fixedDriver,
			FirmwareLimitations: switches.FirmwareWebIdleTimeout,
			Services:            switches.Services{ManagementWebRead: fixedDriver},
		},
	}
	if err := fixedConsole.execute(ctx, strings.Fields("show running-config")); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "! Web management idle timeout is fixed at 1 minute") ||
		strings.Contains(out.String(), "\nmanagement web idle-timeout") {
		t.Fatalf("unexpected fixed-timeout running-config:\n%s", out.String())
	}
}
