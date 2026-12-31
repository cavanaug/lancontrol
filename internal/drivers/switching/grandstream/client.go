package grandstream

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gofrs/flock"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const (
	getCGIPath = "/get.cgi"
	setCGIPath = "/set.cgi"
	maxBody    = 2 << 20
	maxPages   = 64
)

type device struct {
	mu            sync.RWMutex
	snapshots     readsnapshot.Cache
	profile       profile
	boot          string
	mac           string
	serial        string
	origin        *url.URL
	client        *http.Client
	credentials   switches.Credentials
	token         string
	authenticated bool
	closeOnce     sync.Once
}

type apiEnvelope struct {
	Code int             `json:"code"`
	Msg  string          `json:"msg"`
	Data json.RawMessage `json:"data"`
}

type apiError struct {
	cmd       string
	code      int
	msg       string
	errorCode int
}

func (e apiError) Error() string {
	if e.errorCode != 0 {
		return fmt.Sprintf("Grandstream %s failed (code %d, errorCode %d)", e.cmd, e.code, e.errorCode)
	}
	return fmt.Sprintf("Grandstream %s failed (code %d)", e.cmd, e.code)
}

type httpStatusError struct {
	cmd  string
	code int
}

func (e httpStatusError) Error() string {
	return fmt.Sprintf("Grandstream %s returned HTTP %d", e.cmd, e.code)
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

	productName, err := d.probeProductName(probe)
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(productName, "GWN77") {
		return nil, switches.ErrNoMatch
	}
	nonce, err := d.probeNonce(probe)
	if err != nil {
		return nil, err
	}
	addr := peer.Load()
	if addr == nil {
		return nil, errors.New("could not identify the Grandstream web endpoint")
	}
	endpoint := addr.String()
	// Pin credentials and session token to the exact peer that served the
	// public fingerprint. The switch itself rejects concurrent admin logins
	// (errorCode 3) without kicking an active session, while mutating writes
	// still take the per-device apply lock.
	webmgmt.PinPeer(client, endpoint)

	username, password, err := credentials(true)
	if err != nil {
		return nil, err
	}
	if username == "" || password == "" {
		return nil, errors.New("Grandstream requires a username and password")
	}
	if err := d.login(ctx, username, password, nonce); err != nil {
		return nil, err
	}

	info, err := d.readSysInfo(ctx)
	if err != nil {
		return nil, err
	}
	prof, ok := matchProfile(productName, info.Hardware, info.Firmware)
	if !ok {
		return nil, fmt.Errorf("%w: unsupported Grandstream profile %s hardware %q firmware %q",
			switches.ErrUnsupported, productName, info.Hardware, info.Firmware)
	}
	d.profile = prof
	d.boot = info.Boot
	if err := d.Identity().CheckFirmware(); err != nil {
		return nil, err
	}
	if mac := normalizeMAC(info.MAC); mac != "" {
		d.mac = mac
	}
	d.serial = strings.TrimSpace(info.Serial)
	if err := d.verifyPortLayout(ctx); err != nil {
		return nil, err
	}

	services := switches.Services{
		Inventory:           d,
		VLAN:                d,
		PortVLAN:            d,
		Status:              d,
		InterfaceDescRead:   d,
		Counters:            d,
		ManagementIPv4Read:  d,
		ManagementWebRead:   d,
		SystemInfoRead:      d,
		JumboFrames:         d,
		LAG:                 d,
		ConfiguredLAG:       d,
		LAGConfigRead:       d,
		PoERead:             d,
		LLDP:                d,
		LLDPRead:            d,
		STP:                 d,
		RSTPConfigRead:      d,
		RSTPPortRead:        d,
		BPDUPassthroughRead: d,
		Loop:                d,
		LoopConfigRead:      d,
		LoopPortsRead:       d,
		MirroringRead:       d,
		IGMP:                d,
		IGMPConfigRead:      d,
		IGMPGroupsRead:      d,
		DHCPConfigRead:      d,
		StormControlRead:    d,
		PortQoSRead:         d,
		SNMPRead:            d,
		Backup:              d,
	}
	if d.profile.cfgFileIsSaved {
		services.StartupConfigRead = d
	}
	if d.mac != "" {
		services.ChangeSet = d
		services.ConfigCopyWrites = switches.CopyVLAN | switches.CopyPortPVID | switches.CopyPortDescription | switches.CopyPortAdmin
		services.VLANWrite = d
		services.VLANModeWrite = d
		services.InterfaceWrite = d
		services.SystemSettingsWrite = d
		services.PoEWrite = d
		services.MirroringWrite = d
		services.LoopConfigWrite = d
		services.LAGConfigWrite = d
		services.CableTest = d
		services.ManagementIPv4Plan = d
		services.ManagementIPv4Write = d
		services.FirmwareUpgrade = d
		if d.profile.cfgFileIsSaved {
			services.StartupSave = d
		}
		if d.serial != "" {
			services.Reboot = d
		}
	}

	conn := &switches.Connection{
		Session:       d,
		Family:        family,
		LoginUsername: username,
		FirmwareFeatures: switches.FirmwareLLDP | switches.FirmwareLLDPConfig |
			switches.FirmwareMirroring | switches.FirmwareQoS | switches.FirmwarePortQoS |
			switches.FirmwareStormControl | switches.FirmwareJumboFrames |
			switches.FirmwareDHCPSnooping | switches.FirmwareLAGConfig |
			switches.FirmwareIGMPConfig | switches.FirmwareLoopConfig |
			switches.FirmwarePoE | switches.FirmwareStartupSave |
			switches.FirmwareReboot | switches.FirmwareCableTest,
		FirmwareLimitations: switches.FirmwareNTP | switches.FirmwareSyslog |
			switches.FirmwareDAI | switches.FirmwareImageBoot | switches.FirmwareWebIdleTimeout,
		Services: services,
	}
	conn.BindStagedEdits()
	connected = true
	return conn, nil
}

func (d *device) Identity() switches.Identity {
	return d.profile.identity(d.boot)
}

// ManagementWeb reports the stock GWN772x firmware's fixed 60-second (1-minute)
// web session inactivity timeout. The timeout is not configurable on this
// firmware (FirmwareWebIdleTimeout).
func (d *device) ManagementWeb(ctx context.Context) (switches.ManagementWeb, error) {
	if _, err := d.readSysInfo(ctx); err != nil {
		return switches.ManagementWeb{}, err
	}
	return switches.ManagementWeb{
		IdleTimeoutMinutes:    1,
		MinIdleTimeoutMinutes: 1,
		MaxIdleTimeoutMinutes: 1,
		DisableSupported:      false,
	}, nil
}

func (d *device) Close() {
	d.closeOnce.Do(func() {
		d.snapshots.Invalidate()
		defer d.client.CloseIdleConnections()
		d.mu.Lock()
		tok := d.token
		auth := d.authenticated
		d.authenticated = false
		d.token = ""
		d.mu.Unlock()
		if auth && tok != "" {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = d.postLogoutToken(ctx, tok)
		}
	})
}

func (d *device) postLogoutToken(ctx context.Context, tok string) error {
	encoded, err := json.Marshal(map[string]string{"token": tok})
	if err != nil {
		return err
	}
	target := *d.origin
	target.Path = setCGIPath
	target.RawQuery = url.Values{"cmd": {"logout"}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), bytes.NewReader(encoded))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	req.Header.Set("Authorization", tok)
	resp, err := webmgmt.Do(webmgmt.SingleAttempt(d.client), req, "Log out")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxBody))
	return nil
}

func (d *device) RenewSession(ctx context.Context, credentials switches.Credentials) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.authenticated || d.token == "" {
		return errors.New("Grandstream session is closed")
	}
	if d.mac == "" {
		return fmt.Errorf("%w: could not verify the original Grandstream identity without a MAC address", switches.ErrConflict)
	}
	conn, err := Connect(ctx, d.origin.String(), true, credentials)
	if err != nil {
		return err
	}
	fresh := conn.Session.(*device)
	defer fresh.Close()
	if fresh.mac != d.mac || fresh.serial != d.serial || fresh.profile != d.profile {
		return fmt.Errorf("%w: could not verify the original Grandstream identity and capabilities", switches.ErrConflict)
	}
	// Transfer the renewed bearer token to the original device without logging it out.
	d.token, fresh.token = fresh.token, ""
	fresh.authenticated = false
	d.authenticated = true
	d.snapshots.Invalidate()
	return nil
}

func (d *device) probeProductName(ctx context.Context) (string, error) {
	var data struct {
		ProductName string `json:"productName"`
	}
	if err := d.getPublic(ctx, "get_product_name", &data); err != nil {
		return "", err
	}
	if strings.TrimSpace(data.ProductName) == "" {
		return "", switches.ErrNoMatch
	}
	return strings.TrimSpace(data.ProductName), nil
}

func (d *device) probeNonce(ctx context.Context) (string, error) {
	var data struct {
		Nonce string `json:"nonce"`
	}
	if err := d.getPublic(ctx, "get_nonce", &data); err != nil {
		return "", err
	}
	if strings.TrimSpace(data.Nonce) == "" {
		return "", switches.ErrNoMatch
	}
	return data.Nonce, nil
}

func (d *device) getPublic(ctx context.Context, cmd string, out any) error {
	raw, err := d.do(ctx, http.MethodGet, getCGIPath, url.Values{"cmd": {cmd}}, nil, false)
	if err != nil {
		var status httpStatusError
		if errors.As(err, &status) && status.code >= 300 && status.code < 600 {
			return switches.ErrNoMatch
		}
		if errors.Is(err, io.EOF) {
			return webmgmt.ErrProbeClosed
		}
		if d.origin.Scheme == "https" {
			if webmgmt.IsCertificateError(err) {
				return webmgmt.ErrHTTPSCertificate
			}
			if webmgmt.CanTryHTTP(err) {
				return webmgmt.ErrHTTPSUnavailable
			}
		}
		return err
	}
	var env apiEnvelope
	if err := json.Unmarshal(raw, &env); err != nil || env.Code != 200 || len(env.Data) == 0 {
		return switches.ErrNoMatch
	}
	if err := json.Unmarshal(env.Data, out); err != nil {
		return switches.ErrNoMatch
	}
	return nil
}

func (d *device) login(ctx context.Context, username, password, nonce string) error {
	sum := sha256.Sum256([]byte(username + ":" + nonce + ":" + password))
	payload := map[string]string{
		"username": username,
		"password": hex.EncodeToString(sum[:]),
	}
	var data struct {
		Token     string `json:"token"`
		ErrorCode int    `json:"errorCode"`
	}
	raw, err := d.do(ctx, http.MethodPost, setCGIPath, url.Values{"cmd": {"login"}}, payload, false)
	if err != nil {
		return err
	}
	var env apiEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return errors.New("Grandstream login returned malformed JSON")
	}
	if len(env.Data) > 0 {
		_ = json.Unmarshal(env.Data, &data)
	}
	if env.Code != 200 || data.ErrorCode != 0 || data.Token == "" {
		switch data.ErrorCode {
		case 1:
			return fmt.Errorf("%w: Grandstream rejected the username or password", switches.ErrLoginRejected)
		case 2:
			return fmt.Errorf("%w: Grandstream login is temporarily locked", switches.ErrLoginRejected)
		case 3:
			return fmt.Errorf("%w: another administrator session is active on the Grandstream switch", switches.ErrLoginRejected)
		default:
			return fmt.Errorf("%w: Grandstream login did not establish a session", switches.ErrLoginRejected)
		}
	}
	d.token = data.Token
	d.authenticated = true
	return nil
}

func (d *device) getJSON(ctx context.Context, cmd string, params url.Values, out any) error {
	q := url.Values{"cmd": {cmd}}
	for k, vals := range params {
		for _, v := range vals {
			q.Add(k, v)
		}
	}
	raw, err := d.do(ctx, http.MethodGet, getCGIPath, q, nil, true)
	if err != nil {
		return err
	}
	return decodeEnvelope(cmd, raw, out)
}

func (d *device) postJSON(ctx context.Context, cmd string, body any, out any, withAuth bool) error {
	if withAuth {
		// Native writes share this boundary. Invalidate even when the
		// acknowledgement is lost or the returned status is an error.
		defer d.snapshots.Invalidate()
	}
	raw, err := d.do(ctx, http.MethodPost, setCGIPath, url.Values{"cmd": {cmd}}, body, withAuth)
	if err != nil {
		return err
	}
	return decodeEnvelope(cmd, raw, out)
}

func decodeEnvelope(cmd string, raw []byte, out any) error {
	var env apiEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("Grandstream %s returned malformed JSON", cmd)
	}
	if env.Code == 401 {
		return switches.ErrSessionExpired
	}
	if env.Code != 200 {
		var errBody struct {
			ErrorCode int `json:"errorCode"`
		}
		if len(env.Data) > 0 {
			_ = json.Unmarshal(env.Data, &errBody)
		}
		return apiError{cmd: cmd, code: env.Code, msg: env.Msg, errorCode: errBody.ErrorCode}
	}
	if out == nil {
		return nil
	}
	if len(env.Data) == 0 || bytes.Equal(bytes.TrimSpace(env.Data), []byte("null")) {
		return nil
	}
	if err := json.Unmarshal(env.Data, out); err != nil {
		return fmt.Errorf("Grandstream %s data decode failed", cmd)
	}
	return nil
}

func (d *device) do(ctx context.Context, method, path string, query url.Values, body any, withAuth bool) ([]byte, error) {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("encode Grandstream %s request: %w", query.Get("cmd"), err)
		}
		reader = bytes.NewReader(encoded)
	}
	target := *d.origin
	target.Path = path
	target.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, method, target.String(), reader)
	if err != nil {
		return nil, fmt.Errorf("create Grandstream %s request", query.Get("cmd"))
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	if withAuth {
		d.mu.RLock()
		tok := d.token
		d.mu.RUnlock()
		if tok != "" {
			req.Header.Set("Authorization", tok)
		}
	}
	client := d.client
	if method == http.MethodPost {
		client = webmgmt.SingleAttempt(client)
	}
	resp, err := webmgmt.Do(client, req, commandDescription(query.Get("cmd"), body))
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, httpStatusError{cmd: query.Get("cmd"), code: resp.StatusCode}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil || len(raw) > maxBody {
		return nil, fmt.Errorf("read complete Grandstream %s response", query.Get("cmd"))
	}
	return raw, nil
}

func lockDevice(kind, key string) (*flock.Flock, error) {
	dir, err := switches.ApplyLockDir()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, fmt.Errorf("create Grandstream lock directory: %w", err)
	}
	name := fmt.Sprintf("grandstream-%s-%x.lock", kind, sha256.Sum256([]byte(key)))
	lock := flock.New(filepath.Join(dir, name))
	locked, err := lock.TryLock()
	if err != nil {
		return nil, fmt.Errorf("take Grandstream %s lock: %w", kind, err)
	}
	if !locked {
		return nil, fmt.Errorf("%w: another local Grandstream %s is in progress", switches.ErrConflict, kind)
	}
	return lock, nil
}

func normalizeMAC(raw string) string {
	hw, err := net.ParseMAC(strings.TrimSpace(raw))
	if err != nil || len(hw) != 6 || hw[0]&1 != 0 || hw.String() == "00:00:00:00:00:00" {
		return ""
	}
	return hw.String()
}
