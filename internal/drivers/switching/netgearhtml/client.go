// Package netgearhtml implements the legacy NETGEAR HTML management interface.
package netgearhtml

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/PuerkitoBio/goquery"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const (
	family       = "NETGEAR legacy HTML"
	loginPath    = "/base/cheetah_login.html"
	logoutPath   = "/base/status.html"
	identityPath = "/base/system/management/sysInfo.html"
	maxPage      = 2 << 20
)

var gs324t = switches.Identity{
	Brand: "NETGEAR", Model: "GS324T", Hardware: "not reported", Firmware: "1.0.0.43",
}

var errLoginNotEstablished = errors.New("NETGEAR login did not establish an authenticated session")

type device struct {
	snapshots     readsnapshot.Cache
	origin        *url.URL
	client        *http.Client
	identity      switches.Identity
	serial        string
	credentials   switches.Credentials
	rebootStatus  nativeRebootStatus
	rebootEnabled bool
	authenticated bool
	verifiedOnly  bool
	lagDraft      bool
	closeOnce     sync.Once
}

func Connect(ctx context.Context, target string, allowHTTP bool, credentials switches.Credentials) (*switches.Connection, error) {
	origin, err := webmgmt.Origin(target, allowHTTP)
	if err != nil {
		return nil, err
	}
	client, err := webmgmt.Client(ctx, false)
	if err != nil {
		return nil, err
	}
	d := &device{origin: origin, client: client}
	if err := d.authenticate(ctx, credentials); err != nil {
		d.Close()
		return nil, err
	}
	d.verifiedOnly = webmgmt.VerifiedOnly(ctx)
	d.lagDraft = !d.verifiedOnly
	conn := &switches.Connection{
		Session: d, Family: family, Services: switches.Services{
			VLAN: d, PortVLAN: d, Status: d, Inventory: d, VLANWrite: d, InterfaceWrite: d,
			LLDP: d, Counters: d, TrafficCounters: d, STP: d, IGMP: d, IGMPConfigRead: d, IGMPGroupsRead: d,
			MAC: d, ManagementIPv4Read: d, SystemInfoRead: d, NTPRead: d,
		},
	}
	if d.identity.Boot == rebootBootloader {
		conn.MirroringRead = d
		conn.SyslogRead = d
		if d.serial != "" {
			if d.verifiedOnly {
				conn.SyslogWriteError = syslogWriteVerificationRequired
			} else {
				conn.SyslogWrite = d
			}
		}
		conn.FirmwareFeatures = switches.FirmwareMirroring | switches.FirmwareQoS |
			switches.FirmwarePortQoS | switches.FirmwareDHCPSnooping | switches.FirmwareLLDPLocal |
			switches.FirmwareLLDPConfig | switches.FirmwareStormControl | switches.FirmwareSyslog |
			switches.FirmwareLAGConfig | switches.FirmwareIGMPConfig | switches.FirmwareImageBoot | switches.FirmwareLoopConfig |
			switches.FirmwareCableTest
		if !d.verifiedOnly && d.serial != "" {
			conn.CableTest = d
			conn.MirroringWrite = d
		}
	}
	if d.identity.Boot == keepAliveBoot {
		conn.Loop, conn.LoopConfigRead = d, d
		conn.LoopPortsRead = d
		if !d.verifiedOnly && d.serial != "" {
			conn.LoopConfigWrite = d
		}
	}
	if d.lagDraft {
		conn.Services.LAG = d
		conn.Services.InterfaceDescRead = d
		conn.Services.LogicalDescEdit = d
	}
	if d.supportsLogicalAccessVLAN(ctx) {
		conn.AccessVLANRead, conn.AccessVLANChangeSet = d, d
	}
	if !webmgmt.VerifiedOnly(ctx) {
		// This exact profile's multi-resource write path is fixture-qualified.
		conn.ChangeSet = d
		conn.ConfigCopyWrites = switches.CopyVLANMembership | switches.CopyPortPVID | switches.CopyPortDescription | switches.CopyPortAdmin
		if d.identity.Boot == ntpWriteBootloader {
			conn.NTPWrite = d
		}
	}
	conn.ManagementWebRead = d
	if d.serial != "" {
		conn.ManagementWebWrite = d
		if conn.ChangeSet != nil {
			conn.ManagementWebChangeSet = true
		}
	}
	if d.serial != "" && d.serial != "0" && d.rebootStatus.mac != "" && d.rebootStatus.hasUptime {
		d.credentials = credentials
		d.rebootEnabled = true
		conn.Reboot = d
	}
	if d.identity.Boot == managementIPv4WriteBootloader && d.serial != "" {
		d.credentials = credentials
		conn.ManagementIPv4Plan = d
		conn.ManagementIPv4Write = d
	}
	conn.BindStagedEdits()
	return conn, nil
}

func (d *device) authenticate(ctx context.Context, credentials switches.Credentials) error {
	page, err := d.page(ctx, "Probe NETGEAR HTML", "/", "", nil)
	if err != nil {
		var status responseStatus
		if errors.As(err, &status) && status.code >= 300 && status.code < 500 {
			return switches.ErrNoMatch
		}
		return err
	}
	login := page.Find(`form#login-form[action="/base/cheetah_login.html"]`)
	passwordField := login.Find(`input[name=pwd]`)
	fieldType, _ := passwordField.Attr("type")
	if strings.TrimSpace(page.Find("title").Text()) != "NETGEAR "+gs324t.Model ||
		!isPostForm(login) || passwordField.Length() != 1 || !strings.EqualFold(fieldType, "password") {
		return switches.ErrNoMatch
	}
	token, err := csrfToken(login)
	if err != nil {
		return err
	}
	_, password, err := credentials(false)
	if err != nil {
		return err
	}
	if password == "" {
		return errors.New("NETGEAR requires a password")
	}
	page, err = d.page(ctx, "Log in", loginPath, "/", url.Values{
		"CSRFToken": {token}, "pwd": {password}, "err_flag": {"0"}, "err_msg": {""}, "submt": {""},
	})
	if err != nil {
		return err
	}
	if page.Find(`iframe[name=maincontent]`).Length() != 1 || page.Find("form#login-form").Length() != 0 {
		return errLoginNotEstablished
	}
	d.authenticated = true
	page, err = d.page(ctx, "Identify device", identityPath, loginPath, nil)
	if err != nil {
		return err
	}
	id, ok := qualifiedIdentity(page)
	if !ok {
		return fmt.Errorf("%w: NETGEAR GS324T authenticated model or firmware", switches.ErrUnsupported)
	}
	d.identity = id
	d.serial = systemSerial(page)
	if id.Boot == rebootBootloader {
		d.rebootStatus = decodeRebootStatus(page)
	}
	return nil
}

func (d *device) Identity() switches.Identity { return d.identity }

func (d *device) SystemInfo(ctx context.Context) (switches.SystemInfo, error) {
	page, err := d.page(ctx, "Read system info", identityPath, loginPath, nil)
	if err != nil {
		return switches.SystemInfo{}, err
	}
	if _, ok := qualifiedIdentity(page); !ok {
		return switches.SystemInfo{}, fmt.Errorf("%w: NETGEAR authenticated identity changed", switches.ErrConflict)
	}
	return switches.SystemInfo{SerialNumber: systemSerial(page)}, nil
}

func systemSerial(page *goquery.Document) string {
	label := page.Find(`td[aid="1_10_1_left"]`)
	value := label.NextFiltered(`td[aid="1_10_1_right"]`)
	serial := strings.TrimSpace(value.Text())
	if label.Length() != 1 || strings.TrimSpace(label.Text()) != "Serial Number" || value.Length() != 1 ||
		len(serial) > 64 || strings.ContainsFunc(serial, func(r rune) bool {
		return !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9')
	}) {
		return ""
	}
	return serial
}

func qualifiedIdentity(page *goquery.Document) (switches.Identity, bool) {
	rows := 0
	var identity switches.Identity
	page.Find("tr").Each(func(_ int, row *goquery.Selection) {
		header := row.ChildrenFiltered("td, th")
		columns := header.Length()
		if (columns != 2 && columns != 3) || strings.TrimSpace(header.First().Text()) != "Model Name" ||
			strings.TrimSpace(header.Last().Text()) != "Software Version" {
			return
		}
		rows++
		values := row.NextFiltered("tr").ChildrenFiltered("td, th")
		if values.Length() != columns || strings.TrimSpace(values.First().Text()) != gs324t.Model ||
			strings.TrimSpace(values.Last().Text()) != gs324t.Firmware {
			return
		}
		identity = gs324t
		if columns == 3 && strings.TrimSpace(header.Eq(1).Text()) == "Boot Version" {
			identity.Boot = strings.TrimSpace(values.Eq(1).Text())
		}
	})
	return identity, rows == 1 && identity.Model != ""
}

func (d *device) Close() {
	d.closeOnce.Do(func() {
		defer d.snapshots.Invalidate()
		defer d.client.CloseIdleConnections()
		if !d.authenticated {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		page, err := d.page(ctx, "Read logout token", logoutPath, loginPath, nil)
		if err != nil {
			return
		}
		token, err := csrfToken(page.Find(`form[action="/base/status.html"]`))
		if err == nil {
			_, _ = d.page(ctx, "Log out", logoutPath, logoutPath, url.Values{"CSRFToken": {token}, "sessionID": {""}})
		}
	})
}

func isPostForm(form *goquery.Selection) bool {
	method, _ := form.Attr("method")
	return form.Length() == 1 && strings.EqualFold(method, "post")
}

func csrfToken(form *goquery.Selection) (string, error) {
	input := form.Find(`input[type=hidden][name=CSRFToken]`)
	if token, ok := input.Attr("value"); isPostForm(form) && input.Length() == 1 && ok && token != "" && len(token) <= 1024 {
		return token, nil
	}
	return "", errors.New("NETGEAR page did not provide a valid CSRF token")
}

type responseStatus struct {
	path string
	code int
}

func (s responseStatus) Error() string {
	return fmt.Sprintf("NETGEAR %s returned HTTP %d", s.path, s.code)
}

type requestFailed string

func (path requestFailed) Error() string {
	return fmt.Sprintf("NETGEAR %s request failed", string(path))
}

// postChange is for native changes, not the form POSTs used to select or
// paginate read-only tables. A failed acknowledgement still invalidates.
func (d *device) postChange(ctx context.Context, description, path, referer string, form url.Values) (*goquery.Document, error) {
	defer d.snapshots.Invalidate("configuration")
	return d.page(ctx, description, path, referer, form)
}

func (d *device) page(ctx context.Context, description, path, referer string, form url.Values) (*goquery.Document, error) {
	method := http.MethodGet
	var body io.Reader
	if form != nil {
		method, body = http.MethodPost, strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, d.origin.String()+path, body)
	if err != nil {
		return nil, fmt.Errorf("could not create NETGEAR %s request", path)
	}
	req.Header.Set("Accept-Language", "en")
	if referer != "" {
		req.Header.Set("Referer", d.origin.String()+referer)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", d.origin.String())
	}
	res, err := webmgmt.Do(d.client, req, description)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, requestFailed(path)
	}
	defer res.Body.Close()
	if path == logoutPath && method == http.MethodPost && res.StatusCode == http.StatusNoContent {
		return nil, nil
	}
	if res.StatusCode != http.StatusOK {
		return nil, responseStatus{path, res.StatusCode}
	}
	html, err := io.ReadAll(io.LimitReader(res.Body, maxPage+1))
	if err != nil || len(html) > maxPage {
		return nil, fmt.Errorf("could not read complete NETGEAR %s page", path)
	}
	return goquery.NewDocumentFromReader(bytes.NewReader(html))
}
