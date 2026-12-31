// Package trendnetrpc implements the authenticated TRENDnet web RPC.
package trendnetrpc

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const (
	Model     = "TEG-3284WS"
	Firmware  = "1.00.003"
	maxBody   = 2 << 20
	rpcPath   = "/iss/specific/rpc.js"
	keyPath   = "/iss/specific/web_pub_key_data.js"
	loginPath = "/iss/specific/web_login_data.js"
)

type Config struct {
	Host, Username, Password string
	AllowHTTP                bool
}

type Client struct {
	origin            *url.URL
	http              *http.Client
	username          string
	password          string
	profile           *profile // Pinned by Discover; direct callers qualify every session.
	verifiedOnly      bool
	managementIPv4MAC string
	managementWebMAC  string
	systemSettingsMAC string
	vlanChangeSetMAC  string
	startupSaveMAC    string
	mu                sync.Mutex
	rebootMAC         string
	reads             readsnapshot.Cache
}

func New(config Config) (*Client, error) {
	origin, err := webmgmt.Origin(config.Host, config.AllowHTTP)
	if err != nil {
		return nil, err
	}
	if config.Username == "" || config.Password == "" {
		return nil, errors.New("TRENDnet username and password are required")
	}
	client, err := webmgmt.Client(context.Background(), true)
	if err != nil {
		return nil, err
	}
	return &Client{origin: origin, http: client, username: config.Username, password: config.Password}, nil
}

type session struct {
	client    *Client
	token     string
	profile   *profile
	stock3284 bool
	dualBoot  bool
	writeMAC  string
}

// ErrNoLoginSurface indicates an unauthenticated family probe did not match.
var ErrNoLoginSurface = errors.New("TRENDnet login surface not found")

// Discover requests credentials only after recognizing the vendor's native
// public-key endpoint and checks the authenticated model and firmware.
func Discover(ctx context.Context, host string, allowHTTP bool, credentials func() (string, string, error)) (*Client, Info, error) {
	origin, err := webmgmt.Origin(host, allowHTTP)
	if err != nil {
		return nil, Info{}, err
	}
	httpClient, err := webmgmt.Client(ctx, true)
	if err != nil {
		return nil, Info{}, err
	}
	c := &Client{origin: origin, http: httpClient, verifiedOnly: webmgmt.VerifiedOnly(ctx)}
	defer httpClient.CloseIdleConnections()
	key, err := c.loginKey(ctx)
	if err != nil {
		var status requestStatus
		if errors.Is(err, errLoginKey) || (errors.As(err, &status) && status.absentLoginSurface()) {
			err = ErrNoLoginSurface
		}
		return nil, Info{}, err
	}
	c.username, c.password, err = credentials()
	if err != nil {
		return nil, Info{}, err
	}
	if c.username == "" || c.password == "" {
		return nil, Info{}, errors.New("TRENDnet username and password are required")
	}
	s, err := c.loginWithKey(ctx, key)
	if err != nil {
		return nil, Info{}, err
	}
	defer s.close()
	info, uptime, err := s.identifyWithUptime(ctx)
	if err != nil {
		return nil, Info{}, err
	}
	c.profile = s.profile
	var draftState State
	if info.Draft {
		draftState, err = s.read(ctx)
		if err != nil {
			return nil, Info{}, err
		}
	}
	// Core RPC inventory is independent of the web UI revision. Management
	// IPv4 reads share a revision check with writes and are independent of
	// the startup-image guard.
	var memberDescriptionUI bool
	info.WriteUIError = s.checkWriteProfile()
	if s.profile.managementIPv4 || info.WriteUIError == nil {
		page, uiErr := s.webUIPage(ctx)
		info.ManagementIPv4 = s.profile.managementIPv4 && uiErr == nil
		managementIPv4Write := info.ManagementIPv4 && s.dualBoot && s.checkManagementIPv4UI(ctx, page) == nil
		info.DualBoot = s.dualBoot && !c.verifiedOnly && uiErr == nil
		if s.supportsNTPUI() {
			probeErr := uiErr
			if probeErr == nil {
				probeErr = s.checkNTPUI(ctx, page)
			}
			canWrite := s.dualBoot || !c.verifiedOnly
			if probeErr == nil {
				info.NTPRead, info.NTPWrite = true, canWrite
			} else if canWrite && !errors.Is(probeErr, ErrUnsupportedProfile) {
				info.NTPWriteProbeError = probeErr
			}
		}
		info.RSTPConfigWrite = s.stock3284 && (s.dualBoot || !c.verifiedOnly) && uiErr == nil && hasRSTPProtocolUI(page)
		vlanChangeSet := s.stock3284 && !c.verifiedOnly && uiErr == nil && info.Boot == vlanChangeSetBoot
		info.BPDUPassthroughRead = s.stock3284 && uiErr == nil && hasPhysicalInterfaceUI(page)
		info.BPDUPassthroughWrite = info.BPDUPassthroughRead && !c.verifiedOnly && hasRSTPProtocolUI(page)
		memberDescriptionUI = !c.verifiedOnly && uiErr == nil && hasPhysicalInterfaceUI(page)
		info.MemberLAGDescriptionWrite = s.stock3284 && memberDescriptionUI
		startupSave := s.dualBoot && uiErr == nil
		systemSettingsWrite := false
		managementWebWrite := false
		if uiErr == nil && s.hasMultiGigLayer2() {
			info.RSTPConfig = info.RSTPConfig || hasRSTPProtocolUI(page)
			info.MACTable = hasDynamicFDBUI(page)
			info.LLDPConfig = bytes.Contains(page, []byte(lldpSettingsChunk))
			info.LLDPWrite = s.dualBoot && info.LLDPConfig
			info.LoopPorts = bytes.Contains(page, []byte(loopDetectionChunk))
			info.LoopWrite = info.LoopPorts && s.supportsStockMaintenance() && !c.verifiedOnly
			info.MLDConfig = bytes.Contains(page, []byte(mldSettingsChunk))
			info.IGMPGroups = bytes.Contains(page, []byte(igmpSettingsChunk))
			info.DHCPBindings = bytes.Contains(page, []byte(dhcpBindingChunk))
			info.MSTP = bytes.Contains(page, []byte(mstSettingsChunk))
			mirrorUI := bytes.Contains(page, []byte(mirroringChunk))
			info.MirroringRead = info.MirroringRead || s.supportsStockMaintenance() && mirrorUI
			info.MirroringWrite = s.supportsStockMaintenance() && !c.verifiedOnly && mirrorUI
			info.CableTest = s.supportsStockMaintenance() && !c.verifiedOnly && bytes.Contains(page, []byte(s.cableTestUI()))
			info.SyslogRead = s.dualBoot && bytes.Contains(page, []byte(syslogSettingsChunk))
			systemSettingsWrite = s.checkSystemSettingsUI(ctx, page) == nil
			if bytes.Contains(page, []byte(webTimeoutChunk)) {
				info.ManagementWebRead = true
				managementWebWrite = s.checkManagementWebUI(ctx, page) == nil
			}
		}
		if startupSave || managementIPv4Write || vlanChangeSet || systemSettingsWrite || managementWebWrite {
			mac, _ := s.systemBaseMAC(ctx)
			if startupSave {
				c.startupSaveMAC = mac
				// The qualified identity already included native TimeTicks.
				// Applying a reboot still requires a fresh uptime read.
				if ticks, err := strconv.ParseUint(strings.Trim(string(uptime), `"`), 10, 32); mac != "" && err == nil && ticks > 0 {
					c.rebootMAC = mac
					info.Reboot = true
				}
			}
			if managementIPv4Write {
				c.managementIPv4MAC = mac
				info.ManagementIPv4Plan, info.ManagementIPv4Write = mac != "", mac != ""
			}
			if vlanChangeSet {
				c.vlanChangeSetMAC = mac
				info.VLANChangeSet = mac != ""
			}
			if systemSettingsWrite {
				c.systemSettingsMAC = mac
				info.SystemSettingsWrite = mac != ""
			}
			if managementWebWrite {
				c.managementWebMAC = mac
				info.ManagementWebWrite = mac != ""
			}
		}
		if info.WriteUIError == nil {
			info.WriteUIError = uiErr
		}
	}
	if info.Draft && info.WriteUIError == nil {
		_, info.WriteUIError = s.startupBackup(ctx)
		if s.profile.guardMemberLAGDescriptions && memberDescriptionUI &&
			info.WriteUIError == nil && draftState.checkLAGDescriptionShape() == nil {
			info.MemberLAGDescriptions, info.MemberLAGDescriptionWrite = true, true
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, Info{}, err
	}
	return c, info, nil
}

var errLoginKey = errors.New("unrecognized TRENDnet RSA login key")

func (c *Client) login(ctx context.Context) (*session, error) {
	key, err := c.loginKey(ctx)
	if err != nil {
		return nil, err
	}
	return c.loginWithKey(ctx, key)
}

// The stock UI extracts a PEM RSA public key from a JS assignment. The two
// login query parameters, pelican and pinkpanther, are respectively the
// base64-encoded PKCS#1 v1.5 encrypted username and password. The reply's
// gambit is the session token, and /wmi/logout ends that session.
func (c *Client) loginKey(ctx context.Context) (*rsa.PublicKey, error) {
	raw, err := c.request(ctx, "Read login key", keyPath, "", "")
	if err != nil {
		return nil, err
	}
	_, tail, found := bytes.Cut(raw, []byte("-----BEGIN PUBLIC KEY-----"))
	pemBody, _, complete := bytes.Cut(tail, []byte("-----END PUBLIC KEY-----"))
	if !found || !complete {
		return nil, errLoginKey
	}
	pemBody = bytes.ReplaceAll(pemBody, []byte(`\n`), []byte("\n"))
	pemBody = bytes.ReplaceAll(pemBody, []byte(`\r`), nil)
	pemBody = bytes.ReplaceAll(pemBody, []byte(`\`), nil)
	block, _ := pem.Decode([]byte("-----BEGIN PUBLIC KEY-----\n" + strings.TrimSpace(string(pemBody)) + "\n-----END PUBLIC KEY-----"))
	if block == nil {
		return nil, errLoginKey
	}
	public, err := x509.ParsePKIXPublicKey(block.Bytes)
	key, ok := public.(*rsa.PublicKey)
	if err != nil || !ok {
		return nil, errLoginKey
	}
	return key, nil
}

func (c *Client) loginWithKey(ctx context.Context, key *rsa.PublicKey) (*session, error) {
	fields := url.Values{}
	for name, credential := range map[string]string{"pelican": c.username, "pinkpanther": c.password} {
		encrypted, err := rsa.EncryptPKCS1v15(rand.Reader, key, []byte(credential))
		if err != nil {
			return nil, errors.New("could not encode TRENDnet login credentials")
		}
		fields.Set(name, base64.StdEncoding.EncodeToString(encrypted))
	}
	raw, err := c.request(ctx, "Log in", loginPath, fields.Encode(), "")
	if err != nil {
		return nil, err
	}
	reply, err := decodeReply(raw)
	if err != nil || reply.Gambit == "" {
		return nil, errors.New("TRENDnet login did not establish a session")
	}
	return &session{client: c, token: reply.Gambit}, nil
}

func (s *session) close() {
	if s.token == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, _ = s.client.request(ctx, "Log out", "/wmi/logout", url.Values{"Gambit": {s.token}}.Encode(), "")
}

// Native replies are JavaScript assignments around a JSON object, with an
// optional trailing semicolon. Never evaluate them or include raw response
// bodies, transport error URLs, or RPC inputs in errors.
type rpcReply struct {
	Error *struct {
		Code json.RawMessage `json:"code"`
	} `json:"error"`
	Gambit string          `json:"gambit"`
	Result json.RawMessage `json:"result"`
}

var (
	errRPCRejected      = errors.New("TRENDnet rejected the operation")
	errRequestTransport = errors.New("TRENDnet request failed")
)

func decodeReply(raw []byte) (rpcReply, error) {
	var reply rpcReply
	start := bytes.IndexByte(raw, '{')
	if start < 0 || json.Unmarshal(bytes.TrimSuffix(bytes.TrimSpace(raw[start:]), []byte(";")), &reply) != nil || reply.Error == nil {
		return reply, errors.New("unrecognized TRENDnet RPC response")
	}
	if code := string(reply.Error.Code); code != "0" && code != `"0"` {
		return reply, errRPCRejected
	}
	return reply, nil
}

func (c *Client) request(ctx context.Context, description, path, query, body string, timeout ...time.Duration) ([]byte, error) {
	target := *c.origin
	target.Path, target.RawQuery = path, query
	method := http.MethodGet
	var reader io.Reader
	if body != "" {
		method, reader = http.MethodPost, strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target.String(), reader)
	if err != nil {
		return nil, fmt.Errorf("could not create TRENDnet request for %s", path)
	}
	req.Header.Set("Referer", c.origin.String()+"/main.html")
	req.Header.Set("Content-Type", "application/json")
	httpClient := c.http
	if len(timeout) != 0 {
		bounded := *httpClient
		bounded.Timeout = timeout[0]
		httpClient = &bounded
	}
	resp, err := webmgmt.Do(httpClient, req, description)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w for %s", errRequestTransport, path)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, requestStatus{path: path, code: resp.StatusCode}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil || len(data) > maxBody {
		return nil, fmt.Errorf("incomplete TRENDnet response for %s", path)
	}
	return data, nil
}

type requestStatus struct {
	path string
	code int
}

func (e requestStatus) Error() string {
	return fmt.Sprintf("TRENDnet %s returned HTTP %d", e.path, e.code)
}

func (e requestStatus) absentLoginSurface() bool {
	switch e.code {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect,
		http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusGone:
		return true
	default:
		return false
	}
}

// rpc.js expects a form body even though the stock UI labels it JSON:
// Gambit=<token>&RPC=<percent-encoded {"method":...,"id":0,"params":...}>.
// CommonGet selects a Template; BatchPost uses FuncName in the first row
// (or in the object for actions that take one object).
func (s *session) rpc(ctx context.Context, description, method string, params any, result any, timeout ...time.Duration) error {
	payload, err := json.Marshal(map[string]any{"method": method, "id": 0, "params": params})
	if err != nil {
		return errors.New("could not encode TRENDnet RPC request")
	}
	escape := func(text string) string { return strings.ReplaceAll(url.QueryEscape(text), "+", "%20") }
	body := "Gambit=" + escape(s.token) + "&RPC=" + escape(string(payload))
	if method != "CommonGet" {
		defer s.client.reads.Invalidate("switch-state")
	}
	raw, err := s.client.request(ctx, description, rpcPath, "", body, timeout...)
	if err != nil {
		return err
	}
	reply, err := decodeReply(raw)
	if err != nil {
		return fmt.Errorf("%s: %w", method, err)
	}
	return unmarshalResult(reply.Result, result)
}

func unmarshalResult(raw json.RawMessage, result any) error {
	if result != nil && (len(raw) == 0 || bytes.Equal(raw, []byte("null")) || json.Unmarshal(raw, result) != nil) {
		return errors.New("unrecognized TRENDnet result fields")
	}
	return nil
}

func (s *session) get(ctx context.Context, template string, result any, page ...int) error {
	params := map[string]any{"Template": template}
	if len(page) == 2 {
		params["From"], params["To"] = page[0], page[1]
	}
	if err := s.rpc(ctx, templateDescription(template), "CommonGet", params, result); err != nil {
		return fmt.Errorf("read %s: %w", template, err)
	}
	return nil
}

func (s *session) fields(ctx context.Context, description, path string, result any) error {
	raw, err := s.client.request(ctx, description, path, url.Values{"Gambit": {s.token}}.Encode(), "")
	if err != nil {
		return err
	}
	reply, err := decodeReply(raw)
	if err != nil {
		return err
	}
	return unmarshalResult(reply.Result, result)
}
