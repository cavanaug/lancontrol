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

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const (
	family           = "TRENDnet web REST"
	maxBody          = 2 << 20
	maxBundle        = 3 << 20
	systemStatusPath = "/api/system/status"
)

type device struct {
	origin  *url.URL
	client  *http.Client
	profile profile

	mu                  sync.RWMutex
	token               string
	reads               readsnapshot.Cache
	writeUI             bool
	trafficCounters     bool
	layer2DraftWrites   bool
	systemSettingsWrite bool
	systemContactWrite  bool
	rebootAvailable     bool
	mac                 string
	serial              string
	credentials         switches.Credentials
}

func Connect(ctx context.Context, target string, allowHTTP bool, credentials switches.Credentials) (*switches.Connection, error) {
	return connect(ctx, target, allowHTTP, credentials, profiles)
}

func connect(ctx context.Context, target string, allowHTTP bool, credentials switches.Credentials, candidates []profile) (*switches.Connection, error) {
	origin, err := webmgmt.Origin(target, allowHTTP)
	if err != nil {
		return nil, err
	}
	client, err := webmgmt.Client(ctx, false)
	if err != nil {
		return nil, err
	}
	client.Jar = nil // The browser's REST session uses a bearer token.
	d := &device{origin: origin, client: client, credentials: credentials}
	return d.open(ctx, credentials, candidates)
}

func (d *device) open(ctx context.Context, credentials switches.Credentials, candidates []profile) (*switches.Connection, error) {
	connected := false
	defer func() {
		if !connected {
			d.Close()
		}
	}()
	page, matches, demo, err := d.probe(ctx, candidates)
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
	info, err := d.systemInfo(ctx)
	if err != nil {
		return nil, err
	}
	exactProtocol, err := d.qualify(info, matches, demo)
	if err != nil {
		return nil, err
	}
	if err := d.checkLayout(ctx); err != nil {
		return nil, err
	}
	services := switches.Services{
		VLAN: d, PortVLAN: d, Status: d, Inventory: d,
		Counters: d, MAC: d, LLDP: d, STP: d, IGMP: d, Loop: d,
		ManagementIPv4Read: d,
	}
	var capabilityErr error
	p := d.profile
	d.trafficCounters = p.hasTrafficCounters() && exactProtocol
	if d.trafficCounters {
		services.TrafficCounters = d
		services.CounterDiscards = true
	}
	if (p.model == "TEG-3102WS" || p.model == "TPE-3102WS") && p.firmware == "v1.00.16" {
		services.ManagementUplink = d
	}
	bundle := p.writeBundle
	if !demo && exactProtocol && referencesBundle(page, bundle.path, p.draft) {
		d.writeUI, err = d.matchBundle(ctx, bundle)
		if d.mac != "" && err != nil && !errors.Is(err, switches.ErrNoMatch) {
			capabilityErr = err
		}
		if d.writeUI {
			if p.logicalDescriptions {
				services.InterfaceDescRead = d
			}
			// The stock Layer 2 setters are fixture-qualified unless a
			// separate profile explicitly establishes hardware support.
			d.layer2DraftWrites = d.mac != "" && !webmgmt.VerifiedOnly(ctx)
			if d.canEditLogicalDescriptions() {
				services.LogicalDescEdit = d
			}
			if d.hasStockSystemReads() {
				services.SystemInfoRead, services.ManagementIPv6Read = d, d
				services.ManagementWebRead = d
				if d.mac != "" {
					services.ManagementWebWrite = d
					d.systemSettingsWrite = !webmgmt.VerifiedOnly(ctx)
					d.systemContactWrite = true
					services.SystemSettingsWrite = d
				}
				d.rebootAvailable = d.canReboot(info)
				if d.rebootAvailable {
					services.Reboot = d
				}
				services.SNMPRead = d
				if d.canProvisionSNMP(ctx) {
					services.SNMPWrite = d
				}
			}
			if d.hasStockLayer2Reads() {
				services.LAG, services.LAGConfigRead = d, d
				services.JumboFrames = d
				services.LLDPRead, services.LLDPLocal = d, d
				services.StormControlRead, services.PortQoSRead = d, d
				services.RSTPConfigRead, services.RSTPPortRead = d, d
				services.LoopConfigRead, services.LoopPortsRead = d, d
				if d.layer2DraftWrites {
					services.LoopConfigWrite = d
				}
				services.IGMPConfigRead, services.MLDConfigRead = d, d
				services.IGMPGroupsRead, services.MLDGroupsRead = d, d
				services.IGMPFastLeaveRead, services.MLDFastLeaveRead = d, d
				services.DHCPConfigRead, services.DHCPBindingsRead = d, d
				services.MirroringRead, services.QoSGlobalRead, services.MSTPRead = d, d, d
				if d.canWriteMirroring(ctx) {
					services.MirroringWrite = d
				}
				services.ManagementUplink = d
				services.ManagementIPv4Plan = d
				if d.canWriteManagementIPv4(ctx) {
					services.ManagementIPv4Write = d
				}
				if p.stockPoEBudget() != 0 {
					services.PoERead = d
				}
				if d.layer2DraftWrites {
					services.LLDPWrite = d
					services.SSHCLIWrite, services.TelnetCLIWrite = d, d
				}
			}
			if d.hasStockNTP() {
				services.NTPRead = d
				if d.canWriteNTP(ctx) {
					services.NTPWrite = d
				}
			}
			if !p.draft {
				services.Backup = d
			}
			if d.mac != "" {
				services.VLANWrite, services.InterfaceWrite = d, d
			}
			if d.supportsChangeSet() {
				services.ChangeSet = d
				services.ConfigCopyWrites = switches.CopyVLAN | switches.CopyPortPVID | switches.CopyPortAdmission | switches.CopyPortAdmin | switches.CopyPortDescription
				if p.is3102Stock() {
					services.ConfigCopyWrites |= switches.CopyPortIsolation
				}
				services.LLDPChangeSet = d.supportsChangeSetLLDP()
			}
			if d.supportsAccessVLAN() {
				services.AccessVLANChangeSet, services.AccessVLANRead = accessVLANChangeSet{d}, d
			}
			if p.is3102Stock() {
				if d.layer2DraftWrites {
					services.PortDescriptionForce = true
					services.PortIsolationWrite = true
					services.StormControlWrite, services.PortQoSWrite = d, d
					services.RSTPConfigWrite, services.RSTPPortWrite = d, d
					services.RSTPBridgeWrite, services.RSTPProtocolWrite = true, d.supportsRSTPTransition()
					services.LAGConfigWrite = d
					services.LACPWrite, services.LACPPortWrite = d, d
					services.IGMPConfigWrite, services.MLDConfigWrite = d, d
					services.IGMPFastLeaveWrite, services.MLDFastLeaveWrite = d, d
					services.IGMPVLANWrite = true
					services.DHCPConfigWrite = d
					services.QoSGlobalWrite = d
					services.MSTPRegionWrite, services.MSTPInstanceWrite = d, d
					if services.PoERead != nil {
						services.PoEWrite = d
					}
				}
			}
			if p.is7124Stock() {
				services.DAIRead, services.BPDUPassthroughRead = d, d
				if d.layer2DraftWrites {
					services.DAIWrite = d
				}
			}
		}
	}
	if d.writeUI && p.hasStockSyslog() {
		services.SyslogRead = d
		if d.mac != "" && !webmgmt.VerifiedOnly(ctx) {
			services.SyslogWrite = d
		}
	}
	connected = true
	conn := &switches.Connection{
		Session: d, Family: family, Draft: p.draft,
		Services: services, WriteCapabilityError: capabilityErr,
	}
	if p.is3102Stock() && p.model == "TEG-3102WS" && d.writeUI {
		conn.FirmwareFeatures = switches.FirmwareSyslog | switches.FirmwareImageBoot | switches.FirmwareStartupSave
		conn.FirmwareLimitations = switches.FirmwarePoE
	}
	if d.cableTestAvailable() {
		conn.CableTest = d
	}
	conn.BindStagedEdits()
	return conn, nil
}

func (d *device) probe(ctx context.Context, candidates []profile) ([]byte, []profile, bool, error) {
	page, err := d.publicPage(ctx, "/", maxBody)
	if err != nil {
		return nil, nil, false, err
	}
	drafts := !webmgmt.VerifiedOnly(ctx)
	stockFavicon := bytes.Contains(page, []byte(`href="/faviconTrendnet.ico"`))
	draftFavicon := drafts && bytes.Contains(page, []byte(`href="./faviconTrendnet.ico"`))
	if !(stockFavicon || draftFavicon) || !bytes.Contains(page, []byte(`id="app"`)) ||
		!bytes.Contains(page, []byte(`webpackJsonpswitch-new-gui`)) {
		return nil, nil, false, switches.ErrNoMatch
	}

	marker, err := d.publicPage(ctx, "/static/js/module_name.js", 256)
	if err != nil && !errors.Is(err, switches.ErrNoMatch) {
		return nil, nil, false, err
	}
	var info struct {
		Model string `json:"modelName"`
	}
	// The native UI treats this static, single-quoted marker as JSON.
	if json.Unmarshal(bytes.ReplaceAll(marker, []byte("'"), []byte(`"`)), &info) != nil {
		info.Model = ""
	}
	var matches []profile
	for _, p := range candidates {
		if (!p.draft && !stockFavicon) || (p.draft && !drafts) {
			continue
		}
		if info.Model != "" {
			if info.Model != p.model {
				continue
			}
		} else {
			// The published demos omit module_name.js. Recognize only a
			// model-specific, byte-for-byte known bundle in that case.
			if !p.draft || !referencesBundle(page, p.demoBundle.path, true) {
				continue
			}
			ok, err := d.matchBundle(ctx, p.demoBundle)
			if err != nil && !errors.Is(err, switches.ErrNoMatch) {
				return nil, nil, false, err
			}
			if !ok {
				continue
			}
		}
		matches = append(matches, p)
	}
	if len(matches) == 0 {
		return nil, nil, false, switches.ErrNoMatch
	}
	if info.Model == "" && len(matches) != 1 {
		return nil, nil, false, fmt.Errorf("%w: ambiguous TRENDnet public demo bundles", switches.ErrUnsupported)
	}
	return page, matches, info.Model == "", nil
}

func referencesBundle(page []byte, path string, relative bool) bool {
	return path != "" && (bytes.Contains(page, []byte(`"`+path+`"`)) ||
		(relative && bytes.Contains(page, []byte(`"./`+strings.TrimPrefix(path, "/")+`"`))))
}

func (d *device) matchBundle(ctx context.Context, bundle uiBundle) (bool, error) {
	body, err := d.publicPage(ctx, bundle.path, maxBundle)
	return err == nil && fmt.Sprintf("%x", sha256.Sum256(body)) == bundle.digest, err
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
	return d.profile.identity()
}

type nativeSystemInfo struct {
	Model    string          `json:"modelName"`
	Hardware string          `json:"hardwareVersion"`
	Firmware string          `json:"firmwareVersion"`
	Protocol json.RawMessage `json:"protocolVersion"`
	Ports    int             `json:"totalPorts"`
	Fiber    int             `json:"fiberPortCount"`
	MAC      string          `json:"macAddr"`
	Serial   string          `json:"serialNo"`
	Uptime   json.RawMessage `json:"upTime"`
}

func (d *device) systemInfo(ctx context.Context) (nativeSystemInfo, error) {
	var reply struct {
		SystemInfo nativeSystemInfo `json:"systemInfo"`
	}
	err := d.get(ctx, systemStatusPath, &reply)
	return reply.SystemInfo, err
}

func (p profile) matchesProtocol(info nativeSystemInfo) bool {
	if p.protocol == "" {
		return len(info.Protocol) == 0
	}
	var protocol string
	return json.Unmarshal(info.Protocol, &protocol) == nil && protocol == p.protocol
}

func (p profile) matchesIdentity(info nativeSystemInfo) bool {
	return info.Model == p.model && info.Hardware == p.hardware && info.Firmware == p.firmware &&
		info.Ports == p.physicalPorts && info.Fiber == p.fiberPorts
}

func (info nativeSystemInfo) deviceMAC() string {
	mac, err := net.ParseMAC(info.MAC)
	if err != nil || len(mac) != 6 || mac[0]&1 != 0 || mac.String() == "00:00:00:00:00:00" {
		return ""
	}
	return mac.String()
}

func (d *device) qualify(info nativeSystemInfo, candidates []profile, demo bool) (bool, error) {
	if info.Model == candidates[0].model {
		id := switches.Identity{Brand: "TRENDnet", Model: info.Model, Hardware: info.Hardware, Firmware: info.Firmware}
		if err := id.CheckFirmware(); err != nil {
			return false, err
		}
	}
	var matched *profile
	for i := range candidates {
		p := &candidates[i]
		// A demo systemInfo can omit a protocol revision evidenced for the
		// same shipping build. In that case only reads can be enabled.
		demoProtocol := demo && len(info.Protocol) == 0
		if p.matchesIdentity(info) && (p.matchesProtocol(info) || demoProtocol) {
			if matched != nil {
				return false, fmt.Errorf("%w: ambiguous TRENDnet authenticated profile", switches.ErrUnsupported)
			}
			matched = p
		}
	}
	if matched == nil {
		return false, fmt.Errorf("%w: unqualified TRENDnet model, revision, protocol, or port count", switches.ErrUnsupported)
	}
	d.profile = *matched
	d.profile.sfpInfo = matched.sfpInfo && !demo
	d.mac = info.deviceMAC()
	d.serial = info.Serial
	return matched.matchesProtocol(info), nil
}

func (d *device) checkLayout(ctx context.Context) error {
	var layout struct {
		Ports []struct {
			Number int    `json:"portNo"`
			Media  string `json:"portMediaType"`
		} `json:"portProfile"`
	}
	if err := d.get(ctx, "/api/ports/portprofile", &layout); err != nil {
		return err
	}
	p := d.profile
	if len(layout.Ports) != p.physicalPorts {
		return fmt.Errorf("%w: unqualified TRENDnet port layout", switches.ErrUnsupported)
	}
	seen := make([]bool, p.physicalPorts+1)
	for _, port := range layout.Ports {
		media := "Copper"
		if port.Number > p.physicalPorts-p.fiberPorts {
			media = "Fiber"
		}
		if port.Number < 1 || port.Number > p.physicalPorts || seen[port.Number] || port.Media != media {
			return fmt.Errorf("%w: unqualified TRENDnet port layout", switches.ErrUnsupported)
		}
		seen[port.Number] = true
	}
	return nil
}

func (d *device) Close() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.reads.Invalidate()
	defer d.client.CloseIdleConnections()
	if d.token != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = d.rest(ctx, http.MethodPatch, "/api/system/logout", d.token, nil, nil)
		d.token = ""
	}
}

func (d *device) RenewSession(ctx context.Context, credentials switches.Credentials) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.token == "" {
		return errors.New("TRENDnet session is closed")
	}
	if d.mac == "" {
		return fmt.Errorf("%w: could not verify the original TRENDnet identity without a MAC address", switches.ErrConflict)
	}
	conn, err := connect(ctx, d.origin.String(), true, credentials, []profile{d.profile})
	if err != nil {
		return err
	}
	fresh := conn.Session.(*device)
	defer fresh.Close()
	if fresh.mac != d.mac || fresh.profile != d.profile || fresh.writeUI != d.writeUI {
		return fmt.Errorf("%w: could not verify the original TRENDnet identity and capabilities", switches.ErrConflict)
	}
	// Bound services keep the original device. Its HTTP client can use the
	// new bearer token without replacing the transport or logging it out.
	d.adoptSessionLocked(fresh)
	return nil
}

func (d *device) adoptSessionLocked(fresh *device) {
	d.token, fresh.token = fresh.token, ""
	d.reads.Invalidate()
}

func (d *device) get(ctx context.Context, path string, out any) error {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.token == "" {
		return errors.New("TRENDnet session is closed")
	}
	err := d.rest(ctx, http.MethodGet, path, d.token, nil, out)
	var status responseStatus
	if errors.As(err, &status) && status == http.StatusUnauthorized {
		return fmt.Errorf("%w: %w", switches.ErrSessionExpired, err)
	}
	return err
}

func (d *device) rest(ctx context.Context, method, path, token string, body []byte, out any) error {
	if method != http.MethodGet && path != "/api/system/login" && path != "/api/system/logout" {
		defer d.reads.Invalidate("switch-state")
	}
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
	res, err := webmgmt.Do(d.client, req, requestDescription(method, req.URL.Path))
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
