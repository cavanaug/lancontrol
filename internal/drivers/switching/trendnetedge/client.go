// Package trendnetedge implements the TRENDnet EdgeSmart CGI and data-script
// protocol shipped on the TEG-S50ES and TEG-S80ES v1.0R, firmware 1.01.020.
package trendnetedge

import (
	"context"
	"crypto/md5" // The stock browser UI requires the hexadecimal MD5 of the password.
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const (
	family   = "TRENDnet EdgeSmart CGI"
	hardware = "V1.0R"
	firmware = "1.01.020"
	maxReply = 128 << 10
)

const (
	identityScript = "/DS/ConfigBlink.js"
	layoutScript   = "/DS/Const.js"
	systemScript   = "/DS/switch.js"
	portScript     = "/DS/Port.js"
	vlanScript     = "/DS/QVLAN.js"
)

var profiles = map[string]int{"TEG-S50ES": 5, "TEG-S80ES": 8}

type device struct {
	origin      *url.URL
	client      *http.Client
	identity    switches.Identity
	mac         string
	ports       int
	maxVLANs    int
	trunks      int
	credentials switches.Credentials

	mu       sync.Mutex // Keeps Close, coherent reads, and local mutations separate.
	loggedIn bool
	reads    readsnapshot.Cache
}

func Connect(ctx context.Context, target string, allowHTTP bool, credentials switches.Credentials) (*switches.Connection, error) {
	if webmgmt.VerifiedOnly(ctx) {
		return nil, switches.ErrNoMatch
	}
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
	model, err := d.probe(ctx)
	if err != nil {
		return nil, err
	}
	username, password, err := credentials(true)
	if err != nil {
		return nil, err
	}
	if err := d.login(ctx, username, password); err != nil {
		return nil, err
	}
	d.identity, d.mac, err = d.readIdentity(ctx)
	if err != nil {
		return nil, err
	}
	id := d.identity
	if id.Model == model {
		if err := id.CheckFirmware(); err != nil {
			return nil, err
		}
	}
	if id.Model != model || id.Hardware != hardware || id.Firmware != firmware {
		return nil, fmt.Errorf("%w: unqualified EdgeSmart model, hardware or firmware", switches.ErrUnsupported)
	}
	d.ports = profiles[model]
	if err := d.qualifyLayout(ctx); err != nil {
		return nil, err
	}

	connection := &switches.Connection{
		Session: d, Family: family, Draft: true, LoginUsername: username,
		// The shared stock menu exposes SNMP trap hosts but no syslog
		// collector configuration.
		FirmwareLimitations: switches.FirmwareNTP | switches.FirmwareSyslog,
		Services: switches.Services{
			VLAN: d, PortVLAN: d, Status: d, LAG: d, ConfiguredLAG: d, ManagementIPv4Read: d, ManagementIPv4Plan: d, VLANWrite: d, InterfaceWrite: d, ChangeSet: d,
			ConfigCopyWrites:    switches.CopyVLAN | switches.CopyPortPVID | switches.CopyPortAdmin,
			ManagementIPv4Write: d,
			CableTest:           d,
			Counters:            d, MAC: d, STP: d, Loop: d, LoopConfigRead: d, LoopPortsRead: d,
			IGMP: d, IGMPConfigRead: d, IGMPConfigWrite: d, IGMPGroupsRead: d, MirroringRead: d, MirroringWrite: d,
			MirroringRetainsConfig: true,
		},
	}
	if id.Boot == loopDetectionBoot {
		connection.LoopConfigWrite = d
	}
	connection.BindStagedEdits()
	connected = true
	return connection, nil
}

func (d *device) probe(ctx context.Context) (string, error) {
	page, err := d.request(ctx, http.MethodGet, "/login.html", nil)
	if err != nil {
		return "", probeError(err)
	}
	for _, marker := range []string{`"/DS/Const.js"`, `"/DS/ConfigBlink.js"`, `CryptoJS.MD5(`, `method='post'`, `action='/cgi/'+sCGI`, `submitForm(document.fmLog,"login.cgi")`} {
		if !strings.Contains(page, marker) {
			return "", switches.ErrNoMatch
		}
	}
	body, err := d.request(ctx, http.MethodGet, identityScript, nil)
	if err != nil {
		return "", probeError(err)
	}
	values, err := parseData(body)
	var info []string
	if err != nil || values.decode("g_SwitchInfo", &info) != nil || (len(info) != 2 && len(info) != 3) || profiles[info[0]] == 0 {
		return "", switches.ErrNoMatch
	}
	return info[0], nil
}

func probeError(err error) error {
	var status httpStatus
	switch {
	case webmgmt.CanTryHTTP(err):
		return fmt.Errorf("%w: %w", webmgmt.ErrHTTPSUnavailable, err)
	case errors.Is(err, io.EOF):
		return fmt.Errorf("%w: %w", webmgmt.ErrProbeClosed, err)
	case (errors.As(err, &status) && status < 500), errors.Is(err, errReplyTooLarge):
		return switches.ErrNoMatch
	default:
		return err
	}
}

// The firmware supplies script cookies rather than requiring evaluation of the
// login reply. Only the two exact stock cookie assignment forms are read.
var loginCookies = regexp.MustCompile(`<script>\s*document\.cookie='SessID=([0-9]{1,10});path=/';\s*document\.cookie='Gambit=([A-Za-z0-9._~-]{1,128});path=/';\s*</script>`)

func (d *device) login(ctx context.Context, username, password string) error {
	if username != "admin" {
		return fmt.Errorf("%w: the EdgeSmart browser login accepts only the admin account", switches.ErrInvalidRequest)
	}
	// A public probe must never contribute cookies to a successful login.
	for _, name := range []string{"SessID", "Gambit"} {
		d.client.Jar.SetCookies(d.origin, []*http.Cookie{{Name: name, Path: "/", MaxAge: -1}})
	}
	form := url.Values{"pass": {fmt.Sprintf("%x", md5.Sum([]byte(password)))}}
	body, err := d.request(ctx, http.MethodPost, "/cgi/login.cgi", form)
	if err != nil {
		return fmt.Errorf("EdgeSmart login failed: %w", err)
	}
	cookies := loginCookies.FindStringSubmatch(body)
	if cookies == nil {
		return errors.New("EdgeSmart login failed: no native session returned")
	}
	d.client.Jar.SetCookies(d.origin, []*http.Cookie{
		{Name: "SessID", Value: cookies[1], Path: "/"},
		{Name: "Gambit", Value: cookies[2], Path: "/"},
	})
	d.loggedIn = true
	page, err := d.request(ctx, http.MethodGet, "/", nil)
	if err != nil {
		return fmt.Errorf("EdgeSmart login could not confirm the native session: %w", err)
	}
	if !strings.Contains(page, `"/iss/treeitems.js"`) || !strings.Contains(page, `id="myframe"`) {
		return errors.New("EdgeSmart login did not open the native management page")
	}
	return nil
}

func (d *device) readIdentity(ctx context.Context) (switches.Identity, string, error) {
	values, err := d.script(ctx, identityScript)
	if err != nil {
		return switches.Identity{}, "", err
	}
	system, err := d.script(ctx, systemScript)
	if err != nil {
		return switches.Identity{}, "", err
	}
	var versions, deviceInfo []string
	if values.decode("g_SwitchInfo", &versions) != nil || (len(versions) != 2 && len(versions) != 3) ||
		system.decode("g_DeviceInfo", &deviceInfo) != nil || len(deviceInfo) != 3 {
		return switches.Identity{}, "", invalidData("device identity")
	}
	mac, err := net.ParseMAC(deviceInfo[2])
	if err != nil || len(mac) != 6 || mac[0]&1 != 0 || mac.String() == "00:00:00:00:00:00" {
		return switches.Identity{}, "", invalidData("device MAC")
	}
	id := switches.Identity{
		Brand: "TRENDnet", Model: versions[0], Hardware: strings.ToUpper(deviceInfo[0]), Firmware: versions[1],
	}
	if len(versions) == 3 {
		id.Boot = versions[2]
	}
	return id, mac.String(), nil
}

func (d *device) qualifyLayout(ctx context.Context) error {
	data, err := d.script(ctx, layoutScript)
	if err != nil {
		return err
	}
	ports, err := data.number("g_PortNum", d.ports, d.ports)
	if err != nil || ports != d.ports {
		return invalidData("profile port count")
	}
	if _, err := data.number("g_bPoE_Support", 0, 0); err != nil {
		return invalidData("profile port media")
	}
	if d.maxVLANs, err = data.number("g_MaxVlanNum", 1, 4094); err != nil {
		return err
	}
	if d.trunks, err = data.number("g_TrunkNum", 1, d.ports/2); err != nil {
		return err
	}
	_, _, err = d.readPorts(ctx)
	return err
}

func (d *device) Identity() switches.Identity { return d.identity }

func (d *device) Close() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.reads.Invalidate()
	defer d.client.CloseIdleConnections()
	if d.loggedIn {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_, _ = d.request(ctx, http.MethodPost, "/cgi/logout.cgi", url.Values{})
		d.loggedIn = false
	}
}

type httpStatus int

func (s httpStatus) Error() string { return fmt.Sprintf("HTTP %d", s) }

var errReplyTooLarge = errors.New("EdgeSmart response exceeds the size limit")

func (d *device) request(ctx context.Context, method, path string, form url.Values) (string, error) {
	endpoint := d.origin.ResolveReference(&url.URL{Path: path})
	var payload io.Reader
	if form != nil {
		payload = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint.String(), payload)
	if err != nil {
		return "", err
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if method == http.MethodPost {
		switch path {
		case "/cgi/login.cgi", "/cgi/logout.cgi", "/cgi/dft_sel_port.cgi", "/cgi/changePage.cgi":
			// Authentication and FDB navigation are not configuration changes.
		default:
			defer d.reads.Invalidate("switch-state")
		}
	}
	res, err := webmgmt.Do(d.client, req, requestDescription(req.URL.Path))
	if err != nil {
		return "", fmt.Errorf("EdgeSmart %s: %w", path, err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("EdgeSmart %s: %w", path, httpStatus(res.StatusCode))
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, maxReply+1))
	if err != nil {
		return "", fmt.Errorf("EdgeSmart %s: %w", path, err)
	}
	if len(body) > maxReply {
		return "", errReplyTooLarge
	}
	return string(body), nil
}

func requestDescription(path string) string {
	switch path {
	case "/login.html":
		return "Probe TRENDnet Edge"
	case "/cgi/login.cgi":
		return "Log in"
	case "/cgi/logout.cgi":
		return "Log out"
	case "/":
		return "Check login"
	case identityScript:
		return "Identify device"
	case layoutScript:
		return "Read port layout"
	case systemScript:
		return "Read system info"
	case portScript:
		return "Read port status"
	case vlanScript:
		return "List VLANs"
	case "/DS/PVLAN.js":
		return "Read PVIDs"
	case "/DS/AsyVlan.js":
		return "Read asymmetric VLAN"
	case "/DS/MgtVlan.js":
		return "Read management VLAN"
	case "/DS/SurvVlan.js":
		return "Read surveillance VLAN"
	case "/DS/VoiceVLAN.js":
		return "Read voice VLAN"
	case "/DS/Trunking.js":
		return "List LAGs"
	case "/DS/Statistics.js":
		return "Read port counters"
	case "/DS/STP.js":
		return "Read STP"
	case "/DS/STP_Port.js":
		return "Read STP ports"
	case "/DS/LBD.js":
		return "Read loop detection"
	case "/DS/IGMP.js":
		return "Read IGMP snooping"
	case igmpGroupsScript:
		return "Read IGMP groups"
	case "/DS/Mirror.js":
		return "Read port mirroring"
	case cableResultScript:
		return "Read cable results"
	case fdbScript:
		return "Read MAC table"
	case "/cgi/dft_sel_port.cgi":
		return "Select MAC table port"
	case "/cgi/changePage.cgi":
		return "Read more MAC entries"
	case "/cgi/CableDiag.cgi":
		return "Start cable test"
	case "/cgi/IGMPSNState.cgi":
		return "Apply IGMP snooping"
	case "/cgi/lbdpersys.cgi":
		return "Apply loop detection"
	case "/cgi/PortMirroring.cgi":
		return "Apply port mirroring"
	case "/cgi/q_vlan_add_edit.cgi":
		return "Apply VLAN"
	case "/cgi/q_vlan_del.cgi":
		return "Delete VLAN"
	case "/cgi/q_vlan_set_pvid.cgi":
		return "Apply PVIDs"
	case "/cgi/set_ip.cgi":
		return "Apply management IPv4"
	case "/cgi/set_port.cgi":
		return "Apply port config"
	default:
		return "Request TRENDnet route"
	}
}

func (d *device) script(ctx context.Context, path string) (dataScript, error) {
	if !d.loggedIn {
		return nil, errors.New("EdgeSmart session is closed")
	}
	body, err := d.request(ctx, http.MethodGet, path, nil)
	if status := httpStatus(0); errors.As(err, &status) && (status == 401 || status == 403) {
		return nil, switches.ErrSessionExpired
	}
	if err != nil {
		return nil, err
	}
	if strings.Contains(body, "top.location.href='/';") || strings.Contains(body, `name="fmLog"`) {
		return nil, switches.ErrSessionExpired
	}
	return parseData(body)
}
