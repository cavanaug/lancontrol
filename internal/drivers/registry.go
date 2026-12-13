// Package drivers wires the built-in families and backup formats into switchctl.
package drivers

import (
	"context"
	"errors"
	"strings"

	"github.com/cavanaug/switchctl/internal/hrui"
	"github.com/cavanaug/switchctl/internal/netgear"
	"github.com/cavanaug/switchctl/internal/sodola"
	"github.com/cavanaug/switchctl/internal/switches"
)

type opener func(context.Context, string, bool, switches.Credentials) (*switches.Connection, error)

type familyRegistry []opener

var families = familyRegistry{hrui.Connect, netgear.Connect, connectTRENDnet}

func Open(ctx context.Context, target string, allowHTTP bool, credentials switches.Credentials) (*switches.Connection, error) {
	if strings.HasPrefix(target, "telnet://") {
		return netgear.ConnectCLI(ctx, target, credentials)
	}
	return families.open(ctx, target, allowHTTP, credentials)
}

func (registry familyRegistry) open(ctx context.Context, target string, allowHTTP bool, credentials switches.Credentials) (*switches.Connection, error) {
	for _, open := range registry {
		device, err := open(ctx, target, allowHTTP, credentials)
		if !errors.Is(err, switches.ErrNoMatch) {
			return device, err
		}
	}
	return nil, switches.ErrNoMatch
}

type BackupProfile struct {
	Identity switches.Identity
	Size     int
	Decode   func([]byte) ([]switches.VLAN, []switches.PortVLAN, error)
}

var backups = []BackupProfile{{
	Identity: switches.Identity{Brand: "SODOLA", Model: sodola.Model, Hardware: sodola.Hardware, Firmware: sodola.Firmware},
	Size:     sodola.BackupSize,
	Decode:   sodola.DecodeBackup,
}}

func Backup(model string) (BackupProfile, error) {
	var result BackupProfile
	for _, profile := range backups {
		if strings.EqualFold(model, profile.Identity.Model) {
			if result.Decode != nil {
				return BackupProfile{}, errors.New("ambiguous backup format for this model")
			}
			result = profile
		}
	}
	if result.Decode == nil {
		return BackupProfile{}, errors.New("backup decoding is not implemented for this model")
	}
	return result, nil
}
