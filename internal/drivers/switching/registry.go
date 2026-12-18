// Package switching wires the built-in switch families and backup formats into switchctl.
package switching

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strings"

	"github.com/cavanaug/switchctl/internal/drivers/switching/hrui"
	"github.com/cavanaug/switchctl/internal/drivers/switching/netgear"
	"github.com/cavanaug/switchctl/internal/drivers/switching/netgearhtml"
	"github.com/cavanaug/switchctl/internal/drivers/switching/openwrt"
	"github.com/cavanaug/switchctl/internal/drivers/switching/sodola"
	"github.com/cavanaug/switchctl/internal/drivers/switching/tplink"
	"github.com/cavanaug/switchctl/internal/drivers/switching/tplinkeasymanaged"
	"github.com/cavanaug/switchctl/internal/drivers/switching/trendnetedge"
	"github.com/cavanaug/switchctl/internal/drivers/switching/trendnetrest"
	trendnet "github.com/cavanaug/switchctl/internal/drivers/switching/trendnetrpc"
	"github.com/cavanaug/switchctl/internal/switches"
	"github.com/cavanaug/switchctl/internal/transport/webmgmt"
)

type opener func(context.Context, string, bool, switches.Credentials) (*switches.Connection, error)

type familyRegistry []opener

var families = familyRegistry{
	hrui.Connect, tplink.Connect, tplinkeasymanaged.Connect, netgear.Connect, netgearhtml.Connect,
	trendnetrest.Connect, trendnetedge.Connect, connectTRENDnet,
}

func IsSSH(target string) bool {
	scheme, _, explicit := strings.Cut(target, "://")
	return explicit && strings.EqualFold(scheme, "ssh")
}

func RequiresPassword(target string) bool {
	return !IsSSH(target) && !isJetStreamFixture(target)
}

type Options struct {
	AllowHTTP      bool
	VerifiedOnly   bool
	CacheDiscovery bool
	OpenWrtSSH     switches.Credentials // Optional username source for automatically detected OpenWrt.
}

func Open(ctx context.Context, target string, options Options, credentials switches.Credentials) (*switches.Connection, error) {
	if options.VerifiedOnly {
		ctx = webmgmt.WithVerifiedOnly(ctx)
	}
	if isJetStreamFixture(target) {
		return openJetStreamFixture(ctx, target)
	}
	if IsSSH(target) {
		return openwrt.Connect(ctx, target, credentials)
	}
	if strings.HasPrefix(target, "telnet://") {
		return netgear.ConnectCLI(ctx, target, credentials)
	}
	if options.OpenWrtSSH == nil || options.AllowHTTP || strings.Contains(target, "://") {
		return families.openWeb(ctx, target, options, credentials)
	}
	loginRequested := false
	device, err := families.openWeb(ctx, target, options, func(usernameRequired bool) (string, string, error) {
		loginRequested = true
		return credentials(usernameRequired)
	})
	if !loginRequested && ctx.Err() == nil && (errors.Is(err, switches.ErrNoMatch) ||
		errors.Is(err, webmgmt.ErrProbeClosed) || errors.Is(err, webmgmt.ErrHTTPSCertificate)) {
		if sshTarget := openWrtSSHTarget(ctx, target); sshTarget != "" {
			return openwrt.Connect(ctx, sshTarget, options.OpenWrtSSH)
		}
	}
	return device, err
}

func (registry familyRegistry) openWeb(ctx context.Context, target string, options Options, credentials switches.Credentials) (*switches.Connection, error) {
	scheme, _, explicitScheme := strings.Cut(target, "://")
	allowHTTP := options.AllowHTTP
	if explicitScheme && strings.EqualFold(scheme, "http") {
		allowHTTP = true
	}
	origin, err := webmgmt.Origin(target, allowHTTP)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", switches.ErrInvalidRequest, err)
	}
	probeCtx := ctx
	probeCredentials := credentials
	cachePath := ""
	_, literalIPErr := netip.ParseAddr(origin.Hostname())
	warm := false
	if options.CacheDiscovery && !allowHTTP && !explicitScheme && literalIPErr == nil {
		cachePath = fallbackCachePath(origin.Host)
		warm = cachedHTTPFallback(cachePath)
		if warm {
			var stop func()
			probeCtx, stop = webmgmt.WithQuickIPProbe(ctx)
			defer stop()
			probeCredentials = func(usernameRequired bool) (string, string, error) {
				stop()
				return credentials(usernameRequired)
			}
		}
	}
	device, err := registry.open(probeCtx, target, allowHTTP, probeCredentials)
	// Only a public HTTPS probe can request a retry. Honor explicit schemes.
	if !allowHTTP && !explicitScheme && errors.Is(err, webmgmt.ErrHTTPSUnavailable) {
		loginRequested := false
		device, err = registry.open(ctx, target, true, func(usernameRequired bool) (string, string, error) {
			loginRequested = true
			return credentials(usernameRequired)
		})
		if device != nil && err == nil {
			rememberHTTPFallback(cachePath)
		} else if warm && !loginRequested && ctx.Err() == nil {
			// A cached timeout is only a hint. If the previous HTTP
			// surface is gone, give HTTPS its full budget before failing.
			secure, secureErr := registry.open(ctx, target, false, credentials)
			if !errors.Is(secureErr, webmgmt.ErrHTTPSUnavailable) {
				device, err = secure, secureErr
				if device != nil && err == nil {
					forgetHTTPFallback(cachePath)
				}
			}
		}
	} else if device != nil && err == nil {
		forgetHTTPFallback(cachePath)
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
			if err == nil && device != nil && device.Draft && webmgmt.VerifiedOnly(ctx) {
				device.Close()
				return nil, fmt.Errorf("%w: --verified-only excludes draft profiles", switches.ErrUnsupported)
			}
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
