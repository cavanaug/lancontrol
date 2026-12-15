// Package trendnetrest implements the TRENDnet React web management protocol.
package trendnetrest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/cavanaug/switchctl/internal/switches"
	"github.com/cavanaug/switchctl/internal/webmgmt"
)

const (
	family           = "TRENDnet web REST"
	model            = "TEG-3102WS"
	writeBundle      = "/static/js/main.3a004a2c.chunk.js"
	stockWriteDigest = "f68d4e5ce170688cea6bd13757fb9ce47747b342c058a7395ffa1a20761156e0"

	physicalPorts = 10
	fiberPorts    = 2 // Ports 9–10; the preceding ports are copper.
	trunkPorts    = 8
	maxBody       = 2 << 20
)

type device struct {
	origin *url.URL
	client *http.Client

	mu      sync.RWMutex
	token   string
	writeUI bool
	mac     string
}

func Connect(ctx context.Context, target string, allowHTTP bool, credentials switches.Credentials) (*switches.Connection, error) {
	return connect(ctx, target, allowHTTP, credentials, stockWriteDigest)
}

func connect(ctx context.Context, target string, allowHTTP bool, credentials switches.Credentials, writeDigest string) (*switches.Connection, error) {
	origin, err := webmgmt.Origin(target, allowHTTP)
	if err != nil {
		return nil, err
	}
	client, err := webmgmt.Client(false)
	if err != nil {
		return nil, err
	}
	client.Jar = nil // The browser's REST session uses a bearer token.
	d := &device{origin: origin, client: client}
	connected := false
	defer func() {
		if !connected {
			d.Close()
		}
	}()
	if err := d.probe(ctx); err != nil {
		return nil, err
	}
	username, password, err := credentials(true)
	if err != nil {
		return nil, err
	}
	if err := d.login(ctx, username, password); err != nil {
		return nil, err
	}
	if err := d.qualify(ctx); err != nil {
		return nil, err
	}
	services := switches.Services{
		VLAN: d, PortVLAN: d, Status: d, Inventory: d,
		Counters: d, MAC: d, LLDP: d, STP: d, IGMP: d, Loop: d,
	}
	var capabilityErr error
	if d.writeUI {
		bundle, err := d.publicPage(ctx, writeBundle, maxBody)
		d.writeUI = err == nil && fmt.Sprintf("%x", sha256.Sum256(bundle)) == writeDigest
		if d.mac != "" && err != nil && !errors.Is(err, switches.ErrNoMatch) {
			capabilityErr = err
		}
		if d.writeUI {
			services.Backup = d
			if d.mac != "" {
				services.VLANWrite, services.InterfaceWrite = d, d
			}
		}
	}
	connected = true
	conn := &switches.Connection{
		Session: d, Family: family,
		Services: services, WriteCapabilityError: capabilityErr,
	}
	conn.BindStagedEdits()
	return conn, nil
}

func (d *device) probe(ctx context.Context) error {
	page, err := d.publicPage(ctx, "/", maxBody)
	if err != nil {
		return err
	}
	if !bytes.Contains(page, []byte(`href="/faviconTrendnet.ico"`)) ||
		!bytes.Contains(page, []byte(`id="app"`)) ||
		!bytes.Contains(page, []byte(`webpackJsonpswitch-new-gui`)) {
		return switches.ErrNoMatch
	}

	marker, err := d.publicPage(ctx, "/static/js/module_name.js", 256)
	if err != nil {
		return err
	}
	var info struct {
		Model string `json:"modelName"`
	}
	// The native UI treats this static, single-quoted marker as JSON.
	if json.Unmarshal(bytes.ReplaceAll(marker, []byte("'"), []byte(`"`)), &info) != nil || info.Model != model {
		return switches.ErrNoMatch
	}
	d.writeUI = bytes.Contains(page, []byte(`"`+writeBundle+`"`))
	return nil
}

func (d *device) publicPage(ctx context.Context, path string, limit int64) ([]byte, error) {
	reply, err := d.request(ctx, http.MethodGet, path, "", nil, limit)
	var status responseStatus
	if errors.Is(err, errResponseTooLarge) || (errors.As(err, &status) && status < 500) {
		return nil, switches.ErrNoMatch
	}
	return reply, err
}

func (d *device) login(ctx context.Context, username, password string) error {
	body, err := json.Marshal(struct {
		User     string `json:"user"`
		Password string `json:"password"`
	}{User: username, Password: password})
	if err != nil {
		return err
	}
	var reply struct {
		Token               string          `json:"token"`
		ForceChangePassword json.RawMessage `json:"forceChangePassword"`
	}
	if err := d.rest(ctx, http.MethodPatch, "/api/system/login", "", body, &reply); err != nil {
		return fmt.Errorf("TRENDnet login failed: %w", err)
	}
	if reply.Token == "" || len(reply.Token) > 4096 || strings.ContainsFunc(reply.Token, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-._~+/=", r))
	}) {
		return errors.New("TRENDnet login did not provide a valid session token")
	}
	d.token = reply.Token
	if len(reply.ForceChangePassword) != 0 {
		var force int
		if json.Unmarshal(reply.ForceChangePassword, &force) != nil {
			return errors.New("TRENDnet login returned an invalid first-login status")
		}
		if force != 0 {
			return fmt.Errorf("%w: TRENDnet requires first-login setup in the web UI", switches.ErrUnsupported)
		}
	}
	return nil
}

func (d *device) Identity() switches.Identity {
	return switches.Identity{Brand: "TRENDnet", Model: model, Hardware: "v1.0R", Firmware: "v1.00.16"}
}

func (d *device) qualifiedMAC(ctx context.Context) (string, error) {
	var reply struct {
		SystemInfo struct {
			Model    string `json:"modelName"`
			Hardware string `json:"hardwareVersion"`
			Firmware string `json:"firmwareVersion"`
			Protocol string `json:"protocolVersion"`
			Ports    int    `json:"totalPorts"`
			Fiber    int    `json:"fiberPortCount"`
			MAC      string `json:"macAddr"`
		} `json:"systemInfo"`
	}
	if err := d.get(ctx, "/api/system/status", &reply); err != nil {
		return "", err
	}
	info, want := reply.SystemInfo, d.Identity()
	if info.Model != want.Model || info.Hardware != want.Hardware || info.Firmware != want.Firmware ||
		info.Protocol != "v3.01.347" || info.Ports != physicalPorts || info.Fiber != fiberPorts {
		return "", fmt.Errorf("%w: unqualified TRENDnet model, revision, protocol, or port count", switches.ErrUnsupported)
	}
	mac, err := net.ParseMAC(info.MAC)
	if err != nil || len(mac) != 6 || mac[0]&1 != 0 || mac.String() == "00:00:00:00:00:00" {
		return "", nil
	}
	return mac.String(), nil
}

func (d *device) qualify(ctx context.Context) error {
	mac, err := d.qualifiedMAC(ctx)
	if err != nil {
		return err
	}
	d.mac = mac
	var layout struct {
		Ports []struct {
			Number int    `json:"portNo"`
			Media  string `json:"portMediaType"`
		} `json:"portProfile"`
	}
	if err := d.get(ctx, "/api/ports/portprofile", &layout); err != nil {
		return err
	}
	if len(layout.Ports) != physicalPorts {
		return fmt.Errorf("%w: unqualified TRENDnet port layout", switches.ErrUnsupported)
	}
	var seen [physicalPorts + 1]bool
	for _, port := range layout.Ports {
		media := "Copper"
		if port.Number > physicalPorts-fiberPorts {
			media = "Fiber"
		}
		if port.Number < 1 || port.Number > physicalPorts || seen[port.Number] || port.Media != media {
			return fmt.Errorf("%w: unqualified TRENDnet port layout", switches.ErrUnsupported)
		}
		seen[port.Number] = true
	}
	return nil
}

func (d *device) Close() {
	d.mu.Lock()
	defer d.mu.Unlock()
	defer d.client.CloseIdleConnections()
	if d.token != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = d.rest(ctx, http.MethodPatch, "/api/system/logout", d.token, nil, nil)
		d.token = ""
	}
}

func (d *device) get(ctx context.Context, path string, out any) error {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.token == "" {
		return errors.New("TRENDnet session is closed")
	}
	return d.rest(ctx, http.MethodGet, path, d.token, nil, out)
}

func (d *device) rest(ctx context.Context, method, path, token string, body []byte, out any) error {
	data, err := d.request(ctx, method, path, token, body, maxBody)
	if err != nil {
		return err
	}
	var envelope struct {
		Result json.RawMessage `json:"restful_res"`
	}
	var meta struct {
		Code *int `json:"errCode"`
	}
	if json.Unmarshal(data, &envelope) != nil || json.Unmarshal(envelope.Result, &meta) != nil || meta.Code == nil {
		return fmt.Errorf("TRENDnet %s returned an invalid response envelope", path)
	}
	if *meta.Code != 0 {
		return fmt.Errorf("TRENDnet %s rejected the request (code %d)", path, *meta.Code)
	}
	if out != nil && json.Unmarshal(envelope.Result, out) != nil {
		return fmt.Errorf("TRENDnet %s returned an invalid response payload", path)
	}
	return nil
}

var errResponseTooLarge = errors.New("response exceeds the size limit")

type responseStatus int

func (s responseStatus) Error() string { return fmt.Sprintf("HTTP status %d", s) }

func (d *device) request(ctx context.Context, method, path, token string, body []byte, limit int64) ([]byte, error) {
	endpoint := d.origin.ResolveReference(&url.URL{Path: path})
	req, err := http.NewRequestWithContext(ctx, method, endpoint.String(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != nil {
		// The browser passes JSON.stringify output as a string request body.
		req.Header.Set("Content-Type", "text/plain;charset=UTF-8")
	}
	res, err := d.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("TRENDnet %s: %w", path, err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("TRENDnet %s: %w", path, responseStatus(res.StatusCode))
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("TRENDnet %s: %w", path, err)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("TRENDnet %s: %w", path, errResponseTooLarge)
	}
	return data, nil
}
