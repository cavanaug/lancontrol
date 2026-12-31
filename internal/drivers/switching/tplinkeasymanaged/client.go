package tplinkeasymanaged

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const (
	loginPath  = "/logon.cgi"
	logoutPath = "/logout.cgi"
	cookieName = "Cookies"
)

var (
	loginForm   = regexp.MustCompile(`(?i)<form\s+id="form0"\s+method="post"\s+name="submitForm"\s+action="logon\.cgi"\s*>`)
	loginResult = regexp.MustCompile(`(?i)<script>\s*var\s+allow\s*=\s*([0-9]+)\s*;\s*</script>`)
)

type device struct {
	profile             profile
	snapshots           readsnapshot.Cache
	mac                 string
	origin              *url.URL
	client              *http.Client
	session             bool
	logoutCookieInQuery bool
	close               sync.Once
	igmpRead            sync.Mutex
}

func Connect(ctx context.Context, target string, allowHTTP bool, credentials switches.Credentials) (*switches.Connection, error) {
	if webmgmt.VerifiedOnly(ctx) {
		return nil, switches.ErrNoMatch
	}
	origin, err := webmgmt.Origin(target, allowHTTP)
	if err != nil {
		return nil, err
	}
	// Native mutations use GET. A fresh connection per request avoids an
	// automatic replay after a stale idle socket when sending a mutation.
	client, err := webmgmt.Client(ctx, true)
	if err != nil {
		return nil, err
	}
	d := &device{origin: origin, client: client}
	connected := false
	defer func() {
		if !connected {
			d.Close()
		}
	}()
	var peer atomic.Pointer[net.TCPAddr]
	probe := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) {
			if addr, ok := info.Conn.RemoteAddr().(*net.TCPAddr); ok {
				peer.Store(addr)
			}
		},
	})
	page, err := d.exchange(probe, "/", "", nil, nil)
	if err != nil {
		var status httpStatus
		if errors.As(err, &status) && status >= 300 && status < 500 {
			return nil, switches.ErrNoMatch
		}
		if errors.Is(err, io.EOF) {
			return nil, webmgmt.ErrProbeClosed
		}
		if origin.Scheme == "https" && webmgmt.CanTryHTTP(err) {
			return nil, webmgmt.ErrHTTPSUnavailable
		}
		return nil, err
	}
	omada, matched := loginFingerprint(page)
	if !matched {
		return nil, switches.ErrNoMatch
	}
	if omada && origin.Scheme != "https" {
		// These revisions use a distinct browser RSA handshake over HTTP.
		return nil, fmt.Errorf("%w: this TP-Link Easy Managed login requires HTTPS", switches.ErrUnsupported)
	}
	address := peer.Load()
	if address == nil {
		return nil, errors.New("could not identify the TP-Link Easy Managed endpoint")
	}
	// Keep credentials and cookie traffic on the peer that served the
	// fingerprint. TLS still verifies the hostname in the original URL.
	webmgmt.PinPeer(client, address.String())
	user, password, err := credentials(true)
	if err != nil {
		return nil, err
	}
	if user == "" || password == "" {
		return nil, errors.New("TP-Link Easy Managed requires a username and password")
	}
	previous := d.cookie()
	page, err = d.exchange(ctx, loginPath, "/", nil, url.Values{
		"username": {user}, "password": {password}, "logon": {"Login"},
	})
	if err != nil {
		return nil, err
	}
	result := loginResult.FindAllSubmatch(page, -1)
	cookie := d.cookie()
	if len(result) != 1 || string(result[0][1]) != "1" || !bytes.Contains(page, []byte(`top.location.href="homepage.html"`)) ||
		cookie == nil || (previous != nil && previous.Value == cookie.Value) {
		return nil, errors.New("TP-Link Easy Managed login did not establish an authenticated cookie session")
	}
	d.session = true
	d.logoutCookieInQuery = !omada
	d.profile, d.mac, err = readIdentity(ctx, d.read)
	if err != nil {
		return nil, err
	}
	if omada != d.profile.omadaV2 {
		return nil, fmt.Errorf("%w: TP-Link Easy Managed login generation did not match the authenticated profile", switches.ErrUnsupported)
	}
	if _, err := d.profile.readState(ctx, d.read); err != nil {
		return nil, err
	}
	conn := &switches.Connection{
		Session: d, Family: family, Draft: true, LoginUsername: user,
		FirmwareFeatures:    switches.FirmwareMirroring | switches.FirmwareLoopConfig | switches.FirmwareCableTest,
		FirmwareLimitations: switches.FirmwareSyslog,
		Services: switches.Services{
			Inventory: d, VLAN: d, PortVLAN: d, Status: d, LAG: d, ManagementIPv4Read: d,
			Loop: d, LoopConfigRead: d, LoopPortsRead: d, IGMP: d, IGMPConfigRead: d, IGMPGroupsRead: d,
			MirroringRead: d, SystemInfoRead: d,
		},
	}
	if d.profile.omadaV2 {
		conn.IGMPFastLeaveRead = d
	}
	d.bindWrites(conn)
	if d.mac != "" {
		conn.CableTest = d
	}
	connected = true
	return conn, nil
}

func loginFingerprint(page []byte) (omada, matched bool) {
	if !loginForm.Match(page) || !bytes.Contains(page, []byte("logonInfo")) ||
		!bytes.Contains(page, []byte(`name="username"`)) || !bytes.Contains(page, []byte(`name="password"`)) {
		return false, false
	}
	if bytes.Contains(page, []byte(`id="displayPassword"`)) {
		return true, bytes.Contains(page, []byte("js/libs/jsencrypt.min.js")) &&
			bytes.Contains(page, []byte("www.omadanetworks.com"))
	}
	return false, bytes.Contains(page, []byte("js/index.88854d62.js")) &&
		bytes.Contains(page, []byte("www.tp-link.com"))
}

func (d *device) Identity() switches.Identity {
	return d.profile.identity()
}

func (d *device) SystemInfo(ctx context.Context) (switches.SystemInfo, error) {
	summary, err := readSummary(ctx, d.read)
	if err != nil {
		return switches.SystemInfo{}, err
	}
	p, err := summary.qualify()
	if err != nil {
		return switches.SystemInfo{}, err
	}
	if p != d.profile {
		return switches.SystemInfo{}, fmt.Errorf("%w: TP-Link Easy Managed authenticated profile changed", switches.ErrUnsupported)
	}
	return summary.systemInfo(), nil
}

func (d *device) cookie() *http.Cookie {
	for _, cookie := range d.client.Jar.Cookies(d.origin) {
		if cookie.Name == cookieName && cookie.Value != "" {
			return cookie
		}
	}
	return nil
}

func (d *device) Close() {
	d.close.Do(func() {
		d.snapshots.Invalidate()
		defer d.client.CloseIdleConnections()
		if cookie := d.cookie(); d.session && cookie != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			var query url.Values
			if d.logoutCookieInQuery {
				// The legacy form includes document.cookie; Omada's session cookie is HttpOnly.
				query = url.Values{cookieName: {cookie.Value}}
			}
			_, _ = d.exchange(ctx, logoutPath, "/homepage.html", query, nil)
		}
	})
}

type httpStatus int

func (s httpStatus) Error() string { return fmt.Sprintf("TP-Link Easy Managed returned HTTP %d", s) }

func (d *device) exchange(ctx context.Context, path, referer string, query, form url.Values) ([]byte, error) {
	// This family encodes its native set requests as parameterized GETs.
	// Plain page reads never supply query parameters or a form.
	if len(query) != 0 || form != nil {
		defer d.snapshots.Invalidate()
	}
	target := *d.origin
	target.Path, target.RawQuery = path, query.Encode()
	method := http.MethodGet
	var body io.Reader
	if form != nil {
		method, body = http.MethodPost, strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, target.String(), body)
	if err != nil {
		return nil, fmt.Errorf("could not create TP-Link Easy Managed request for %s", path)
	}
	if referer != "" {
		req.Header.Set("Referer", d.origin.String()+referer)
	}
	if form != nil {
		req.Header.Set("Origin", d.origin.String())
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	client := d.client
	if path == cableStartCGI || path == mirrorCGI {
		client = webmgmt.SingleAttempt(client)
	}
	resp, err := webmgmt.Do(client, req, requestDescription(req.URL.Path))
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if path == "/" {
			return nil, err
		}
		// Transport errors can contain the request URL, including logout's cookie.
		return nil, fmt.Errorf("TP-Link Easy Managed request for %s failed", path)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, httpStatus(resp.StatusCode)
	}
	return readPage(resp.Body, path)
}

func requestDescription(path string) string {
	switch path {
	case "/":
		return "Probe Easy Managed"
	case loginPath:
		return "Log in"
	case logoutPath:
		return "Log out"
	case "/" + infoPage:
		return "Identify device"
	case "/" + ipPage:
		return "Read management IPv4"
	case "/" + portPage:
		return "Read port config"
	case "/portCur.xml":
		return "Read port status"
	case "/" + vlanPage, "/vlanEntry.xml":
		return "List VLANs"
	case "/" + loopPage:
		return "Read loop detection"
	case "/cfg_STP_Config.html":
		return "Read STP"
	case "/" + igmpPage:
		return "Read IGMP snooping"
	case "/" + groupsPage:
		return "Read IGMP groups"
	case "/" + mirrorPage:
		return "Read port mirroring"
	case "/" + cableView:
		return "Prepare cable test"
	case "/cableCur.xml":
		return "Read cable results"
	case cableStartCGI:
		return "Start cable test"
	case "/port_setting.cgi":
		return "Apply port config"
	case "/qvlanSet.cgi":
		return "Apply VLAN config"
	case "/qvlanPvidSet.cgi":
		return "Apply PVIDs"
	case "/igmpSnooping.cgi":
		return "Apply IGMP snooping"
	case "/loop_prevention_set.cgi":
		return "Apply loop detection"
	case mirrorCGI:
		return "Apply port mirroring"
	default:
		return "Request Easy Managed page"
	}
}

func (d *device) read(ctx context.Context, page string) ([]byte, error) {
	body, err := d.exchange(ctx, "/"+page, "/homepage.html", nil, nil)
	var status httpStatus
	if errors.As(err, &status) && (status == http.StatusUnauthorized || status == http.StatusForbidden) {
		return nil, switches.ErrSessionExpired
	}
	if _, matched := loginFingerprint(body); matched {
		return nil, switches.ErrSessionExpired
	}
	return body, err
}

var currentSnapshot = readsnapshot.NewKey[*snapshot]("switch-inventory")

func (d *device) current(ctx context.Context) (*snapshot, error) {
	return readsnapshot.Get(ctx, &d.snapshots, currentSnapshot, 0, d.loadCurrent)
}

func (d *device) loadCurrent(ctx context.Context) (*snapshot, error) {
	current, err := d.profile.readState(ctx, d.read)
	if err != nil {
		return nil, err
	}
	return &snapshot{profile: d.profile, state: current}, nil
}

func (d *device) VLANs(ctx context.Context) ([]switches.VLAN, error) {
	current, err := d.current(ctx)
	if err != nil {
		return nil, err
	}
	return current.VLANs(ctx)
}

func (d *device) PortVLANs(ctx context.Context) ([]switches.PortVLAN, error) {
	current, err := d.current(ctx)
	if err != nil {
		return nil, err
	}
	return current.PortVLANs(ctx)
}

func (d *device) PortStatus(ctx context.Context) ([]switches.PortStatus, error) {
	current, err := d.current(ctx)
	if err != nil {
		return nil, err
	}
	return current.PortStatus(ctx)
}

func (d *device) LinkAggregation(ctx context.Context) ([]switches.LAG, error) {
	current, err := d.current(ctx)
	if err != nil {
		return nil, err
	}
	return current.LinkAggregation(ctx)
}

// LinkAggregationWithPortStatus uses one freshly read snapshot for both views.
func (d *device) LinkAggregationWithPortStatus(ctx context.Context) ([]switches.LAG, []switches.PortStatus, error) {
	current, err := d.current(ctx)
	if err != nil {
		return nil, nil, err
	}
	return current.linkAggregation(), current.portStatus(), nil
}

func (d *device) Inventory(ctx context.Context) (switches.Inventory, error) {
	current, err := d.current(ctx)
	if err != nil {
		return switches.Inventory{}, err
	}
	return current.Inventory(ctx)
}

func (d *device) ManagementIPv4(ctx context.Context) (switches.ManagementIPv4, error) {
	current, err := d.current(ctx)
	if err != nil {
		return switches.ManagementIPv4{}, err
	}
	return current.ManagementIPv4(ctx)
}
