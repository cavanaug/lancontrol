// Package switching wires the built-in switch families into lanctl.
package switching

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/cavanaug/lancontrol/internal/debuglog"
	"github.com/cavanaug/lancontrol/internal/drivers/switching/grandstream"
	"github.com/cavanaug/lancontrol/internal/drivers/switching/hrui"
	"github.com/cavanaug/lancontrol/internal/drivers/switching/netgear"
	"github.com/cavanaug/lancontrol/internal/drivers/switching/netgearhtml"
	"github.com/cavanaug/lancontrol/internal/drivers/switching/openwrt"
	"github.com/cavanaug/lancontrol/internal/drivers/switching/tplink"
	"github.com/cavanaug/lancontrol/internal/drivers/switching/tplinkeasymanaged"
	"github.com/cavanaug/lancontrol/internal/drivers/switching/trendnetedge"
	"github.com/cavanaug/lancontrol/internal/drivers/switching/trendnetrest"
	"github.com/cavanaug/lancontrol/internal/drivers/switching/trendnetrpc"
	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

type opener func(context.Context, string, bool, switches.Credentials) (*switches.Connection, error)

type familyRegistry []opener

type webFamily int

const (
	hruiWeb webFamily = iota
	tplinkWeb
	tplinkEasyManagedWeb
	netgearWeb
	netgearHTMLWeb
	trendnetRESTWeb
	trendnetEdgeWeb
	grandstreamWeb
	trendnetRPCWeb
)

var families = familyRegistry{
	hruiWeb:              hrui.Connect,
	tplinkWeb:            tplink.Connect,
	tplinkEasyManagedWeb: tplinkeasymanaged.Connect,
	netgearWeb:           netgear.Connect,
	netgearHTMLWeb:       netgearhtml.Connect,
	trendnetRESTWeb:      trendnetrest.Connect,
	trendnetEdgeWeb:      trendnetedge.Connect,
	grandstreamWeb:       grandstream.Connect,
	trendnetRPCWeb:       connectTRENDnet,
}

// Exact model names from the registered web families' profiles. This table
// selects an opener; it does not admit an authenticated model or firmware.
// Leave a model out if its vendor/model pair alone cannot identify a family.
var modelFamilies = map[string]map[string]webFamily{
	"GRANDSTREAM": {
		"GWN7721P": grandstreamWeb,
	},
	"HORACO": {
		"ZX-SWTGW218AS": hruiWeb,
		"ZX-SWTG124AS":  hruiWeb,
	},
	"SODOLA": {
		"SL-SWTGW218AS": hruiWeb,
		"SL-SWTGW215AS": hruiWeb,
	},
	"TP-LINK": {
		"TL-SG108E":  tplinkWeb,
		"TL-SG205E":  tplinkEasyManagedWeb,
		"TL-SG205PE": tplinkEasyManagedWeb,
		"TL-SG208E":  tplinkEasyManagedWeb,
		"TL-SG208PE": tplinkEasyManagedWeb,
		"TL-SG216E":  tplinkEasyManagedWeb,
		"ES205G":     tplinkEasyManagedWeb,
		"ES208G":     tplinkEasyManagedWeb,
		"ES208GP":    tplinkEasyManagedWeb,
	},
	"NETGEAR": {
		"GS308T": netgearWeb,
		"GS324T": netgearHTMLWeb,
	},
	"TRENDNET": {
		"TEG-3102WS":      trendnetRESTWeb,
		"TEG-3524S":       trendnetRESTWeb,
		"TPE-3524S":       trendnetRESTWeb,
		"TPE-3524SF":      trendnetRESTWeb,
		"TPE-3102WS":      trendnetRESTWeb,
		"TEG-7124WS":      trendnetRESTWeb,
		"TPE-7124SBF":     trendnetRESTWeb,
		"TEG-S50ES":       trendnetEdgeWeb,
		"TEG-S80ES":       trendnetEdgeWeb,
		trendnetrpc.Model: trendnetRPCWeb,
		"TEG-3182WS":      trendnetRPCWeb,
		"TEG-082WS":       trendnetRPCWeb,
		"TEG-284WS":       trendnetRPCWeb,
		"TEG-524WS":       trendnetRPCWeb,
	},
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
	Vendor, Model  string               // Optional exact inventory model used to prefer a web family.
	OpenWrtSSH     switches.Credentials // Optional username source for automatically detected OpenWrt.
}

func Open(ctx context.Context, target string, options Options, credentials switches.Credentials) (*switches.Connection, error) {
	connection, sshTarget, err := Discover(ctx, target, options, credentials)
	if sshTarget == "" || err != nil {
		return connection, err
	}
	if options.VerifiedOnly {
		ctx = webmgmt.WithVerifiedOnly(ctx)
	}
	if !IsSSH(target) {
		credentials = options.OpenWrtSSH
	}
	return openSSH(ctx, sshTarget, credentials)
}

// Discover opens a recognized switch web or replay protocol, or returns the
// SSH origin to authenticate. A successful result contains exactly one of
// the connection and the SSH origin. It does not authenticate over SSH.
func Discover(ctx context.Context, target string, options Options, credentials switches.Credentials) (*switches.Connection, string, error) {
	if options.VerifiedOnly {
		ctx = webmgmt.WithVerifiedOnly(ctx)
	}
	if isJetStreamFixture(target) {
		connection, err := openJetStreamFixture(ctx, target)
		if logger := debuglog.FromContext(ctx); logger.Enabled(1) && err == nil {
			logger.Printf(1, "replay driver=%q%s outcome=ok", connection.Family, debugIdentity(connection).LogFields())
		}
		return connection, "", err
	}
	if IsSSH(target) {
		return nil, target, nil
	}
	if options.OpenWrtSSH == nil || options.AllowHTTP || strings.Contains(target, "://") {
		device, err := families.openWeb(ctx, target, options, credentials)
		return device, "", err
	}
	loginRequested := false
	device, err := families.openWeb(ctx, target, options, func(usernameRequired bool) (string, string, error) {
		loginRequested = true
		return credentials(usernameRequired)
	})
	if !loginRequested && ctx.Err() == nil && (errors.Is(err, switches.ErrNoMatch) ||
		errors.Is(err, webmgmt.ErrProbeClosed) || errors.Is(err, webmgmt.ErrHTTPSCertificate)) {
		if sshTarget := openWrtSSHTarget(ctx, target); sshTarget != "" {
			debuglog.FromContext(ctx).Transportf(3, debuglog.Debug, "ssh", "fallback", "Try SSH fallback", "from=web")
			return nil, sshTarget, nil
		}
	}
	return device, "", err
}

func openSSH(ctx context.Context, target string, credentials switches.Credentials) (*switches.Connection, error) {
	connection, err := openwrt.Connect(ctx, target, credentials)
	if debuglog.FromContext(ctx).Enabled(1) {
		debuglog.SSHQualification(ctx, "OpenWrt DSA", debugIdentity(connection), err)
	}
	return connection, err
}

func debugIdentity(connection *switches.Connection) debuglog.DeviceIdentity {
	if connection == nil || connection.Session == nil {
		return debuglog.DeviceIdentity{}
	}
	id := connection.Identity()
	return debuglog.DeviceIdentity{Vendor: id.Brand, Model: id.Model, Hardware: id.Hardware, Firmware: id.Firmware, Boot: id.Boot}
}

func (registry familyRegistry) openWeb(ctx context.Context, target string, options Options, credentials switches.Credentials) (connection *switches.Connection, err error) {
	scheme, _, explicitScheme := strings.Cut(target, "://")
	allowHTTP := options.AllowHTTP
	if explicitScheme && strings.EqualFold(scheme, "http") {
		allowHTTP = true
	}
	origin, err := webmgmt.Origin(target, allowHTTP)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", switches.ErrInvalidRequest, err)
	}
	open := registry.open
	preferred, known := modelFamilies[strings.ToUpper(strings.TrimSpace(options.Vendor))][strings.ToUpper(strings.TrimSpace(options.Model))]
	if known && int(preferred) < len(registry) {
		open = func(ctx context.Context, target string, allowHTTP bool, credentials switches.Credentials) (*switches.Connection, error) {
			if !explicitScheme && !allowHTTP && preferred != hruiWeb {
				if err := probeHTTPSForPreferredFamily(ctx, origin); err != nil {
					return nil, err
				}
			}
			return registry.openPreferred(ctx, target, allowHTTP, preferred, credentials)
		}
	}
	logger := debuglog.FromContext(ctx)
	if logger.Enabled(1) {
		start := time.Now()
		logger.Eventf(1, debuglog.Info, "", "Discover device", "")
		defer func() {
			elapsed := time.Since(start).Round(time.Microsecond)
			if err == nil && connection != nil {
				logger.Eventf(1, debuglog.Info, "", "Qualify device", "driver=%q%s outcome=ok elapsed=%s",
					connection.Family, debugIdentity(connection).LogFields(), elapsed)
			} else {
				outcome := debuglog.Outcome(err)
				if errors.Is(err, switches.ErrLoginRejected) {
					outcome = "login_rejected"
				}
				logger.Eventf(1, debuglog.Info, "", "Qualify device", "outcome=%s elapsed=%s", outcome, elapsed)
			}
		}()
	}
	loginRequested := false
	trackedCredentials := func(usernameRequired bool) (string, string, error) {
		loginRequested = true
		return credentials(usernameRequired)
	}
	probeCtx := ctx
	probeCredentials := switches.Credentials(trackedCredentials)
	cachePath := ""
	_, literalIPErr := netip.ParseAddr(origin.Hostname())
	warm := false
	if options.CacheDiscovery && !allowHTTP && !explicitScheme && literalIPErr == nil {
		cachePath = fallbackCachePath(origin.Host)
		warm = cachedHTTPFallback(cachePath)
		if warm {
			logger.Printf(3, "discovery using cached HTTP fallback hint")
			var stop func()
			probeCtx, stop = webmgmt.WithQuickIPProbe(ctx)
			defer stop()
			probeCredentials = func(usernameRequired bool) (string, string, error) {
				stop()
				return trackedCredentials(usernameRequired)
			}
		}
	}
	device, err := open(probeCtx, target, allowHTTP, probeCredentials)
	// Only a public HTTPS probe can request a retry. Honor explicit schemes.
	if !loginRequested && !allowHTTP && !explicitScheme && errors.Is(err, webmgmt.ErrHTTPSUnavailable) {
		logger.Transportf(3, debuglog.Warn, "http", "fallback", "Try HTTP fallback", "from=https")
		logger.Eventf(1, debuglog.Info, "", "Discover over HTTP", "")
		device, err = open(ctx, target, true, trackedCredentials)
		if device != nil && err == nil {
			rememberHTTPFallback(cachePath)
		} else if warm && !loginRequested && ctx.Err() == nil {
			// A cached timeout is only a hint. If the previous HTTP
			// surface is gone, give HTTPS its full budget before failing.
			logger.Printf(3, "discovery retry scheme=https after cached fallback")
			secure, secureErr := open(ctx, target, false, trackedCredentials)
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

// The cold registry's first HTTPS request is HRUI's public login path. Some
// later openers don't classify missing HTTPS listeners, so resolve the
// scheme with the same public request before probing a configured family.
// No response fields are used to select a driver.
func probeHTTPSForPreferredFamily(ctx context.Context, origin *url.URL) error {
	client, err := webmgmt.Client(ctx, true)
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin.String()+"/login.cgi", nil)
	if err != nil {
		return errors.New("could not create public HTTPS probe")
	}
	req.Header.Set("Referer", origin.String()+"/")
	resp, err := webmgmt.Do(client, req, "Probe login page")
	switch {
	case err == nil:
		resp.Body.Close()
		return nil
	case ctx.Err() != nil:
		return ctx.Err()
	case webmgmt.IsCertificateError(err):
		return webmgmt.ErrHTTPSCertificate
	case webmgmt.CanTryHTTP(err):
		return webmgmt.ErrHTTPSUnavailable
	default:
		return errors.New("public HTTPS probe failed")
	}
}

func (registry familyRegistry) openPreferred(ctx context.Context, target string, allowHTTP bool, preferred webFamily, credentials switches.Credentials) (*switches.Connection, error) {
	loginRequested := false
	device, err := registry[preferred](ctx, target, allowHTTP, func(usernameRequired bool) (string, string, error) {
		loginRequested = true
		return credentials(usernameRequired)
	})
	probeClosed := errors.Is(err, webmgmt.ErrProbeClosed)
	if !loginRequested && (errors.Is(err, switches.ErrNoMatch) || probeClosed) {
		remaining := slices.Concat(registry[:preferred], registry[preferred+1:])
		fallback, fallbackErr := remaining.open(ctx, target, allowHTTP, credentials)
		if probeClosed && errors.Is(fallbackErr, switches.ErrNoMatch) {
			return nil, err
		}
		return fallback, fallbackErr
	}
	return verifiedConnection(ctx, device, err)
}

func (registry familyRegistry) open(ctx context.Context, target string, allowHTTP bool, credentials switches.Credentials) (*switches.Connection, error) {
	var probeClosed error
	for _, open := range registry {
		loginRequested := false
		device, err := open(ctx, target, allowHTTP, func(usernameRequired bool) (string, string, error) {
			loginRequested = true
			return credentials(usernameRequired)
		})
		switch {
		case loginRequested:
			return verifiedConnection(ctx, device, err)
		case errors.Is(err, webmgmt.ErrProbeClosed):
			// Some embedded servers close the connection for an unfamiliar path.
			// Another family still needs a matching public fingerprint to log in.
			probeClosed = err
		case errors.Is(err, switches.ErrNoMatch):
		default:
			return verifiedConnection(ctx, device, err)
		}
	}
	if probeClosed != nil {
		return nil, probeClosed
	}
	return nil, switches.ErrNoMatch
}

func verifiedConnection(ctx context.Context, device *switches.Connection, err error) (*switches.Connection, error) {
	if err == nil && device != nil && device.Draft && webmgmt.VerifiedOnly(ctx) {
		device.Close()
		return nil, fmt.Errorf("%w: --verified-only excludes draft profiles", switches.ErrUnsupported)
	}
	return device, err
}
