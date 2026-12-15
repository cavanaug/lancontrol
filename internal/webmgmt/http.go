// Package webmgmt provides the transport policy shared by web driver families.
package webmgmt

import (
	"errors"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"
)

// ErrHTTPSUnavailable signals an HTTPS transport mismatch during a public login probe.
var ErrHTTPSUnavailable = errors.New("HTTPS connection unavailable")

// ErrProbeClosed is a peer closing a public HTTP probe without an HTTP response.
var ErrProbeClosed = errors.New("connection closed during public login probe")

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

func Client(shortConnections bool) (*http.Client, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DisableKeepAlives = shortConnections
	dialer := net.Dialer{Timeout: 3 * time.Second, KeepAlive: 30 * time.Second}
	transport.DialContext = dialer.DialContext
	return &http.Client{
		Transport: transport,
		Jar:       jar,
		Timeout:   8 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, nil
}
