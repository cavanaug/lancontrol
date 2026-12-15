// Package drivers wires the built-in families and backup formats into switchctl.
package drivers

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/cavanaug/switchctl/internal/hrui"
	"github.com/cavanaug/switchctl/internal/netgear"
	"github.com/cavanaug/switchctl/internal/netgearhtml"
	"github.com/cavanaug/switchctl/internal/sodola"
	"github.com/cavanaug/switchctl/internal/switches"
	"github.com/cavanaug/switchctl/internal/tplink"
	"github.com/cavanaug/switchctl/internal/trendnetrest"
	"github.com/cavanaug/switchctl/internal/webmgmt"
	"github.com/cavanaug/switchctl/trendnet"
)

type opener func(context.Context, string, bool, switches.Credentials) (*switches.Connection, error)

type familyRegistry []opener

var families = familyRegistry{hrui.Connect, tplink.Connect, netgear.Connect, netgearhtml.Connect, trendnetrest.Connect, connectTRENDnet}

func Open(ctx context.Context, target string, allowHTTP bool, credentials switches.Credentials) (*switches.Connection, error) {
	if strings.HasPrefix(target, "telnet://") {
		return netgear.ConnectCLI(ctx, target, credentials)
	}
	scheme, _, explicitScheme := strings.Cut(target, "://")
	if explicitScheme && strings.EqualFold(scheme, "http") {
		allowHTTP = true
	}
	if _, err := webmgmt.Origin(target, allowHTTP); err != nil {
		return nil, fmt.Errorf("%w: %s", switches.ErrInvalidRequest, err)
	}
	device, err := families.open(ctx, target, allowHTTP, credentials)
	// Only a public HTTPS probe can request a retry. Honor explicit schemes.
	if !allowHTTP && !explicitScheme && errors.Is(err, webmgmt.ErrHTTPSUnavailable) {
		return families.open(ctx, target, true, credentials)
	}
	return device, err
}

func (registry familyRegistry) open(ctx context.Context, target string, allowHTTP bool, credentials switches.Credentials) (*switches.Connection, error) {
	var probeClosed error
	for _, open := range registry {
		device, err := open(ctx, target, allowHTTP, credentials)
		switch {
		case errors.Is(err, webmgmt.ErrProbeClosed):
			// Some embedded servers close the connection for an unfamiliar path.
			// Another family still needs a matching public fingerprint to log in.
			probeClosed = err
		case errors.Is(err, switches.ErrNoMatch):
		default:
			return device, err
		}
	}
	if probeClosed != nil {
		return nil, probeClosed
	}
	return nil, switches.ErrNoMatch
}

type BackupProfile struct {
	Identity switches.Identity
	Size     int
	Validate func([]byte) error
	Decode   func([]byte) ([]switches.VLAN, []switches.PortVLAN, error)
}

var backups = []BackupProfile{{
	Identity: switches.Identity{Brand: "SODOLA", Model: sodola.Model, Hardware: sodola.Hardware, Firmware: sodola.Firmware},
	Size:     sodola.BackupSize,
	Decode:   sodola.DecodeBackup,
}, {
	Identity: switches.Identity{Brand: "TRENDnet", Model: trendnet.Model, Firmware: trendnet.Firmware},
	Size:     trendnet.MaxStartupBackupBytes,
	Validate: trendnet.ValidateStartupBackup,
}}

func Backup(model string) (BackupProfile, error) {
	var result BackupProfile
	for _, profile := range backups {
		if strings.EqualFold(model, profile.Identity.Model) {
			if result.Size != 0 {
				return BackupProfile{}, errors.New("ambiguous backup format for this model")
			}
			result = profile
		}
	}
	if result.Size == 0 {
		return BackupProfile{}, errors.New("backup inspection is not implemented for this model")
	}
	return result, nil
}
