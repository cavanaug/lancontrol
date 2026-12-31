package trendnetrest

import (
	"context"
	"errors"
	"fmt"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const cliAccessPath = "/api/system/settings/session/cli"

type cliAccessConfig struct {
	Timeout int  `json:"timeout"`
	SSH     bool `json:"sshEnable"`
	Telnet  bool `json:"telnetEnable"`
}

func (d *device) readCLIAccess(ctx context.Context) (cliAccessConfig, error) {
	var reply struct {
		Settings struct {
			Timeout *int  `json:"timeout"`
			SSH     *bool `json:"sshEnable"`
			Telnet  *bool `json:"telnetEnable"`
		} `json:"webConfs"`
	}
	if err := d.get(ctx, cliAccessPath, &reply); err != nil {
		return cliAccessConfig{}, err
	}
	row := reply.Settings
	if row.Timeout == nil || *row.Timeout < 0 || *row.Timeout > 10000 || row.SSH == nil || row.Telnet == nil {
		return cliAccessConfig{}, errors.New("TRENDnet CLI listener settings are incomplete or invalid")
	}
	return cliAccessConfig{Timeout: *row.Timeout, SSH: *row.SSH, Telnet: *row.Telnet}, nil
}

func (d *device) mutateCLIAccess(ctx context.Context, req switches.Mutation, apply bool) (switches.Result, error) {
	if !d.hasStockLayer2Reads() || !d.layer2DraftWrites || d.mac == "" {
		return switches.Result{}, switches.ErrUnsupported
	}
	ssh := req.Resource == "ssh_cli"
	intent := req.TelnetCLI
	if ssh {
		intent = req.SSHCLI
	}
	if req.Action != "update" || intent == nil || intent.Enabled == nil {
		return switches.Result{}, switches.ErrInvalidRequest
	}
	if apply {
		lock, err := lockApply(d.mac)
		if err != nil {
			return switches.Result{}, err
		}
		defer lock.Close()
	}
	if err := d.checkWriteIdentity(ctx); err != nil {
		return switches.Result{}, err
	}
	before, err := d.readCLIAccess(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	after := before
	prior, field := before.Telnet, "telnetEnable"
	if ssh {
		prior, field = before.SSH, "sshEnable"
		after.SSH = *intent.Enabled
	} else {
		after.Telnet = *intent.Enabled
	}
	result := switches.Result{
		Changed: before != after,
		Before:  switches.CLIAccess{Enabled: prior},
		After:   switches.CLIAccess{Enabled: *intent.Enabled},
	}
	if !apply || !result.Changed {
		return result, nil
	}
	var payload any = after
	if d.profile.is7124Stock() {
		// The 7124 stock UI has individual SSH and Telnet apply forms.
		payload = map[string]bool{field: *intent.Enabled}
	}
	if err := d.patchConfig(ctx, cliAccessPath, payload); err != nil {
		return switches.Result{}, err
	}
	actual, err := d.readCLIAccess(ctx)
	if err != nil || actual != after {
		return switches.Result{}, fmt.Errorf("%w: could not verify TRENDnet CLI listener settings", switches.ErrApplyUncertain)
	}
	return result, nil
}
