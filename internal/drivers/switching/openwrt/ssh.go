package openwrt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"github.com/cavanaug/switchctl/internal/firmware"
	"github.com/cavanaug/switchctl/internal/switches"
	"github.com/cavanaug/switchctl/internal/transport/openwrtssh"
	"github.com/cavanaug/switchctl/internal/transport/webmgmt"
)

var sshName = regexp.MustCompile(`^[[:alnum:]_][[:alnum:]_.-]*$`)

type device struct {
	firmware.OpenWrtReleaseSource
	identity     switches.Identity
	localIP      netip.Addr
	bridge       string
	session      *openwrtssh.Session
	mu           sync.Mutex
	verifiedOnly bool
}

func parseTarget(target, username string) (host, user, bridge string, port uint16, err error) {
	invalid := fmt.Errorf("%w: provide ssh://[USER@]HOST[:PORT][/BRIDGE] without a password", switches.ErrInvalidRequest)
	origin, parseErr := url.Parse(target)
	if parseErr != nil || origin.Scheme != "ssh" || strings.ContainsAny(target, "?#") || strings.HasSuffix(origin.Host, ":") {
		return "", "", "", 0, invalid
	}
	host = origin.Hostname()
	if !sshName.MatchString(host) && net.ParseIP(host) == nil {
		return "", "", "", 0, invalid
	}
	if origin.User != nil {
		_, hasPassword := origin.User.Password()
		if hasPassword || origin.User.Username() == "" || (username != "" && username != origin.User.Username()) {
			return "", "", "", 0, invalid
		}
		username = origin.User.Username()
	}
	if username == "" {
		username = "root"
	}
	if !sshName.MatchString(username) {
		return "", "", "", 0, invalid
	}
	bridge = strings.TrimPrefix(origin.Path, "/")
	if bridge != "" && !interfaceName.MatchString(bridge) {
		return "", "", "", 0, invalid
	}
	if rawPort := origin.Port(); rawPort != "" {
		n, parseErr := strconv.ParseUint(rawPort, 10, 16)
		if parseErr != nil || n == 0 {
			return "", "", "", 0, invalid
		}
		port = uint16(n)
	}
	return host, username, bridge, port, nil
}

// SSHAddress validates an OpenWrt target without connecting and returns the
// normalized transport endpoint for callers that detect duplicate targets.
func SSHAddress(target, username string) (string, error) {
	host, _, _, port, err := parseTarget(target, username)
	if err != nil {
		return "", err
	}
	if port == 0 {
		port = 22
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		host = ip.Unmap().String()
	} else {
		host = strings.TrimSuffix(strings.ToLower(host), ".")
	}
	return net.JoinHostPort(host, strconv.Itoa(int(port))), nil
}

func Connect(ctx context.Context, target string, credentials switches.Credentials) (*switches.Connection, error) {
	if _, _, _, _, err := parseTarget(target, ""); err != nil {
		return nil, err
	}
	username, _, err := credentials(false)
	if err != nil {
		return nil, err
	}
	host, user, bridge, port, err := parseTarget(target, username)
	if err != nil {
		return nil, err
	}
	session, err := openwrtssh.Dial(ctx, host, user, port)
	if err != nil {
		return nil, err
	}
	d := &device{session: session, bridge: bridge, verifiedOnly: webmgmt.VerifiedOnly(ctx)}
	board, err := d.readBoard(ctx)
	if err != nil {
		d.Close()
		return nil, err
	}
	d.localIP = board.localIP
	d.identity = board.identity
	d.OpenWrtReleaseSource = board.release
	supported := d.supportsGLMT6000()
	if !supported {
		firmware.WarnOpenWrt(ctx, board.release.Running.Version)
	}
	if _, err := d.Inventory(ctx); err != nil {
		d.Close()
		return nil, err
	}
	services := switches.Services{VLAN: d, PortVLAN: d, Status: d, Inventory: d, Counters: d,
		TrafficCounters: d, CounterDiscards: true, MAC: d, STP: d}
	if matchesGLMT6000(d.identity) && openWrtBuild.MatchString(d.identity.Firmware) && user == "root" && !d.verifiedOnly {
		maintenance := firmwareDevice{session: d.session}
		services.FirmwareImagesRead = maintenance
		if supported {
			services.FirmwareUpgrade = maintenance
		}
	}
	if d.supportsNTP(ctx) {
		services.NTPRead = d
		if user == "root" && !d.verifiedOnly {
			services.NTPWrite = d
		}
	}
	if supported {
		services.IGMP = d
		services.SystemInfoRead = d
		if d.supportsSyslog(ctx) {
			services.SyslogRead, services.SyslogWrite = d, d
			services.ChangeSet = d
			services.SyslogChangeSet = true
		}
		services.ManagementWebRead = d
		if d.supportsManagementWebWrite(ctx) {
			services.ManagementWebWrite = d
			if services.ChangeSet != nil {
				services.ManagementWebChangeSet = true
			}
		}
		if d.localIP.IsValid() {
			services.ManagementIPv6Read = d
		}
	}
	if d.localIP.Is4() {
		services.ManagementIPv4Read = d
	}
	return &switches.Connection{Session: d, Family: "OpenWrt DSA", LoginUsername: user, Services: services}, nil
}

type boardState struct {
	identity switches.Identity
	release  firmware.OpenWrtReleaseSource
	localIP  netip.Addr
}

func (d *device) readBoard(ctx context.Context) (boardState, error) {
	text, err := d.session.Read(ctx, "board identity", `printf '%s\n' "$SSH_CONNECTION"; ubus call system board`)
	if err != nil {
		return boardState{}, err
	}
	endpoints, board, _ := strings.Cut(text, "\n")
	identity, err := decodeIdentity(board)
	return boardState{identity: identity, release: firmware.DecodeOpenWrtReleaseSource(board), localIP: sshLocalAddress(endpoints)}, err
}

func sshLocalAddress(endpoints string) netip.Addr {
	fields := strings.Fields(endpoints)
	if len(fields) == 4 {
		addr, _ := netip.ParseAddr(fields[2])
		return addr.Unmap()
	}
	return netip.Addr{}
}

func decodeIdentity(text string) (switches.Identity, error) {
	var board struct {
		Model   string `json:"model"`
		Board   string `json:"board_name"`
		Release struct {
			Distribution string `json:"distribution"`
			Version      string `json:"version"`
			Revision     string `json:"revision"`
		} `json:"release"`
	}
	if err := json.Unmarshal([]byte(text), &board); err != nil || board.Release.Distribution != "OpenWrt" ||
		board.Model == "" || board.Board == "" || board.Release.Version == "" || board.Release.Revision == "" {
		return switches.Identity{}, fmt.Errorf("%w: SSH target did not report complete OpenWrt board identity", switches.ErrUnsupported)
	}
	id := switches.Identity{
		Brand:    "OpenWrt",
		Model:    board.Model,
		Hardware: board.Board,
		Firmware: board.Release.Version + " " + board.Release.Revision,
	}
	if strings.ContainsFunc(id.Model+id.Hardware+id.Firmware, unicode.IsControl) {
		return switches.Identity{}, errors.New("invalid OpenWrt board identity")
	}
	return id, nil
}

func (d *device) Identity() switches.Identity { return d.identity }

func (d *device) Close() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.session.Close()
}

func (d *device) Inventory(ctx context.Context) (switches.Inventory, error) {
	state, _, err := d.readInventory(ctx)
	return state, err
}

func (d *device) readInventory(ctx context.Context) (switches.Inventory, map[string]dsaPort, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	command := topologyCommand
	if d.supportsGLMT6000() {
		command = stockTopologyCommand
	}
	topology, err := d.session.Read(ctx, "DSA topology", command)
	if err != nil {
		return switches.Inventory{}, nil, err
	}
	bridge, ports, err := selectBridge(topology, d.bridge)
	if err != nil {
		return switches.Inventory{}, nil, err
	}
	config, err := d.session.Read(ctx, "UCI VLANs", uciCommand)
	if err != nil {
		return switches.Inventory{}, nil, err
	}
	// selectBridge validated the Linux interface name before it is embedded
	// in the fixed read-only netlink query.
	status, err := d.session.Read(ctx, "kernel bridge VLAN table (requires ucode rtnl)", kernelVLANCommand(bridge))
	if err != nil {
		return switches.Inventory{}, nil, err
	}
	out, err := decodeInventory(bridge, ports, config, status)
	if err == nil {
		d.bridge = bridge
	}
	return out, ports, err
}

func (d *device) VLANs(ctx context.Context) ([]switches.VLAN, error) {
	state, err := d.Inventory(ctx)
	return state.VLANs, err
}

func (d *device) PortVLANs(ctx context.Context) ([]switches.PortVLAN, error) {
	state, err := d.Inventory(ctx)
	if err != nil {
		return nil, err
	}
	ports := make([]switches.PortVLAN, 0, len(state.Interfaces))
	for _, port := range state.Interfaces {
		row := switches.PortVLAN{Port: port.Port, Isolated: port.Isolated}
		if port.PVID != nil {
			row.PVID = *port.PVID
		}
		ports = append(ports, row)
	}
	return ports, nil
}

func (d *device) PortStatus(ctx context.Context) ([]switches.PortStatus, error) {
	state, topology, err := d.readInventory(ctx)
	if err != nil {
		return nil, err
	}
	return decodePortStatus(state.Interfaces, topology), nil
}
