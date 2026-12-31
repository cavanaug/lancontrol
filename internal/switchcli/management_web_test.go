package switchcli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/switches"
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

type stubWebChangeSetDriver struct {
	stubManagementWebDriver
	writes int
}

func (s *stubWebChangeSetDriver) PreviewChangeSet(_ context.Context, ops []changeset.Operation[switches.Mutation]) (changeset.Preview, error) {
	steps := make([]changeset.Step, len(ops))
	for i, op := range ops {
		if op.Mutation.Resource != "management_web" || op.Mutation.ManagementWeb == nil || op.Mutation.ManagementWeb.IdleTimeoutMinutes == nil {
			return changeset.Preview{}, switches.ErrUnsupported
		}
		want := *op.Mutation.ManagementWeb.IdleTimeoutMinutes
		if err := validateManagementWebTarget(s.cfg, want); err != nil {
			return changeset.Preview{}, err
		}
		after := op.Mutation.ManagementWeb.Overlay(s.cfg)
		status := "unchanged"
		if after != s.cfg {
			status = "planned"
		}
		steps[i] = changeset.Step{Step: op.Step, Status: status, Before: s.cfg, After: after}
	}
	return changeset.Preview{Baseline: s.cfg, Steps: steps}, nil
}

func (s *stubWebChangeSetDriver) CommitChangeSet(ctx context.Context, ops []changeset.Operation[switches.Mutation], preview *changeset.Preview) (changeset.Result, error) {
	if preview == nil || preview.Baseline != s.cfg {
		return changeset.Result{}, switches.ErrConflict
	}
	steps := make([]changeset.Step, len(ops))
	attempted := false
	for i, op := range ops {
		res, err := s.MutateManagementWeb(ctx, *op.Mutation.ManagementWeb, true)
		if err != nil {
			return changeset.Result{Attempted: attempted}, err
		}
		status := "unchanged"
		if res.Changed {
			s.writes++
			attempted = true
			status = "verified"
		}
		steps[i] = changeset.Step{Step: op.Step, Status: status, Before: res.Before, After: res.After}
	}
	return changeset.Result{Steps: steps, Attempted: attempted}, nil
}

func TestManagementWebConfigCopyRoundTrip(t *testing.T) {
	ctx := t.Context()

	// 1. Export show running-config from source baseline (timeout=20).
	src := &stubWebChangeSetDriver{
		stubManagementWebDriver: stubManagementWebDriver{
			id:  switches.Identity{Brand: "TRENDnet", Model: "TEG-3102WS", Hardware: "v1.0R", Firmware: "v1.00.16"},
			cfg: switches.ManagementWeb{IdleTimeoutMinutes: 20, MinIdleTimeoutMinutes: 1, MaxIdleTimeoutMinutes: 10000, DisableSupported: true},
		},
	}
	var exported bytes.Buffer
	srcConsole := console{
		out: &exported,
		device: &switches.Connection{
			Session: src,
			Services: switches.Services{
				ManagementWebRead:      src,
				ManagementWebWrite:     src,
				ChangeSet:              src,
				ManagementWebChangeSet: true,
			},
		},
	}
	if err := srcConsole.execute(ctx, strings.Fields("show running-config")); err != nil {
		t.Fatal(err)
	}
	cfgFile := filepath.Join(t.TempDir(), "running.cfg")
	if err := os.WriteFile(cfgFile, exported.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}

	// 2. Preview and apply against a DIFFERENT exact-profile baseline (timeout=5).
	dst := &stubWebChangeSetDriver{
		stubManagementWebDriver: stubManagementWebDriver{
			id:  src.id,
			cfg: switches.ManagementWeb{IdleTimeoutMinutes: 5, MinIdleTimeoutMinutes: 1, MaxIdleTimeoutMinutes: 10000, DisableSupported: true},
		},
	}
	var out bytes.Buffer
	dstConsole := console{
		out: &out,
		device: &switches.Connection{
			Session: dst,
			Services: switches.Services{
				ManagementWebRead:      dst,
				ManagementWebWrite:     dst,
				ChangeSet:              dst,
				ManagementWebChangeSet: true,
			},
		},
	}
	if err := dstConsole.execute(ctx, []string{"copy", "client:" + cfgFile, "running-config", "--dry-run"}); err != nil {
		t.Fatalf("dry-run copy failed: %v\n%s", err, out.String())
	}
	if dst.cfg.IdleTimeoutMinutes != 5 || dst.writes != 0 {
		t.Fatalf("dry-run mutated target: timeout=%d writes=%d", dst.cfg.IdleTimeoutMinutes, dst.writes)
	}

	out.Reset()
	if err := dstConsole.execute(ctx, []string{"copy", "client:" + cfgFile, "running-config", "--apply"}); err != nil {
		t.Fatalf("apply copy failed: %v\n%s", err, out.String())
	}
	if dst.cfg.IdleTimeoutMinutes != 20 || dst.writes != 1 {
		t.Fatalf("after apply: timeout=%d writes=%d, want 20 / 1", dst.cfg.IdleTimeoutMinutes, dst.writes)
	}

	// 3. Reapply the exact same file: must be a clean no-op (zero additional writes).
	out.Reset()
	if err := dstConsole.execute(ctx, []string{"copy", "client:" + cfgFile, "running-config", "--apply"}); err != nil {
		t.Fatalf("noop reapply failed: %v\n%s", err, out.String())
	}
	if dst.writes != 1 {
		t.Fatalf("reapply wrote %d times, want 1 (no-op)", dst.writes)
	}
}
