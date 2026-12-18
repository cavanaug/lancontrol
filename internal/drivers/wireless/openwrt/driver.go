package openwrt

import (
	"context"
	"encoding/json"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/cavanaug/switchctl/internal/firmware"
	"github.com/cavanaug/switchctl/internal/transport/openwrtssh"
	"github.com/cavanaug/switchctl/internal/wireless"
)

type runner interface {
	Read(context.Context, string, string) (string, error)
	Close()
}

const (
	qualifiedBoard     = firmware.GLMT6000Board
	qualifiedFirmware  = firmware.GLMT6000Firmware
	qualified5GHzRadio = "radio1"
)

type Device struct {
	session               runner
	identity              wireless.Device
	bands                 []wireless.Band
	scanCapable           bool
	radioWriteCapable     bool
	ppskCapable           bool
	credentialVLANCapable bool
}

var sshNamePattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)

func parseTarget(target, username string) (host, user string, port uint16, err error) {
	invalid := &wireless.Failure{Code: "invalid_request", Message: "provide a hostname or ssh://[USER@]HOST[:PORT] without a path or password"}
	explicit := strings.HasPrefix(target, "ssh://")
	if !explicit {
		if addr, err := netip.ParseAddr(target); err == nil && addr.Is6() && addr.Zone() == "" {
			target = "[" + target + "]"
		}
		target = "ssh://" + target
	}
	endpoint, err := url.Parse(target)
	if err != nil || endpoint.Scheme != "ssh" || endpoint.Path != "" ||
		strings.ContainsAny(target, "?#") || strings.HasSuffix(endpoint.Host, ":") {
		return "", "", 0, invalid
	}
	host = endpoint.Hostname()
	addr, ipErr := netip.ParseAddr(host)
	if !sshNamePattern.MatchString(host) && (ipErr != nil || addr.Zone() != "") {
		return "", "", 0, invalid
	}
	if strings.HasPrefix(endpoint.Host, "[") && (ipErr != nil || !addr.Is6()) {
		return "", "", 0, invalid
	}
	if endpoint.User != nil {
		user = endpoint.User.Username()
		_, hasPassword := endpoint.User.Password()
		if !explicit || hasPassword || user == "" || (username != "" && username != user) {
			return "", "", 0, invalid
		}
		username = user
	}
	if username == "" {
		username = "root"
	}
	if !sshNamePattern.MatchString(username) {
		return "", "", 0, invalid
	}
	if rawPort := endpoint.Port(); rawPort != "" {
		value, err := strconv.ParseUint(rawPort, 10, 16)
		if err != nil || value == 0 {
			return "", "", 0, invalid
		}
		port = uint16(value)
	}
	return host, username, port, nil
}

// Open qualifies an authenticated OpenWrt wireless endpoint over SSH.
func Open(ctx context.Context, target, username string) (*Device, error) {
	host, user, port, err := parseTarget(target, username)
	if err != nil {
		return nil, err
	}
	session, err := openwrtssh.Dial(ctx, host, user, port)
	if err != nil {
		return nil, wireless.Unavailable("OpenWrt SSH connection failed; check the host key and SSH public-key credentials")
	}
	return qualify(ctx, session)
}

func qualify(ctx context.Context, session runner) (_ *Device, err error) {
	d := &Device{session: session}
	defer func() {
		if err != nil {
			d.Close()
		}
	}()
	text, err := d.read(ctx, "board identity", "ubus call system board")
	if err != nil {
		return nil, err
	}
	var board struct {
		Model    string `json:"model"`
		Board    string `json:"board_name"`
		Hostname string `json:"hostname"`
		Release  struct {
			Distribution string `json:"distribution"`
			Version      string `json:"version"`
			Revision     string `json:"revision"`
		} `json:"release"`
	}
	if json.Unmarshal([]byte(text), &board) != nil || board.Release.Distribution != "OpenWrt" ||
		board.Model == "" || board.Board == "" || board.Release.Version == "" || board.Release.Revision == "" ||
		strings.ContainsFunc(board.Model+board.Board+board.Release.Version+board.Release.Revision, unicode.IsControl) {
		return nil, wireless.Unsupported("SSH endpoint did not report complete OpenWrt board identity")
	}
	firmware.WarnOpenWrt(ctx, board.Release.Version)
	snapshot, err := d.readSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	if len(snapshot.radios) == 0 {
		return nil, wireless.Unsupported("OpenWrt endpoint has no configured wireless radios")
	}
	if _, err := d.interfaceInfo(ctx); err != nil {
		return nil, err
	}
	d.identity = wireless.Device{
		Vendor: "OpenWrt", Model: board.Model, Board: board.Board,
		Firmware: board.Release.Version + " " + board.Release.Revision,
		Country:  snapshot.country(),
	}
	if !strings.ContainsFunc(board.Hostname, unicode.IsControl) {
		d.identity.Hostname = board.Hostname
	}
	d.bands = snapshot.bands()
	radio := snapshot.radios[qualified5GHzRadio]
	d.scanCapable = radio.Band == "5g"
	d.radioWriteCapable = radio.Band == "5g" && radio.Country == ""
	d.ppskCapable = d.probePPSK(ctx)
	d.credentialVLANCapable = d.probeCredentialVLAN(ctx)
	return d, nil
}

func (d *Device) Device(context.Context) (wireless.Device, error) { return d.identity, nil }

func (d *Device) Capabilities(context.Context) (wireless.Capabilities, error) {
	// These RF sources were verified on this board and exact firmware build.
	rf := d.identity.Board == qualifiedBoard && d.identity.Firmware == qualifiedFirmware
	caps := wireless.Capabilities{
		Bands: append([]wireless.Band{}, d.bands...),
		WLANs: true, Radios: true, Clients: rf, Survey: rf, Neighbors: rf, Scan: rf && d.scanCapable,
	}
	d.addWriteCapabilities(&caps)
	return caps, nil
}

func (d *Device) Close() { d.session.Close() }

// Native diagnostics may contain configuration and are never returned to callers.
func (d *Device) read(ctx context.Context, label, command string) (string, error) {
	text, err := d.session.Read(ctx, label, command)
	if err != nil {
		return "", wireless.Unavailable("could not read OpenWrt " + label)
	}
	return text, nil
}
