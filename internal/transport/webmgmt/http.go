// Package webmgmt provides the transport policy shared by web driver families.
package webmgmt

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

// ErrHTTPSUnavailable signals an HTTPS transport mismatch during a public login probe.
var ErrHTTPSUnavailable = errors.New("HTTPS connection unavailable")

// ErrHTTPSCertificate reports failed certificate verification without exposing
// the raw transport error. It must not trigger web authentication over HTTP.
var ErrHTTPSCertificate = errors.New("HTTPS certificate verification failed")

func IsCertificateError(err error) bool {
	var certificate *tls.CertificateVerificationError
	return errors.As(err, &certificate)
}

// ErrProbeClosed is a peer closing a public HTTP probe without an HTTP response.
var ErrProbeClosed = errors.New("connection closed during public login probe")

type quickIPProbeKey struct{}

// WithQuickIPProbe lets a previously reached HTTP device get a shorter public
// HTTPS TCP probe. Stop it before requesting credentials. DNS, TLS handshakes,
// and response timeouts keep their ordinary budgets.
func WithQuickIPProbe(ctx context.Context) (context.Context, func()) {
	var active atomic.Bool
	active.Store(true)
	return context.WithValue(ctx, quickIPProbeKey{}, &active), func() { active.Store(false) }
}

// CanTryHTTP distinguishes a missing HTTPS listener from a failed TLS handshake.
func CanTryHTTP(err error) bool {
	var dial *net.OpError
	return errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, http.ErrSchemeMismatch) ||
		(errors.As(err, &dial) && dial.Op == "dial" && dial.Addr != nil && dial.Timeout())
}

func Origin(target string, allowHTTP bool) (*url.URL, error) {
	if !strings.Contains(target, "://") {
		if address, err := netip.ParseAddr(target); err == nil && address.Is6() {
			target = "[" + target + "]"
		}
		scheme := "https"
		if allowHTTP {
			scheme = "http"
		}
		target = scheme + "://" + target
	}
	origin, err := url.Parse(target)
	if err != nil || origin.Hostname() == "" || origin.User != nil ||
		(origin.Path != "" && origin.Path != "/") || strings.ContainsAny(target, "?#") ||
		(origin.Scheme != "https" && origin.Scheme != "http") {
		return nil, errors.New("provide a hostname, IP address, or HTTP(S) origin")
	}
	if origin.Scheme == "http" && !allowHTTP {
		return nil, errors.New("plain HTTP requires --allow-http")
	}
	origin.Path = ""
	origin.RawPath = ""
	return origin, nil
}

// WithAddress keeps the authenticated origin's transport and port when a
// management address changes. The caller still verifies the device identity.
func WithAddress(origin *url.URL, address string) string {
	next := *origin
	next.Host = address
	if port := origin.Port(); port != "" {
		next.Host = net.JoinHostPort(address, port)
	}
	return next.String()
}

func Client(shortConnections bool) (*http.Client, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DisableKeepAlives = shortConnections
	dialer := net.Dialer{Timeout: 3 * time.Second, KeepAlive: 30 * time.Second}
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		probeDialer := dialer
		if active, ok := ctx.Value(quickIPProbeKey{}).(*atomic.Bool); ok && active.Load() {
			host, _, _ := net.SplitHostPort(address)
			if _, err := netip.ParseAddr(host); err == nil {
				probeDialer.Timeout = 500 * time.Millisecond
			}
		}
		return probeDialer.DialContext(ctx, network, address)
	}
	return &http.Client{
		Transport: transport,
		Jar:       jar,
		Timeout:   8 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, nil
}
