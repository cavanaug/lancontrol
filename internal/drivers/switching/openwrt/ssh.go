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
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"github.com/cavanaug/lancontrol/internal/firmware"
	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/sshmgmt"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

var sshName = regexp.MustCompile(`^[[:alnum:]_][[:alnum:]_.-]*$`)

type device struct {
	firmware.OpenWrtReleaseSource
	identity     switches.Identity
	localIP      netip.Addr
	bridge       string
	session      *sshmgmt.OpenWrtSession
	mu           sync.Mutex
	reads        readsnapshot.Cache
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
	session, user, bridge, err := Dial(ctx, target, username)
	if err != nil {
		return nil, err
	}
	connection, err := QualifySession(ctx, session, user, bridge)
	if err != nil {
		session.Close()
	}
	return connection, err
}

// Dial validates the endpoint and opens its authenticated OpenWrt SSH shell.
// The caller owns the session until it supplies it to a qualified connection.
func Dial(ctx context.Context, target, username string) (session *sshmgmt.OpenWrtSession, user, bridge string, err error) {
	host, user, bridge, port, err := parseTarget(target, username)
	if err != nil {
		return nil, "", "", err
	}
	session, err = sshmgmt.DialOpenWrt(ctx, host, user, port)
	return session, user, bridge, err
}

// QualifySession binds DSA services to an already authenticated shell. A
// rejected capability probe leaves closing the session to its caller.
func QualifySession(ctx context.Context, session *sshmgmt.OpenWrtSession, user, bridge string) (*switches.Connection, error) {
	d := &device{session: session, bridge: bridge, verifiedOnly: webmgmt.VerifiedOnly(ctx)}
	board, err := d.readBoard(ctx)
	if err != nil {
		return nil, err
	}
	d.localIP = board.localIP
	d.identity = board.identity
	d.OpenWrtReleaseSource = board.release
	supported := d.supportsGLMT6000()
	if !supported {
		firmware.WarnOpenWrt(ctx, board.release.Running.Version)
	}
	if _, err := d.readInventory(readsnapshot.Bypass(ctx)); err != nil {
		return nil, err
	}
	services := switches.Services{VLAN: d, PortVLAN: d, Status: d, Inventory: d, Counters: d,
		TrafficCounters: d, CounterDiscards: true, MAC: d, STP: d}
	if matchesGLMT6000(d.identity) && openWrtBuild.MatchString(d.identity.Firmware) && user == "root" && !d.verifiedOnly {
		maintenance := firmwareDevice{session: d.session, invalidate: func() { d.reads.Invalidate() }}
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
	text, err := d.session.Command(ctx, "Identify device", `printf '%s\n' "$SSH_CONNECTION"; ubus call system board`)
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
	defer d.reads.Invalidate()
	d.session.Close()
}

// Configuration guards read the native UCI files directly. Keep transaction
// verification live as well, and discard snapshots even on a lost response.
func (d *device) runWriteTransaction(ctx context.Context, description, boot, script string, verify func(context.Context, string)) (string, error) {
	defer d.reads.Invalidate()
	return d.session.RunTransaction(readsnapshot.Bypass(ctx), description, boot, script, verify)
}

type dsaInventory struct {
	inventory switches.Inventory
	status    []switches.PortStatus
}

var dsaInventoryKey = readsnapshot.NewKey[dsaInventory]("openwrt-dsa-inventory")

func (d *device) Inventory(ctx context.Context) (switches.Inventory, error) {
	state, err := d.readInventory(ctx)
	if err != nil {
		return switches.Inventory{}, err
	}
	out := state.inventory
	out.VLANs = copyVLANs(out.VLANs)
	out.Interfaces = slices.Clone(out.Interfaces)
	for i := range out.Interfaces {
		row := &out.Interfaces[i]
		row.PVID, row.Enabled, row.LinkUp = cloneValue(row.PVID), cloneValue(row.Enabled), cloneValue(row.LinkUp)
		row.Isolated, row.Description = cloneValue(row.Isolated), cloneValue(row.Description)
	}
	out.LAGs = slices.Clone(out.LAGs)
	for i := range out.LAGs {
		row := &out.LAGs[i]
		row.Members = slices.Clone(row.Members)
		if row.ActiveMembers != nil {
			members := slices.Clone(*row.ActiveMembers)
			row.ActiveMembers = &members
		}
	}
	return out, nil
}

func (d *device) readInventory(ctx context.Context) (dsaInventory, error) {
	return readsnapshot.Get(ctx, &d.reads, dsaInventoryKey, 0, d.loadInventory)
}

func (d *device) loadInventory(ctx context.Context) (dsaInventory, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	command := topologyCommand
	if d.supportsGLMT6000() {
		command = stockTopologyCommand
	}
	topology, err := d.session.Command(ctx, "Read DSA topology", command)
	if err != nil {
		return dsaInventory{}, err
	}
	bridge, ports, err := selectBridge(topology, d.bridge)
	if err != nil {
		return dsaInventory{}, err
	}
	config, err := d.session.Command(ctx, "Read UCI VLANs", uciCommand)
	if err != nil {
		return dsaInventory{}, err
	}
	// selectBridge validated the Linux interface name before it is embedded
	// in the fixed read-only netlink query.
	status, err := d.session.Command(ctx, "Read bridge VLANs", kernelVLANCommand(bridge))
	if err != nil {
		return dsaInventory{}, fmt.Errorf("read kernel bridge VLAN table (requires ucode rtnl): %w", err)
	}
	out, err := decodeInventory(bridge, ports, config, status)
	if err != nil {
		return dsaInventory{}, err
	}
	d.bridge = bridge
	return dsaInventory{inventory: out, status: decodePortStatus(out.Interfaces, ports)}, nil
}

func (d *device) VLANs(ctx context.Context) ([]switches.VLAN, error) {
	state, err := d.readInventory(ctx)
	return copyVLANs(state.inventory.VLANs), err
}

func (d *device) PortVLANs(ctx context.Context) ([]switches.PortVLAN, error) {
	state, err := d.readInventory(ctx)
	if err != nil {
		return nil, err
	}
	ports := make([]switches.PortVLAN, 0, len(state.inventory.Interfaces))
	for _, port := range state.inventory.Interfaces {
		row := switches.PortVLAN{Port: port.Port, Isolated: cloneValue(port.Isolated)}
		if port.PVID != nil {
			row.PVID = *port.PVID
		}
		ports = append(ports, row)
	}
	return ports, nil
}

func (d *device) PortStatus(ctx context.Context) ([]switches.PortStatus, error) {
	state, err := d.readInventory(ctx)
	if err != nil {
		return nil, err
	}
	status := slices.Clone(state.status)
	for i := range status {
		row := &status[i]
		row.Enabled, row.LinkUp, row.Description = cloneValue(row.Enabled), cloneValue(row.LinkUp), cloneValue(row.Description)
	}
	return status, nil
}

func copyVLANs(vlans []switches.VLAN) []switches.VLAN {
	out := slices.Clone(vlans)
	for i := range out {
		out[i].Tagged, out[i].Untagged = slices.Clone(out[i].Tagged), slices.Clone(out[i].Untagged)
	}
	return out
}

func cloneValue[T any](ptr *T) *T {
	if ptr == nil {
		return nil
	}
	value := *ptr
	return &value
}
