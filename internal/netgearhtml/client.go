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

	"github.com/cavanaug/switchctl/internal/switches"
	"github.com/cavanaug/switchctl/internal/webmgmt"
)

const (
	family       = "NETGEAR legacy HTML"
	loginPath    = "/base/cheetah_login.html"
	logoutPath   = "/base/status.html"
	identityPath = "/base/system/management/sysInfo.html"
	maxPage      = 2 << 20
)

var gs324t = switches.Identity{
	Brand: "NETGEAR", Model: "GS324T", Hardware: "not reported", Firmware: "1.0.0.43", Boot: "B1.0.0.5",
}

type device struct {
	origin        *url.URL
	client        *http.Client
	authenticated bool
	closeOnce     sync.Once
}

func Connect(ctx context.Context, target string, allowHTTP bool, credentials switches.Credentials) (*switches.Connection, error) {
	origin, err := webmgmt.Origin(target, allowHTTP)
	if err != nil {
		return nil, err
	}
	client, err := webmgmt.Client(false)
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
	page, err := d.page(ctx, "/", "", nil)
	if err != nil {
		var status responseStatus
		if errors.As(err, &status) && status.code >= 300 && status.code < 500 {
			return nil, switches.ErrNoMatch
		}
		return nil, err
	}
	login := page.Find(`form#login-form[action="/base/cheetah_login.html"]`)
	passwordField := login.Find(`input[name=pwd]`)
	fieldType, _ := passwordField.Attr("type")
	if strings.TrimSpace(page.Find("title").Text()) != "NETGEAR "+gs324t.Model ||
		!isPostForm(login) || passwordField.Length() != 1 || !strings.EqualFold(fieldType, "password") {
		return nil, switches.ErrNoMatch
	}
	token, err := csrfToken(login)
	if err != nil {
		return nil, err
	}
	_, password, err := credentials(false)
	if err != nil {
		return nil, err
	}
	if password == "" {
		return nil, errors.New("NETGEAR requires a password")
	}
	page, err = d.page(ctx, loginPath, "/", url.Values{
		"CSRFToken": {token}, "pwd": {password}, "err_flag": {"0"}, "err_msg": {""}, "submt": {""},
	})
	if err != nil {
		return nil, err
	}
	if page.Find(`iframe[name=maincontent]`).Length() != 1 || page.Find("form#login-form").Length() != 0 {
		return nil, errors.New("NETGEAR login did not establish an authenticated session")
	}
	d.authenticated = true
	page, err = d.page(ctx, identityPath, loginPath, nil)
	if err != nil {
		return nil, err
	}
	if !matchesIdentity(page) {
		return nil, fmt.Errorf("%w: NETGEAR GS324T authenticated model, firmware, or bootloader", switches.ErrUnsupported)
	}
	connected = true
	conn := &switches.Connection{
		Session: d, Family: family, Services: switches.Services{
			VLAN: d, PortVLAN: d, Status: d, Inventory: d, VLANWrite: d, InterfaceWrite: d,
			LLDP: d, Counters: d, STP: d, IGMP: d, MAC: d, ManagementIPv4Read: d,
		},
	}
	conn.BindStagedEdits()
	return conn, nil
}

func (d *device) Identity() switches.Identity { return gs324t }

func matchesIdentity(page *goquery.Document) bool {
	rows := 0
	matches := false
	page.Find("tr").Each(func(_ int, row *goquery.Selection) {
		header := row.ChildrenFiltered("td, th")
		if header.Length() != 3 || strings.TrimSpace(header.Eq(0).Text()) != "Model Name" ||
			strings.TrimSpace(header.Eq(1).Text()) != "Boot Version" ||
			strings.TrimSpace(header.Eq(2).Text()) != "Software Version" {
			return
		}
		rows++
		values := row.NextFiltered("tr").ChildrenFiltered("td, th")
		matches = values.Length() == 3 && strings.TrimSpace(values.Eq(0).Text()) == gs324t.Model &&
			strings.TrimSpace(values.Eq(1).Text()) == gs324t.Boot && strings.TrimSpace(values.Eq(2).Text()) == gs324t.Firmware
	})
	return rows == 1 && matches
}

func (d *device) Close() {
	d.closeOnce.Do(func() {
		defer d.client.CloseIdleConnections()
		if !d.authenticated {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		page, err := d.page(ctx, logoutPath, loginPath, nil)
		if err != nil {
			return
		}
		token, err := csrfToken(page.Find(`form[action="/base/status.html"]`))
		if err == nil {
			_, _ = d.page(ctx, logoutPath, logoutPath, url.Values{"CSRFToken": {token}, "sessionID": {""}})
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

func (d *device) page(ctx context.Context, path, referer string, form url.Values) (*goquery.Document, error) {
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
	res, err := d.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("NETGEAR %s request failed", path)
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
