package webmgmt

import (
	"crypto/tls"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cavanaug/switchctl/internal/debuglog"
)

// The embedded transport also supplies CloseIdleConnections to http.Client.
type loggedTransport struct {
	*http.Transport
	logger *debuglog.Logger
}

func (t *loggedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	start := time.Now()
	if t.logger.Enabled(3) {
		req = req.WithContext(httptrace.WithClientTrace(req.Context(), t.trace(req.URL)))
	}
	res, err := t.Transport.RoundTrip(req)
	elapsed := time.Since(start).Round(time.Microsecond)
	target := requestLogURL(req.URL)
	if err != nil {
		outcome := debuglog.Outcome(err)
		if IsCertificateError(err) {
			outcome = "certificate_verification_failed"
		}
		if t.logger.Enabled(2) {
			t.logger.Printf(2, "http %-4s %s outcome=%s elapsed=%s", req.Method, target, outcome, elapsed)
		} else {
			t.logger.Printf(1, "http target=%s outcome=%s elapsed=%s", debuglog.Origin(req.URL), outcome, elapsed)
		}
		return res, err
	}
	t.logger.Printf(2, "http %-4s %s status=%d elapsed=%s", req.Method, target, res.StatusCode, elapsed)
	if t.logger.Enabled(3) && res.StatusCode >= 300 && res.StatusCode < 400 {
		if destination, err := res.Location(); err == nil && (destination.Scheme == "http" || destination.Scheme == "https") {
			// Any part of the device's Location can include sensitive data.
			offOrigin := destination.Scheme != req.URL.Scheme || !strings.EqualFold(destination.Host, req.URL.Host)
			t.logger.Printf(3, "http redirect status=%d target=%s off_origin=%t", res.StatusCode, target, offOrigin)
		}
	}
	return res, err
}

var nativeCommand = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,63}$`)

func requestLogURL(target *url.URL) string {
	safe := url.URL{Scheme: target.Scheme, Host: target.Host, Path: target.Path, RawPath: target.RawPath}
	if strings.HasPrefix(target.Path, "/backup/") {
		// TRENDnet REST supplies the filename in its backup response.
		safe.Path, safe.RawPath = "/backup/[filename]", ""
	}
	// These routes take a fixed NETGEAR command name, not a credential or a
	// request field. Other vendors encode authentication and settings in URLs.
	if target.Path == "/cgi/get.cgi" || target.Path == "/cgi/set.cgi" {
		if cmd := target.Query()["cmd"]; len(cmd) == 1 && nativeCommand.MatchString(cmd[0]) {
			safe.RawQuery = "cmd=" + cmd[0]
		}
	}
	return safe.String()
}

func (t *loggedTransport) trace(target *url.URL) *httptrace.ClientTrace {
	origin := debuglog.Origin(target)
	var mu sync.Mutex
	starts := make(map[string]time.Time)
	var acquisitions, writes atomic.Uint32
	begin := func(key string) {
		mu.Lock()
		starts[key] = time.Now()
		mu.Unlock()
	}
	done := func(phase, key, peer string, err error) {
		mu.Lock()
		start := starts[key]
		delete(starts, key)
		mu.Unlock()
		if !start.IsZero() {
			t.logger.Printf(3, "http target=%s phase=%s peer=%q outcome=%s elapsed=%s",
				origin, phase, peer, debuglog.Outcome(err), time.Since(start).Round(time.Microsecond))
		}
	}
	return &httptrace.ClientTrace{
		DNSStart: func(httptrace.DNSStartInfo) { begin("dns") },
		DNSDone:  func(info httptrace.DNSDoneInfo) { done("dns", "dns", "", info.Err) },
		ConnectStart: func(network, address string) {
			begin(network + " " + address)
		},
		ConnectDone: func(network, address string, err error) {
			done("tcp", network+" "+address, address, err)
		},
		TLSHandshakeStart: func() { begin("tls") },
		TLSHandshakeDone:  func(_ tls.ConnectionState, err error) { done("tls", "tls", "", err) },
		GetConn: func(string) {
			if count := acquisitions.Add(1); count > 1 {
				t.logger.Printf(3, "http target=%s phase=connection_acquire retry=%d", origin, count-1)
			}
		},
		GotConn: func(info httptrace.GotConnInfo) {
			t.logger.Printf(3, "http target=%s connection_reused=%t", origin, info.Reused)
		},
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if count := writes.Add(1); count > 1 {
				t.logger.Printf(3, "http target=%s phase=request_write retry=%d outcome=%s", origin, count-1, debuglog.Outcome(info.Err))
			}
		},
	}
}
