package webmgmt

import (
	"crypto/tls"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cavanaug/lancontrol/internal/debuglog"
)

// The embedded transport also supplies CloseIdleConnections to http.Client.
type loggedTransport struct {
	*http.Transport
	logger *debuglog.Logger
}

func (t *loggedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	start := time.Now()
	protocol := req.URL.Scheme
	method := strings.ToLower(req.Method)
	description := debuglog.Description(req.Context(), "Device request")
	if t.logger.Enabled(3) {
		req = req.WithContext(httptrace.WithClientTrace(req.Context(), t.trace(protocol)))
	}
	res, err := t.Transport.RoundTrip(req)
	elapsed := time.Since(start).Round(time.Microsecond)
	route := requestLogURL(req.URL)
	if err != nil {
		outcome := debuglog.Outcome(err)
		if IsCertificateError(err) {
			outcome = "certificate_verification_failed"
		}
		t.logger.Transportf(1, debuglog.Error, protocol, method, description,
			"url=%s outcome=%s elapsed=%s", route, outcome, elapsed)
		return res, err
	}
	level, severity := 2, debuglog.Debug
	switch {
	case res.StatusCode >= http.StatusInternalServerError:
		level, severity = 1, debuglog.Error
	case res.StatusCode >= http.StatusBadRequest:
		level, severity = 1, debuglog.Warn
	}
	t.logger.Transportf(level, severity, protocol, method, description,
		"url=%s status=%d elapsed=%s", route, res.StatusCode, elapsed)
	if t.logger.Enabled(3) && res.StatusCode >= 300 && res.StatusCode < 400 {
		if destination, err := res.Location(); err == nil && (destination.Scheme == "http" || destination.Scheme == "https") {
			// Any part of the device's Location can include sensitive data.
			offOrigin := destination.Scheme != req.URL.Scheme || !strings.EqualFold(destination.Host, req.URL.Host)
			t.logger.Transportf(3, debuglog.Debug, protocol, "redirect", "Redirect",
				"status=%d url=%s off_origin=%t", res.StatusCode, route, offOrigin)
		}
	}
	return res, err
}

func requestLogURL(target *url.URL) string {
	safe := url.URL{Path: target.Path, RawPath: target.RawPath}
	for _, prefix := range []string{"/backup/", "/tmp_result/"} {
		if strings.HasPrefix(target.Path, prefix) {
			// The device supplies the filename for backups and cable-test results.
			safe.Path, safe.RawPath = prefix+"[filename]", ""
			break
		}
	}
	// Log only known selectors for the exact routes and values below.
	// Other query fields may include credentials or configuration values.
	switch target.Path {
	case "/cgi/get.cgi", "/cgi/set.cgi":
		if cmd := target.Query()["cmd"]; len(cmd) == 1 {
			switch cmd[0] {
			case "home_login", "home_home", "time_sntp":
				safe.RawQuery = "cmd=" + cmd[0]
			}
		}
	case "/switching/lag/trunk_cfg.html":
		if query, err := url.ParseQuery(target.RawQuery); err == nil {
			if slot := query["p"]; len(slot) == 1 && len(slot[0]) == 1 && slot[0][0] >= '1' && slot[0][0] <= '8' {
				safe.RawQuery = "p=" + slot[0]
			}
		}
	}
	return safe.RequestURI()
}

func (t *loggedTransport) trace(protocol string) *httptrace.ClientTrace {
	var mu sync.Mutex
	starts := make(map[string]time.Time)
	var acquisitions, writes atomic.Uint32
	begin := func(key string) {
		mu.Lock()
		starts[key] = time.Now()
		mu.Unlock()
	}
	done := func(phase, key string, err error) {
		mu.Lock()
		start := starts[key]
		delete(starts, key)
		mu.Unlock()
		if !start.IsZero() {
			t.logger.Transportf(4, debuglog.Debug, protocol, phase, "Network phase", "outcome=%s elapsed=%s",
				debuglog.Outcome(err), time.Since(start).Round(time.Microsecond))
		}
	}
	return &httptrace.ClientTrace{
		DNSStart: func(httptrace.DNSStartInfo) { begin("dns") },
		DNSDone:  func(info httptrace.DNSDoneInfo) { done("dns", "dns", info.Err) },
		ConnectStart: func(network, address string) {
			begin(network + " " + address)
		},
		ConnectDone: func(network, address string, err error) {
			done("tcp", network+" "+address, err)
		},
		TLSHandshakeStart: func() { begin("tls") },
		TLSHandshakeDone:  func(_ tls.ConnectionState, err error) { done("tls", "tls", err) },
		GetConn: func(string) {
			if count := acquisitions.Add(1); count > 1 {
				t.logger.Transportf(3, debuglog.Debug, protocol, "retry", "Retry connection", "phase=connection_acquire retry=%d", count-1)
			}
		},
		GotConn: func(info httptrace.GotConnInfo) {
			t.logger.Transportf(4, debuglog.Debug, protocol, "connection", "Use connection", "connection_reused=%t", info.Reused)
		},
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if count := writes.Add(1); count > 1 {
				t.logger.Transportf(3, debuglog.Debug, protocol, "retry", "Retry request", "phase=request_write retry=%d outcome=%s", count-1, debuglog.Outcome(info.Err))
			}
		},
	}
}
