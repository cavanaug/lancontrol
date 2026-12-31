// Package tplink implements the TP-Link Easy Smart web management protocol.
package tplink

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
	family       = "TP-Link Easy Smart"
	loginPath    = "/logon.cgi"
	logoutPath   = "/Logout.htm"
	identityPath = "/SystemInfoRpm.htm"
	portCount    = 8
	maxPage      = 2 << 20
)

var (
	sg108e = switches.Identity{
		Brand: "TP-Link", Model: "TL-SG108E", Hardware: "4.0", Firmware: "1.0.0 Build 20211021 Rel.58928",
	}
	loginForm    = regexp.MustCompile(`(?i)<form\s+id="form0"\s+method="post"\s+name="submitForm"\s+action="/logon\.cgi"\s*>`)
	consoleModel = regexp.MustCompile(`\bg_title\s*=\s*['"]TL-SG108E['"]\s*;`)
	loginSuccess = regexp.MustCompile(`\bvar\s+logonInfo\s*=\s*new\s+Array\(\s*0\s*,`)
)

type device struct {
	reads         readsnapshot.Cache
	origin        *url.URL
	client        *http.Client
	mac           string
	authenticated bool
	closeOnce     sync.Once
	credentials   switches.Credentials
}

func Connect(ctx context.Context, target string, allowHTTP bool, credentials switches.Credentials) (*switches.Connection, error) {
	origin, err := webmgmt.Origin(target, allowHTTP)
	if err != nil {
		return nil, err
	}
	client, err := webmgmt.Client(ctx, true)
	if err != nil {
		return nil, err
	}
	d := &device{origin: origin, client: client, credentials: credentials}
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
	page, err := d.request(probe, "/", nil)
	if err != nil {
		var status responseStatus
		if errors.As(err, &status) && status.code >= 300 && status.code < 500 {
			return nil, switches.ErrNoMatch
		}
		return nil, err
	}
	// The login form is emitted by the page's script, so it is not present
	// in the original DOM. A prior session from this IP can show the shell.
	loginPage := loginForm.Match(page) && bytes.Contains(page, []byte(`name="username"`)) &&
		bytes.Contains(page, []byte(`name="password"`)) && bytes.Contains(page, []byte("www.tp-link.com"))
	consolePage := consoleModel.Match(page) && bytes.Contains(page, []byte("name=topFrame src=Top.htm")) &&
		bytes.Contains(page, []byte("name=bottomLeftFrame src=Menu.htm"))
	if !loginPage && !consolePage {
		return nil, switches.ErrNoMatch
	}
	addr := peer.Load()
	if addr == nil {
		return nil, errors.New("could not identify the TP-Link web endpoint")
	}
	endpoint := addr.String()
	// The switch keys login and logout by source IP. Keep this session on
	// the exact endpoint that provided the fingerprint, even for DNS aliases.
	webmgmt.PinPeer(client, endpoint)
	username, password, err := credentials(true)
	if err != nil {
		return nil, err
	}
	if username == "" || password == "" {
		return nil, errors.New("TP-Link requires a username and password")
	}
	result, err := d.request(ctx, loginPath, url.Values{
		"username": {username}, "password": {password}, "logon": {"Login"},
	})
	if err != nil {
		return nil, err
	}
	if !loginSuccess.Match(result) {
		return nil, errors.New("TP-Link login did not establish an authenticated session")
	}
	d.authenticated = true

	d.mac, err = d.readIdentity(ctx)
	if err != nil {
		return nil, err
	}
	services := switches.Services{VLAN: d, PortVLAN: d, Status: d, LAG: d, Counters: d, ManagementIPv4Read: d, MirroringRead: d, Backup: d}
	if !webmgmt.VerifiedOnly(ctx) {
		services.IGMP, services.IGMPConfigRead, services.IGMPGroupsRead = d, d, d
		services.Loop, services.LoopConfigRead = d, d
		services.SystemInfoRead = d
	}
	if d.mac != "" {
		services.VLANWrite, services.VLANModeWrite, services.InterfaceWrite = d, d, d
		services.ManagementIPv4Plan, services.ManagementIPv4Write = d, d
		if !webmgmt.VerifiedOnly(ctx) {
			services.ChangeSet = d
			services.ConfigCopyWrites = switches.CopyVLAN | switches.CopyPortPVID | switches.CopyPortAdmin
			services.LoopConfigWrite = d
			services.CableTest = d
			services.MirroringWrite = d
		}
	}
	connected = true
	conn := &switches.Connection{
		Session: d, Family: family, Services: services,
		FirmwareFeatures: switches.FirmwareMirroring | switches.FirmwareQoS | switches.FirmwarePortQoS |
			switches.FirmwareStormControl | switches.FirmwareLAGConfig | switches.FirmwareIGMPConfig |
			switches.FirmwareLoopConfig | switches.FirmwareCableTest | switches.FirmwareStartupSave | switches.FirmwareReboot,
		FirmwareLimitations: switches.FirmwareNTP | switches.FirmwareSyslog | switches.FirmwareWebIdleTimeout,
	}
	conn.BindStagedEdits()
	return conn, nil
}

func (d *device) Identity() switches.Identity { return sg108e }

type identityData struct {
	Hardware []string `json:"hardwareStr"`
	Firmware []string `json:"firmwareStr"`
	MAC      []string `json:"macStr"`
}

func (d *device) readIdentity(ctx context.Context) (string, error) {
	var identity identityData
	if err := d.readData(ctx, identityPath, "info_ds", &identity); err != nil {
		return "", err
	}
	if err := identity.qualify(); err != nil {
		return "", err
	}
	if mac := identity.macAddress(); mac != nil {
		return mac.String(), nil
	}
	return "", nil
}

func (i identityData) qualify() error {
	if len(i.Hardware) != 1 || i.Hardware[0] != sg108e.Model+" "+sg108e.Hardware ||
		len(i.Firmware) != 1 {
		return fmt.Errorf("%w: TP-Link TL-SG108E authenticated hardware or firmware", switches.ErrUnsupported)
	}
	id := sg108e
	id.Firmware = i.Firmware[0]
	if err := id.CheckFirmware(); err != nil {
		return err
	}
	if id.Firmware != sg108e.Firmware {
		return fmt.Errorf("%w: TP-Link TL-SG108E authenticated firmware", switches.ErrUnsupported)
	}
	return nil
}

func (i identityData) macAddress() net.HardwareAddr {
	if len(i.MAC) == 1 {
		if mac, err := net.ParseMAC(i.MAC[0]); err == nil && len(mac) == 6 && mac[0]&1 == 0 && mac.String() != "00:00:00:00:00:00" {
			return mac
		}
	}
	return nil
}

func (d *device) SystemInfo(ctx context.Context) (switches.SystemInfo, error) {
	var summary struct {
		identityData
		Description []string `json:"descriStr"`
	}
	if err := d.readData(ctx, identityPath, "info_ds", &summary); err != nil {
		return switches.SystemInfo{}, err
	}
	if err := summary.qualify(); err != nil {
		return switches.SystemInfo{}, err
	}
	var info switches.SystemInfo
	if len(summary.Description) == 1 {
		info.Description = summary.Description[0]
	}
	if mac := summary.macAddress(); mac != nil {
		info.BaseMAC = mac.String()
	}
	return info, nil
}

func (d *device) Close() {
	d.closeOnce.Do(func() {
		defer d.reads.Invalidate()
		defer d.client.CloseIdleConnections()
		if d.authenticated {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_, _ = d.request(ctx, logoutPath, nil)
		}
	})
}

type responseStatus struct {
	path string
	code int
}

func (s responseStatus) Error() string {
	return fmt.Sprintf("TP-Link %s returned HTTP %d", s.path, s.code)
}

func (d *device) request(ctx context.Context, path string, form url.Values) ([]byte, error) {
	return d.exchange(ctx, path, "/", nil, form)
}

// applyForm invalidates affected projections even when the native request
// may have taken effect without acknowledgement. No tags means all groups.
func (d *device) applyForm(ctx context.Context, path, referer string, query url.Values, tags ...string) ([]byte, error) {
	defer d.reads.Invalidate(tags...)
	return d.exchange(ctx, path, referer, query, nil)
}

func (d *device) exchange(ctx context.Context, path, referer string, query, form url.Values) ([]byte, error) {
	method := http.MethodGet
	var body io.Reader
	if form != nil {
		method, body = http.MethodPost, strings.NewReader(form.Encode())
	}
	origin := d.origin.String()
	target := *d.origin
	target.Path, target.RawQuery = path, query.Encode()
	req, err := http.NewRequestWithContext(ctx, method, target.String(), body)
	if err != nil {
		return nil, fmt.Errorf("could not create TP-Link %s request", path)
	}
	req.Header.Set("Referer", origin+referer)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", origin)
	}
	client := d.client
	if path == cableStartCGI || path == mirrorEnableCGI || path == mirrorSourceCGI {
		client = webmgmt.SingleAttempt(client)
	}
	resp, err := webmgmt.Do(client, req, requestDescription(req.URL.Path))
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("TP-Link %s request failed", path)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		// Some form handlers redirect to their view. Verify through a separate
		// typed read rather than following a redirect from a write.
		if query != nil && (resp.StatusCode == http.StatusFound || resp.StatusCode == http.StatusSeeOther) {
			location, err := resp.Location()
			if err == nil && location.Scheme == target.Scheme && location.Host == target.Host &&
				location.User == nil && location.Path == referer && location.RawQuery == "" {
				return nil, nil
			}
		}
		return nil, responseStatus{path: path, code: resp.StatusCode}
	}
	page, err := io.ReadAll(io.LimitReader(resp.Body, maxPage+1))
	if err != nil || len(page) > maxPage {
		return nil, fmt.Errorf("could not read complete TP-Link %s page", path)
	}
	return page, nil
}

func requestDescription(path string) string {
	switch path {
	case "/":
		return "Probe TP-Link Easy Smart"
	case loginPath:
		return "Log in"
	case logoutPath:
		return "Log out"
	case identityPath:
		return "Identify device"
	case portPath:
		return "Read port status"
	case vlanPath:
		return "List VLANs"
	case pvidPath:
		return "Read PVIDs"
	case managementIPv4View:
		return "Read management IPv4"
	case "/VlanMtuRpm.htm":
		return "Read MTU VLAN"
	case "/VlanPortBasicRpm.htm":
		return "Read port VLANs"
	case "/PortStatisticsRpm.htm":
		return "Read port counters"
	case "/IgmpSnoopingRpm.htm":
		return "Read IGMP snooping"
	case "/LoopPreventionRpm.htm":
		return "Read loop detection"
	case mirrorPath:
		return "Read port mirroring"
	case cablePage:
		return "Read cable results"
	case backupPagePath:
		return "Prepare config backup"
	case cableStartCGI:
		return "Start cable test"
	case "/ip_setting.cgi":
		return "Apply management IPv4"
	case "/port_setting.cgi":
		return "Apply port config"
	case "/qvlanSet.cgi":
		return "Apply VLAN config"
	case "/vlanPvidSet.cgi":
		return "Apply PVIDs"
	case "/loop_prevention_set.cgi":
		return "Apply loop detection"
	case mirrorEnableCGI, mirrorSourceCGI:
		return "Apply port mirroring"
	default:
		return "Request Easy Smart route"
	}
}
