// Package hrui implements the older HRUI Smart-Web protocol.
package hrui

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync/atomic"

	"github.com/PuerkitoBio/goquery"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const (
	Family    = "HRUI Smart-Web v1"
	maxPage   = 2 << 20
	loginPath = "/login.cgi"
)

type Identity = switches.Identity

type Device struct {
	snapshots   readsnapshot.Cache
	client      *http.Client
	origin      *url.URL
	identity    Identity
	mac         string
	profile     *modelProfile
	credentials switches.Credentials
}

func Connect(ctx context.Context, target string, allowHTTP bool, credentials switches.Credentials) (*switches.Connection, error) {
	device, err := open(ctx, target, allowHTTP, credentials)
	if err != nil {
		return nil, err
	}
	connection := &switches.Connection{
		Session: device, Family: Family, Draft: device.profile.draft, Services: device.profile.services(device),
		FirmwareFeatures: device.profile.firmwareFeatures, FirmwareLimitations: device.profile.firmwareLimitations,
	}
	if device.identity == profiles[0].identity && device.mac != "" {
		connection.ManagementIPv4Plan, connection.ManagementIPv4Write = device, device
	}
	verifiedOnly := webmgmt.VerifiedOnly(ctx)
	if verifiedOnly {
		// The stock SODOLA batch is fixture-qualified; the single writers are independent.
		connection.ChangeSet = nil
		connection.ConfigCopyWrites = 0
	}
	if verifiedOnly || device.mac == "" {
		connection.Services.MirroringWrite = nil
		connection.Services.LoopConfigWrite = nil
		connection.Services.LoopModeWrite = false
	}
	return connection, nil
}

// Open identifies the login page before sending credentials, then checks the
// authenticated firmware and hardware versions before enabling the read commands.
func Open(ctx context.Context, target, username, password string, allowHTTP bool) (*Device, error) {
	return open(ctx, target, allowHTTP, func(bool) (string, string, error) {
		return username, password, nil
	})
}

func open(ctx context.Context, target string, allowHTTP bool, credentials switches.Credentials) (*Device, error) {
	origin, err := webmgmt.Origin(target, allowHTTP)
	if err != nil {
		return nil, err
	}
	// These switches use an embedded web server that expects short connections.
	client, err := webmgmt.Client(ctx, true)
	if err != nil {
		return nil, err
	}
	device := &Device{origin: origin, client: client, credentials: credentials}
	if err := device.login(ctx, credentials); err != nil {
		device.Close()
		return nil, err
	}
	return device, nil
}

func (d *Device) Identity() Identity { return d.identity }

func (d *Device) Close() {
	defer d.snapshots.Invalidate()
	d.client.CloseIdleConnections()
	d.client.Jar = nil
}

func (d *Device) RenewSession(ctx context.Context, credentials switches.Credentials) error {
	defer d.snapshots.Invalidate()
	fresh, err := open(readsnapshot.Bypass(ctx), d.origin.String(), true, credentials)
	if err != nil {
		return err
	}
	if fresh.identity != d.identity || d.mac == "" || fresh.mac != d.mac {
		fresh.Close()
		return fmt.Errorf("%w: could not verify the original %s identity", switches.ErrConflict, d.identity.Model)
	}
	d.Close()
	d.client = fresh.client
	return nil
}

func (d *Device) login(ctx context.Context, credentials switches.Credentials) error {
	var peer atomic.Pointer[net.TCPAddr]
	probe := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) {
			if addr, ok := info.Conn.RemoteAddr().(*net.TCPAddr); ok {
				peer.Store(addr)
			}
		},
	})
	page, err := d.request(probe, loginPath, "")
	if err != nil {
		var status requestStatus
		if errors.As(err, &status) && (status.code == http.StatusBadRequest || status.code == http.StatusNotFound || status.code == http.StatusMethodNotAllowed ||
			status.code == http.StatusUnauthorized || status.code == http.StatusForbidden ||
			(status.code >= 300 && status.code < 400)) {
			return switches.ErrNoMatch
		}
		return fmt.Errorf("read login page: %w", err)
	}
	login := page.Find("form[name='login'][method='post'][action='login.cgi'], form[name='login'][method='post'][action='/login.cgi']")
	title := strings.TrimSpace(page.Find("title").Text())
	if !recognizedTitle(title, false) || login.Length() != 1 ||
		login.Find("input[name='username']").Length() != 1 ||
		login.Find("input[name='password']").Length() != 1 ||
		login.Find("input[name='Response']").Length() != 1 {
		return switches.ErrNoMatch
	}
	verifiedOnly := webmgmt.VerifiedOnly(ctx)
	if verifiedOnly && !recognizedTitle(title, true) {
		return fmt.Errorf("%w: --verified-only excludes draft profiles", switches.ErrUnsupported)
	}

	endpoint := peer.Load()
	if endpoint == nil {
		return errors.New("could not identify the HRUI web endpoint")
	}
	// The switch needs short connections. Dial the fingerprinted peer for
	// login and subsequent requests without resolving the alias on each dial.
	webmgmt.PinPeer(d.client, endpoint.String())

	username, password, err := credentials(true)
	if err != nil {
		return err
	}
	if username == "" || password == "" {
		return errors.New("a username and password are required")
	}

	// Match the stock login form. The device expects this digest and field order.
	digest := md5.Sum([]byte(username + password))
	response := hex.EncodeToString(digest[:])
	d.client.Jar.SetCookies(d.origin, []*http.Cookie{{Name: "admin", Value: response, Path: "/"}})
	form := "username=" + url.QueryEscape(username) + "&password=" + url.QueryEscape(password) +
		"&language=EN&Response=" + response
	result, err := d.request(ctx, loginPath, form)
	if err != nil {
		return fmt.Errorf("switch login: %w", err)
	}
	if showsLogin(result) {
		return errors.New("switch rejected the login")
	}

	// Reading the root or login page again can reset the session. Verify
	// authentication using the actual system-info page instead.
	identity, mac, err := d.readSystemInfo(ctx)
	if err != nil {
		return err
	}
	d.profile, err = matchProfile(profiles, title, identity)
	if err != nil {
		return err
	}
	if verifiedOnly && d.profile.draft {
		return fmt.Errorf("%w: --verified-only excludes draft profiles", switches.ErrUnsupported)
	}
	if d.profile.draft {
		if mac == "" {
			return fmt.Errorf("%w: %s did not report a valid MAC address", switches.ErrUnsupported, identity.Model)
		}
		if _, err := d.PortVLANs(ctx); err != nil {
			return fmt.Errorf("%w: %s port VLAN layout: %w", switches.ErrUnsupported, identity.Model, err)
		}
	}
	d.identity = d.profile.identity
	d.mac = mac
	return nil
}

func (d *Device) readSystemInfo(ctx context.Context) (Identity, string, error) {
	info, err := d.readPage(ctx, "/info.cgi")
	if err != nil {
		return Identity{}, "", fmt.Errorf("read authenticated system information: %w", err)
	}
	return parseIdentity(info)
}

func (d *Device) readPage(ctx context.Context, path string) (*goquery.Document, error) {
	page, err := d.request(ctx, path, "")
	if err != nil {
		return nil, err
	}
	if showsLogin(page) {
		return nil, switches.ErrSessionExpired
	}
	return page, nil
}

func showsLogin(page *goquery.Document) bool {
	if page.Find("form[name='login'] input[name='password']").Length() != 0 {
		return true
	}
	for _, script := range page.Find("script").EachIter() {
		text := script.Text()
		if strings.Contains(text, `location.replace("/login.cgi")`) ||
			strings.Contains(text, `location.replace('/login.cgi')`) {
			return true
		}
	}
	return false
}

type requestStatus struct {
	method, path string
	code         int
}

func (s requestStatus) Error() string {
	return fmt.Sprintf("%s %s returned HTTP %d", s.method, s.path, s.code)
}

func (d *Device) request(ctx context.Context, path, form string) (*goquery.Document, error) {
	data, err := d.requestBytes(ctx, path, form, maxPage)
	if err != nil {
		return nil, err
	}
	page, err := goquery.NewDocumentFromReader(bytes.NewReader(data))
	if err != nil {
		return nil, errors.New("could not parse switch HTML")
	}
	return page, nil
}

func (d *Device) requestBytes(ctx context.Context, path, form string, limit int64) ([]byte, error) {
	method := http.MethodGet
	if form != "" {
		method = http.MethodPost
	}
	req, err := http.NewRequestWithContext(ctx, method, d.origin.String()+path, strings.NewReader(form))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Referer", d.origin.String()+"/")
	if form != "" {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		// A native write can affect the next read even if no valid reply arrives.
		defer d.snapshots.Invalidate("configuration")
	}
	resp, err := webmgmt.Do(d.client, req, requestDescription(req))
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if path == loginPath && method == http.MethodGet {
			if d.origin.Scheme == "https" {
				if webmgmt.IsCertificateError(err) {
					return nil, webmgmt.ErrHTTPSCertificate
				}
				if webmgmt.CanTryHTTP(err) {
					return nil, webmgmt.ErrHTTPSUnavailable
				}
			}
			if d.origin.Scheme == "http" && errors.Is(err, io.EOF) {
				return nil, webmgmt.ErrProbeClosed
			}
		}
		// Transport errors can contain remote response headers, including an
		// invalid redirect target. Never copy those strings to the console.
		return nil, fmt.Errorf("%s %s failed", method, path)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, requestStatus{method: method, path: path, code: resp.StatusCode}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("could not read response to %s %s", method, path)
	}
	if int64(len(data)) > limit {
		return nil, errors.New("switch response exceeds size limit")
	}
	return data, nil
}

func requestDescription(req *http.Request) string {
	query := req.URL.Query()
	page := query.Get("page")
	write := req.Method == http.MethodPost
	verb := "Read "
	if write {
		verb = "Apply "
	}
	switch req.URL.Path {
	case loginPath:
		if write {
			return "Log in"
		}
		return "Probe HRUI"
	case "/info.cgi":
		if page == "cable_diag" {
			if len(query) > 1 {
				return "Start cable test"
			}
			return "Read cable results"
		}
		return "Read system info"
	case managementIPv4Path:
		return verb + "management IPv4"
	case "/port.cgi":
		switch page {
		case "stats":
			return "Read port counters"
		case "mirroring":
			return verb + "port mirroring"
		case "delete_mirror":
			return "Delete mirror session"
		}
		if write {
			return "Apply port config"
		}
		return "Read port status"
	case "/vlan.cgi":
		switch page {
		case "getRmvVlanEntry":
			return "Delete VLAN"
		case "port_based":
			return verb + "port VLANs"
		}
		return verb + "VLAN config"
	case loopPath:
		switch page {
		case "stp_global":
			return "Read STP"
		case "stp_port":
			return "Read STP ports"
		}
		return verb + "loop detection"
	case "/mac.cgi":
		return "Read MAC table"
	case "/trunk.cgi":
		return "List LAGs"
	case "/igmp.cgi":
		return "Read IGMP"
	case "/config_back.cgi":
		return "Download configuration"
	default:
		return "Request HRUI route"
	}
}
