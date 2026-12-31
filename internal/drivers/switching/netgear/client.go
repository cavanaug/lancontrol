// Package netgear implements the Smart Managed Pro JSON web interface.
package netgear

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const (
	family  = "NETGEAR Smart Managed Pro JSON"
	maxBody = 2 << 20
)

type profile struct {
	identity      switches.Identity
	ports, lags   int
	igmpGlobal    bool
	vlanChangeSet bool
	services      func(*device) switches.Services
}

func (p profile) matches(id switches.Identity) bool {
	return id.Model == p.identity.Model && id.Firmware == p.identity.Firmware
}

var profiles = []profile{{
	identity: switches.Identity{
		Brand: "NETGEAR", Model: "GS308T", Hardware: "not reported", Firmware: "1.0.5.12",
	},
	ports: 8, lags: 8, igmpGlobal: true, vlanChangeSet: true,
	services: func(d *device) switches.Services {
		return switches.Services{
			Status: d, LLDP: d, LLDPLocal: d, VLAN: d, PortVLAN: d, LAG: d,
			InterfaceDescRead: d,
			MAC:               d, Counters: d, TrafficCounters: d, STP: d, RSTPConfigRead: d, MSTPRead: d, IGMP: d,
			IGMPGroupsRead: d, IGMPFastLeaveRead: d, Loop: d, LoopConfigRead: d, LoopPortsRead: d,
			VLANWrite: d, InterfaceWrite: d, TelnetCLIWrite: d, SSHCLIWrite: d,
			ManagementIPv4Read: d,
			SystemInfoRead:     d, NTPRead: d,
		}
	},
}}

type device struct {
	snapshots    readsnapshot.Cache
	origin       *url.URL
	client       *http.Client
	profile      profile
	session      []byte
	key          *rsa.PublicKey
	portLabels   []string
	serial       string
	verifiedOnly bool
	systemWrite  bool
	rebootMAC    string
	credentials  switches.Credentials
}

func Connect(ctx context.Context, target string, allowHTTP bool, credentials switches.Credentials) (*switches.Connection, error) {
	d, err := openWeb(ctx, target, allowHTTP, credentials)
	if err != nil {
		return nil, err
	}
	conn := &switches.Connection{
		Session: d, Family: family, Services: d.profile.services(d),
	}
	if id := d.Identity(); id.Model == "GS308T" && id.Firmware == "1.0.5.12" && id.Boot == "1.0.0.1" {
		conn.MirroringRead = d
		if !d.verifiedOnly && d.serial != "" {
			conn.MirroringWrite = d
		}
		conn.FirmwareFeatures = switches.FirmwareMirroring | switches.FirmwareQoS |
			switches.FirmwarePortQoS | switches.FirmwareDHCPSnooping |
			switches.FirmwareLLDPConfig | switches.FirmwareStormControl | switches.FirmwareLAGConfig |
			switches.FirmwareCableTest | switches.FirmwareLoopConfig | switches.FirmwareSyslog
	}
	if d.systemWrite {
		conn.SystemSettingsWrite = d
	}
	if d.Identity().Boot == "1.0.0.1" && d.serial != "" && !d.verifiedOnly {
		conn.CableTest = d
	}
	if d.rebootMAC != "" {
		conn.Reboot = d
	}
	if d.startupSaveAvailable() {
		conn.StartupConfigRead, conn.StartupSave = d, d
		conn.Backup = d
	}
	if !d.verifiedOnly || verifiedManagementIPv4Profile(d.Identity()) {
		conn.ManagementIPv4Plan = d
		if d.serial != "" {
			conn.ManagementIPv4Write = d
		}
	}
	if !d.verifiedOnly {
		conn.SyslogRead, conn.SyslogWrite = d, d
		if d.serial != "" && d.Identity().Boot == loopProtectionBoot {
			conn.LoopConfigWrite = d
		}
		conn.FirmwareBootRead, conn.FirmwareBootWrite = d, d
		if d.profile.vlanChangeSet {
			conn.ChangeSet = d
			conn.ConfigCopyWrites = switches.CopyVLAN
		}
	} else {
		conn.SyslogCapabilityError = switches.VerificationRequired("Remote syslog")
	}
	conn.ManagementWebRead = d
	if d.serial != "" {
		conn.ManagementWebWrite = d
	}
	if d.serial != "" && (!d.verifiedOnly || d.verifiedNTPWriter()) {
		conn.NTPWrite = d
	}
	if d.profile.igmpGlobal {
		conn.IGMPConfigRead = d
		if !d.verifiedOnly {
			conn.IGMPConfigWrite = d
		}
	}
	conn.BindStagedEdits()
	return conn, nil
}

func openWeb(ctx context.Context, target string, allowHTTP bool, credentials switches.Credentials) (*device, error) {
	origin, err := webmgmt.Origin(target, allowHTTP)
	if err != nil {
		return nil, err
	}
	client, err := webmgmt.Client(ctx, false)
	if err != nil {
		return nil, err
	}
	d := &device{origin: origin, client: client, verifiedOnly: webmgmt.VerifiedOnly(ctx), credentials: credentials}
	connected := false
	defer func() {
		if !connected {
			d.Close()
		}
	}()

	var login struct{ Model, Title string }
	if err := d.get(ctx, "home_login", &login); err != nil {
		var status httpStatus
		if errors.Is(err, errBadJSON) || (errors.As(err, &status) && status.code < 500) {
			return nil, switches.ErrNoMatch
		}
		return nil, err
	}
	recognized := false
	for _, candidate := range profiles {
		if login.Model == candidate.identity.Model && login.Title == "NETGEAR "+candidate.identity.Model {
			recognized = true
			break
		}
	}
	if !recognized {
		return nil, switches.ErrNoMatch
	}
	_, password, err := credentials(false)
	if err != nil {
		return nil, err
	}
	if err := d.login(ctx, password); err != nil {
		return nil, err
	}

	info, record, err := d.readIdentityRecord(ctx)
	if err != nil {
		return nil, fmt.Errorf("read authenticated NETGEAR identity: %w", err)
	}
	for _, candidate := range profiles {
		if info.Model == login.Model && candidate.matches(info) {
			if d.profile.ports != 0 {
				return nil, errors.New("ambiguous NETGEAR device profile")
			}
			d.profile = candidate
		}
	}
	if d.profile.ports == 0 {
		return nil, fmt.Errorf("%w: NETGEAR %s authenticated model or firmware", switches.ErrUnsupported, login.Model)
	}
	d.profile.identity.Boot = info.Boot
	if err := d.loadPortLabels(ctx); err != nil {
		return nil, err
	}
	var system nativeSystemInfo
	if json.Unmarshal(record, &system) == nil {
		d.systemWrite = !d.verifiedOnly && system.configurable(d.serial)
		d.rebootMAC = system.rebootIdentityMAC(d.serial)
	}
	connected = true
	return d, nil
}

func (d *device) RenewSession(ctx context.Context, credentials switches.Credentials) error {
	defer d.snapshots.Invalidate()
	fresh, err := openWeb(readsnapshot.Bypass(ctx), d.origin.String(), true, credentials)
	if err != nil {
		return err
	}
	if !d.profile.matches(fresh.Identity()) || strings.TrimSpace(d.serial) == "" || fresh.serial != d.serial {
		fresh.Close()
		return fmt.Errorf("%w: could not verify the original NETGEAR identity", switches.ErrConflict)
	}
	// The replacement is already authenticated. Discard the expired local
	// session without sending a logout after the replacement login.
	d.releaseTransport()
	d.client, d.session, d.key = fresh.client, fresh.session, fresh.key
	d.profile.identity.Boot = fresh.Identity().Boot
	return nil
}

func (d *device) Identity() switches.Identity { return d.profile.identity }

func (d *device) readIdentity(ctx context.Context) (switches.Identity, error) {
	info, _, err := d.readIdentityRecord(ctx)
	return info, err
}

func (d *device) Close() {
	defer d.snapshots.Invalidate()
	if d.key != nil && d.profile.ports != 0 {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		var home homeInfo
		if err := d.get(ctx, "home_home", &home); err == nil && home.Model == d.profile.identity.Model &&
			(d.serial == "" || home.Serial == d.serial) && validFormToken(home.XSRF) {
			var reply struct{ Status string }
			_ = d.postForm(ctx, "home_logout", "empty=1", home.XSRF, &reply)
		}
		cancel()
	}
	d.releaseTransport()
}

func (d *device) releaseTransport() {
	clear(d.session)
	d.session, d.key = nil, nil
	d.client.CloseIdleConnections()
	d.client.Jar = nil
}

func (d *device) login(ctx context.Context, password string) error {
	encoded, err := nativePassword(password)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	var start struct {
		AuthID json.RawMessage `json:"authId"`
	}
	form := "pwd=" + url.QueryEscape(encoded) + "&password=" + url.QueryEscape(password) +
		"&err_flag=0&err_msg=&submt="
	if err := d.postLogin(ctx, "home_loginAuth", form, &start); err != nil {
		return err
	}
	var authID string
	if err := json.Unmarshal(start.AuthID, &authID); err != nil {
		var number json.Number
		if err := json.Unmarshal(start.AuthID, &number); err == nil {
			authID = string(number)
		}
	}
	if authID == "" || len(authID) > 128 {
		return errors.New("NETGEAR login did not issue an authentication ID")
	}
	for attempt := 0; attempt < 6; attempt++ {
		if attempt != 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Second):
			}
		}
		var reply struct {
			Data struct {
				Status     string `json:"status"`
				Session    string `json:"sess"`
				FirstLogin *bool  `json:"firstLogin"`
			} `json:"data"`
		}
		if err := d.postLogin(ctx, "home_loginStatus", "authId="+url.QueryEscape(authID), &reply); err != nil {
			return err
		}
		switch reply.Data.Status {
		case "fail":
			return fmt.Errorf("NETGEAR: %w", switches.ErrLoginRejected)
		case "ok":
			if reply.Data.FirstLogin == nil {
				return errors.New("NETGEAR login did not report first-login status")
			}
			if *reply.Data.FirstLogin {
				return errors.New("NETGEAR requires first-login setup in the web UI")
			}
			return d.setSession(reply.Data.Session)
		}
	}
	return errors.New("NETGEAR login did not finish")
}

func nativePassword(password string) (string, error) {
	chars := []rune(password)
	if len(chars) == 0 || len(chars) > 20 ||
		strings.ContainsFunc(password, func(r rune) bool { return r > 0xffff }) {
		return "", errors.New("NETGEAR web login requires a password of 1–20 BMP characters")
	}
	// This profile's stock web login puts the reversed password at fixed
	// positions and fills the remaining slots with alphanumeric characters.
	random := make([]byte, 320)
	if _, err := rand.Read(random); err != nil {
		return "", err
	}
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	encoded := make([]rune, len(random))
	for i, value := range random {
		encoded[i] = rune(alphabet[int(value)%len(alphabet)])
	}
	for i, char := range chars {
		encoded[7*(len(chars)-i)-1] = char
	}
	encoded[122] = rune('0' + len(chars)/10)
	encoded[288] = rune('0' + len(chars)%10)
	return string(encoded), nil
}

func (d *device) setSession(encoded string) error {
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(data) < 37 || string(data[32:37]) != "10001" {
		return errors.New("unrecognized NETGEAR session envelope")
	}
	publicModulus := bytes.TrimRight(data[37:], "\x00")
	if len(publicModulus) != 256 {
		return errors.New("unrecognized NETGEAR session public key")
	}
	modulus, ok := new(big.Int).SetString(string(publicModulus), 16)
	if !ok || modulus.BitLen() != 1024 || modulus.Bit(0) == 0 {
		return errors.New("invalid NETGEAR session public key")
	}
	d.session = data[:32]
	d.key = &rsa.PublicKey{N: modulus, E: 65537}
	return nil
}

func (d *device) postLogin(ctx context.Context, command, form string, result any) error {
	return d.postForm(ctx, command, form, "undefined", result)
}

func (d *device) postForm(ctx context.Context, command, form, xsrf string, result any) error {
	// The stock UI serializes this form as the key of a JSON object. The
	// firmware expects literal form separators, not HTML-escaped ampersands.
	var data bytes.Buffer
	encoder := json.NewEncoder(&data)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(map[string]struct{}{"_ds=1&" + form + "&xsrf=" + url.QueryEscape(xsrf) + "&_de=1": {}}); err != nil {
		return err
	}
	return d.request(ctx, command, bytes.TrimSuffix(data.Bytes(), []byte("\n")), result)
}

func (d *device) get(ctx context.Context, command string, result any) error {
	var envelope struct {
		Data   json.RawMessage `json:"data"`
		Logout json.RawMessage `json:"logout"`
	}
	if err := d.request(ctx, command, nil, &envelope); err != nil {
		return err
	}
	if len(envelope.Logout) != 0 {
		return switches.ErrSessionExpired
	}
	if len(envelope.Data) == 0 || bytes.Equal(envelope.Data, []byte("null")) ||
		json.Unmarshal(envelope.Data, result) != nil {
		return fmt.Errorf("invalid NETGEAR data for %s: %w", command, errBadJSON)
	}
	return nil
}

var errBadJSON = errors.New("unexpected JSON response")

type httpStatus struct {
	command string
	code    int
}

func (s httpStatus) Error() string {
	return fmt.Sprintf("NETGEAR %s returned HTTP %d", s.command, s.code)
}

func (d *device) request(ctx context.Context, command string, body []byte, result any) error {
	method, path := http.MethodGet, "/cgi/get.cgi"
	if body != nil {
		method, path = http.MethodPost, "/cgi/set.cgi"
	}
	query := "cmd=" + command + "&dummy=" + strconv.FormatInt(time.Now().UnixMilli(), 10)
	hash := md5.Sum([]byte(query))
	target := d.origin.String() + path + "?" + query + "&bj4=" + hex.EncodeToString(hash[:])
	req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
	if err != nil {
		return errors.New("could not create NETGEAR request")
	}
	req.Header.Set("Referer", d.origin.String()+"/")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if d.key != nil {
		ciphertext, err := rsa.EncryptPKCS1v15(rand.Reader, d.key, d.session)
		if err != nil {
			return errors.New("could not encode NETGEAR session header")
		}
		req.Header.Set("X-CSRF-XSID", base64.StdEncoding.EncodeToString(ciphertext))
	}
	if body != nil {
		// An attempted native write may change the live tables even if its
		// response is lost. Also covers logout and lifecycle actions.
		defer d.snapshots.Invalidate("configuration")
	}
	response, err := webmgmt.Do(d.client, req, commandDescription(command, method))
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("NETGEAR %s request failed", command)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return httpStatus{command, response.StatusCode}
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxBody+1))
	if err != nil || len(data) > maxBody {
		return fmt.Errorf("could not read complete NETGEAR %s response", command)
	}
	if err := json.Unmarshal(data, result); err != nil {
		return fmt.Errorf("NETGEAR %s: %w", command, errBadJSON)
	}
	return nil
}
