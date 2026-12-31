package arubainstant

import (
	"context"
	"fmt"
	"regexp"

	"github.com/cavanaug/lancontrol/internal/switches"
)

var instantSystemNameToken = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,62}$`)

func (*AP) WritableSystemSettings() switches.SystemSetting { return switches.SystemName }

func (ap *AP) MutateSystemSettings(ctx context.Context, intent switches.SystemSettingsIntent, apply bool) (switches.Result, error) {
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	if intent.Fields() != switches.SystemName || !instantSystemNameToken.MatchString(*intent.Name) {
		return switches.Result{}, fmt.Errorf("%w: Aruba Instant supports a nonempty CLI-safe system name only", switches.ErrUnsupported)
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
	read := func() (string, error) {
		raw, err := ap.command(ctx, "Verify system name", instantSystemName)
		name, ok := parseInstantSystemName(raw)
		if err != nil || !ok || name == "" {
			return "", instantReadUnavailable("did not verify the existing system name")
		}
		return name, nil
	}
	before, err := read()
	if err != nil {
		return switches.Result{}, err
	}
	if prior := intent.Expected; prior != nil && (prior.Name == nil || *prior.Name != before) {
		return switches.Result{}, fmt.Errorf("%w: Aruba Instant system name changed; restage the edit", switches.ErrConflict)
	}
	name := *intent.Name
	result := switches.Result{
		Before: switches.SystemSettings{Name: &before}, After: switches.SystemSettings{Name: &name}, Changed: before != name,
	}
	if !apply || !result.Changed {
		return result, nil
	}
	current, err := ap.localInventory(ctx)
	if err != nil || current.address != local.address || ap.checkInstantPending(ctx, nil) != nil {
		return switches.Result{}, fmt.Errorf("%w: Aruba Instant identity or pending state changed", switches.ErrConflict)
	}
	uncertain := func() (switches.Result, error) {
		ap.ssh.Close()
		return switches.Result{}, fmt.Errorf("%w: Aruba Instant system-name delta or readback was not verified", switches.ErrApplyUncertain)
	}
	pending := []string{"name " + name}
	if err := ap.stageInstantWLAN(ctx, pending); err != nil {
		return uncertain()
	}
	staged, err := read()
	if err != nil || staged != before || ap.checkInstantPending(ctx, pending) != nil {
		return uncertain()
	}
	if err := ap.sendInstantWLANCommit(ctx); err != nil {
		return uncertain()
	}
	actual, err := read()
	current, identityErr := ap.localInventory(ctx)
	if err != nil || identityErr != nil || current.address != local.address || current.serial != local.serial || actual != name || ap.checkInstantPending(ctx, nil) != nil {
		return uncertain()
	}
	result.Verification = "running_system_name"
	return result, nil
}
