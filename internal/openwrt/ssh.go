package openwrt

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/scrapli/scrapligo/v2/cli"
	"github.com/scrapli/scrapligo/v2/logging"
	"github.com/scrapli/scrapligo/v2/options"

	"github.com/cavanaug/switchctl/internal/switches"
)

//go:embed shell.yaml
var shellProfile []byte

var sshName = regexp.MustCompile(`^[[:alnum:]_][[:alnum:]_.-]*$`)

const readTimeout = 8 * time.Second
const commandBegin = "switchctl-begin"
const commandEnd = "switchctl-end:"

var commandTrailer = regexp.MustCompile(`\n` + commandEnd + `[0-9]{1,3}\r?\n`)

type device struct {
	identity switches.Identity
	localIP  netip.Addr
	bridge   string
	session  *cli.Cli
	mu       sync.Mutex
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
	binary, err := exec.LookPath("ssh")
	if err != nil {
		return nil, errors.New("OpenWrt SSH requires the local ssh executable")
	}
	sshOptions := []options.Option{
		options.WithDefinitionContent("openwrt_shell", shellProfile),
		options.WithTransportBin(),
		options.WithBinTransportBinOverride(binary),
		options.WithBinTransportStrictKey(),
		options.WithBinTransportExtraArgs("-o BatchMode=yes -o PreferredAuthentications=publickey " +
			"-o ForwardAgent=no -o ForwardX11=no -o ClearAllForwardings=yes -o ControlPath=none " +
			"-o PermitLocalCommand=no -o RemoteCommand=none -o SessionType=default -o RequestTTY=force"),
		options.WithBypassInSessionAuth(),
		options.WithUsername(user),
		options.WithTermWidth(2000),
		options.WithOperationTimeout(readTimeout),
		options.WithLogger(func(logging.LogLevel, string) {}),
	}
	if port != 0 {
		sshOptions = append(sshOptions, options.WithPort(port))
	}
	session, err := cli.NewCli(host, sshOptions...)
	if err != nil {
		return nil, fmt.Errorf("initialize OpenWrt SSH transport: %w", err)
	}
	d := &device{session: session, bridge: bridge}
	if _, err := session.Open(ctx); err != nil {
		d.Close()
		return nil, errors.New("OpenWrt SSH connection failed; check the known host key and SSH public-key credentials")
	}
	board, err := d.read(ctx, "board identity", `printf '%s\n' "$SSH_CONNECTION"; ubus call system board`)
	if err != nil {
		d.Close()
		return nil, err
	}
	endpoints, board, _ := strings.Cut(board, "\n")
	d.localIP = sshLocalAddress(endpoints)
	d.identity, err = decodeIdentity(board)
	if err != nil {
		d.Close()
		return nil, err
	}
	if _, err := d.Inventory(ctx); err != nil {
		d.Close()
		return nil, err
	}
	services := switches.Services{VLAN: d, PortVLAN: d, Status: d, Inventory: d, Counters: d, MAC: d}
	if d.localIP.Is4() {
		services.ManagementIPv4Read = d
	}
	return &switches.Connection{Session: d, Family: "OpenWrt DSA", LoginUsername: user, Services: services}, nil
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
	d.closeSession()
}

func (d *device) closeSession() {
	if d.session == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	d.session.Close(ctx, cli.WithForceClose())
	d.session = nil
}

func (d *device) Inventory(ctx context.Context) (switches.Inventory, error) {
	state, _, err := d.readInventory(ctx)
	return state, err
}

func (d *device) readInventory(ctx context.Context) (switches.Inventory, map[string]dsaPort, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	topology, err := d.read(ctx, "DSA topology", topologyCommand)
	if err != nil {
		return switches.Inventory{}, nil, err
	}
	bridge, ports, err := selectBridge(topology, d.bridge)
	if err != nil {
		return switches.Inventory{}, nil, err
	}
	config, err := d.read(ctx, "UCI VLANs", uciCommand)
	if err != nil {
		return switches.Inventory{}, nil, err
	}
	// selectBridge validated the Linux interface name before it is embedded
	// in the fixed read-only netlink query.
	status, err := d.read(ctx, "kernel bridge VLAN table (requires ucode rtnl)", kernelVLANCommand(bridge))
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
		row := switches.PortVLAN{Port: port.Port}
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

func (d *device) read(ctx context.Context, label, command string) (string, error) {
	if d.session == nil {
		return "", errors.New("OpenWrt SSH session is closed")
	}
	// Read through the command's exit status rather than waiting for a
	// shell prompt, which may still be buffered from session startup.
	input := `printf '\n` + commandBegin + `\n'; (` + command + `); printf '\n` + commandEnd + `%s\n' "$?"`
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	result, err := d.readFrame(ctx, input)
	if err != nil {
		d.closeSession()
		return "", fmt.Errorf("could not read OpenWrt %s", label)
	}
	output := strings.ReplaceAll(result, "\r\n", "\n")
	_, framed, found := strings.Cut(output, "\n"+commandBegin+"\n")
	body, trailer, hasTrailer := strings.Cut(framed, "\n"+commandEnd)
	status, _, complete := strings.Cut(trailer, "\n")
	if !found || !hasTrailer || !complete {
		d.closeSession()
		return "", fmt.Errorf("OpenWrt %s command returned incomplete output", label)
	}
	if strings.TrimSpace(status) != "0" {
		return "", fmt.Errorf("OpenWrt %s command failed", label)
	}
	return body, nil
}

func (d *device) readFrame(ctx context.Context, input string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := d.session.WriteAndReturn(input); err != nil {
		return "", err
	}
	const maxOutput = 2 << 20
	const maxTrailer = len(commandEnd) + len("\n255\r\n")
	var output bytes.Buffer
	wait := time.NewTicker(10 * time.Millisecond)
	defer wait.Stop()
	for ctx.Err() == nil {
		chunk, err := d.session.Read()
		if err != nil {
			return "", err
		}
		if len(chunk) == 0 {
			select {
			case <-ctx.Done():
			case <-wait.C:
			}
			continue
		}
		if output.Len()+len(chunk) > maxOutput {
			return "", errors.New("OpenWrt command output exceeds the size limit")
		}
		start := max(0, output.Len()-maxTrailer)
		output.Write(chunk)
		if commandTrailer.Match(output.Bytes()[start:]) {
			return output.String(), nil
		}
	}
	return "", ctx.Err()
}
