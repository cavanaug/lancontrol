package netgear

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/gofrs/flock"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const (
	telnetAccessCommand = "diag_remote"
	sshAccessCommand    = "access_ssh"
)

type cliAccessState struct {
	enabled                 bool
	port, timeout, sessions int
}

func (d *device) Mutate(ctx context.Context, request switches.Mutation, apply bool) (switches.Result, error) {
	if request.Resource == "syslog" {
		return d.mutateSyslog(ctx, request, apply)
	}
	if request.Resource == "interface" && request.Interface != nil && request.Interface.Isolated != nil {
		return switches.Result{}, switches.ErrUnsupported
	}
	return d.withConfigurationSession(ctx, apply, func(token string) (switches.Result, error) {
		switch request.Resource {
		case "vlan":
			return d.mutateVLAN(ctx, request, apply, token)
		case "interface":
			return d.mutateInterface(ctx, request, apply, token)
		case "telnet_cli":
			return d.mutateCLIAccess(ctx, telnetAccessCommand, request.Action, request.TelnetCLI, apply, token)
		case "ssh_cli":
			return d.mutateCLIAccess(ctx, sshAccessCommand, request.Action, request.SSHCLI, apply, token)
		case "boot_firmware":
			return d.mutateFirmwareBoot(ctx, request, apply, token)
		default:
			return switches.Result{}, switches.ErrUnsupported
		}
	})
}

func (d *device) withConfigurationSession(ctx context.Context, apply bool, run func(string) (switches.Result, error)) (switches.Result, error) {
	token, unlock, err := d.beginConfigurationSession(ctx, apply)
	if err != nil {
		return switches.Result{}, err
	}
	defer unlock()
	return run(token)
}

func (d *device) beginConfigurationSession(ctx context.Context, apply bool) (string, func(), error) {
	if strings.TrimSpace(d.serial) == "" {
		return "", nil, errors.New("NETGEAR did not report a serial number for configuration changes")
	}
	unlock := func() {}
	if apply {
		lock, err := lockDeviceWrite(d.serial)
		if err != nil {
			return "", nil, err
		}
		unlock = func() { lock.Unlock() }
		identity, err := d.readIdentity(ctx)
		if err != nil {
			unlock()
			return "", nil, err
		}
		if !d.profile.matches(identity) {
			unlock()
			return "", nil, fmt.Errorf("%w: NETGEAR identity changed", switches.ErrConflict)
		}
	}
	var home homeInfo
	if err := d.get(ctx, "home_home", &home); err != nil {
		unlock()
		return "", nil, err
	}
	if home.Model != d.profile.identity.Model || home.Serial != d.serial {
		unlock()
		return "", nil, fmt.Errorf("%w: NETGEAR identity changed", switches.ErrConflict)
	}
	return home.XSRF, unlock, nil
}

func (d *device) mutateCLIAccess(ctx context.Context, command, action string, setting *switches.CLIAccessIntent, apply bool, token string) (switches.Result, error) {
	if action != "update" || setting == nil || setting.Enabled == nil {
		return switches.Result{}, switches.ErrInvalidRequest
	}
	before, err := d.readCLIAccess(ctx, command)
	if err != nil {
		return switches.Result{}, err
	}
	desired := before
	desired.enabled = *setting.Enabled
	result := switches.Result{
		Changed: before != desired,
		Before:  switches.CLIAccess{Enabled: before.enabled},
		After:   switches.CLIAccess{Enabled: desired.enabled},
	}
	if !result.Changed {
		return result, nil
	}
	if !validFormToken(token) {
		return switches.Result{}, errors.New("NETGEAR did not issue a CLI access form token")
	}
	if !apply {
		return result, nil
	}
	if err := ctx.Err(); err != nil {
		return switches.Result{}, err
	}
	var ack struct{ Status string }
	writeErr := d.postForm(ctx, command, desired.form(command).Encode(), token, &ack)
	actual, readErr := d.readCLIAccess(ctx, command)
	if writeErr != nil || ack.Status != "ok" || readErr != nil || actual != desired {
		return switches.Result{}, fmt.Errorf("%w: could not verify NETGEAR CLI access settings", switches.ErrApplyUncertain)
	}
	return result, nil
}

func (d *device) readCLIAccess(ctx context.Context, command string) (cliAccessState, error) {
	if command == telnetAccessCommand {
		var row struct{ State *int }
		if err := d.get(ctx, command, &row); err != nil {
			return cliAccessState{}, err
		}
		if !enumValue(row.State, 2) {
			return cliAccessState{}, errors.New("invalid NETGEAR Telnet CLI state")
		}
		return cliAccessState{enabled: *row.State == 1}, nil
	}
	var row struct {
		Admin   *int
		Port    int
		Timeout int `json:"sessTo"`
		Limit   int `json:"maxSess"`
		Version int
	}
	if err := d.get(ctx, command, &row); err != nil {
		return cliAccessState{}, err
	}
	if !enumValue(row.Admin, 2) || row.Version != 2 ||
		(row.Port != 22 && (row.Port < 1025 || row.Port > 65535)) ||
		row.Timeout < 1 || row.Timeout > 60 || row.Limit < 1 || row.Limit > 4 {
		return cliAccessState{}, errors.New("invalid NETGEAR SSH CLI settings")
	}
	return cliAccessState{enabled: *row.Admin == 1, port: row.Port, timeout: row.Timeout, sessions: row.Limit}, nil
}

func (s cliAccessState) form(command string) url.Values {
	state := "0"
	if s.enabled {
		state = "1"
	}
	if command == telnetAccessCommand {
		return url.Values{"state": {state}}
	}
	return url.Values{
		"admin":   {state},
		"port":    {strconv.Itoa(s.port)},
		"sessTo":  {strconv.Itoa(s.timeout)},
		"maxSess": {strconv.Itoa(s.sessions)},
	}
}

func validFormToken(token string) bool {
	return strings.TrimSpace(token) != "" && token != "undefined"
}

func lockDeviceWrite(serial string) (*flock.Flock, error) {
	dir, err := switches.ApplyLockDir()
	if err != nil {
		return nil, fmt.Errorf("locate NETGEAR apply lock: %w", err)
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, fmt.Errorf("create NETGEAR apply lock directory: %w", err)
	}
	name := fmt.Sprintf("netgear-%x.lock", sha256.Sum256([]byte(serial)))
	lock := flock.New(filepath.Join(dir, name))
	locked, err := lock.TryLock()
	if err != nil {
		return nil, fmt.Errorf("take NETGEAR apply lock: %w", err)
	}
	if !locked {
		return nil, fmt.Errorf("%w: another local NETGEAR apply is in progress", switches.ErrConflict)
	}
	return lock, nil
}
