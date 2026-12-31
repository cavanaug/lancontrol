package switchcli

import (
	"context"
	"errors"
	"flag"
	"io"
	"os"
	"strings"

	"github.com/cavanaug/lancontrol/internal/shellio"
	"github.com/cavanaug/lancontrol/internal/switchclient"
	"github.com/cavanaug/lancontrol/internal/switches"
)

// LanConsole is the connected wired command surface embedded by lanctl. The
// caller owns the outer shell and manages connect, disconnect and history.
type LanConsole struct{ state console }

// DiscoverLanConsole opens a recognized wired web protocol or local replay.
// For SSH, it returns the resolved SSH target and username, without dialing.
func DiscoverLanConsole(ctx context.Context, host, username string, allowHTTP, verifiedOnly bool, in *os.File, out io.Writer, editor *shellio.Editor) (*LanConsole, string, string, error) {
	lan := &LanConsole{state: console{out: out, stdin: in, editor: editor, allowHTTP: allowHTTP, verifiedOnly: verifiedOnly, hidePanelHost: true}}
	sshTarget, sshUsername, err := lan.state.openTarget(ctx, host, username, username != "", true)
	if err != nil || sshTarget != "" {
		return nil, sshTarget, sshUsername, err
	}
	return lan, "", "", nil
}

// NewLanConsole binds an already qualified connection to the wired console.
func NewLanConsole(connection *switches.Connection, host string, in *os.File, out io.Writer, editor *shellio.Editor) *LanConsole {
	lan := &LanConsole{state: console{out: out, stdin: in, editor: editor, hidePanelHost: true}}
	lan.state.bindDevice(connection, host, "")
	return lan
}

func (s *LanConsole) Execute(ctx context.Context, words []string) error {
	if len(words) == 0 {
		return nil
	}
	if strings.EqualFold(words[0], "connect") || strings.EqualFold(words[0], "disconnect") {
		return errors.New("connection commands belong to the lanctl shell")
	}
	if len(words) == 1 && strings.EqualFold(words[0], "quit") && s.Configuring() {
		words = []string{"exit"}
	}
	return s.state.execute(ctx, words)
}

// VLANShortcut is a validated standalone VLAN mode or rename command. It is
// not part of the connected console's staged command dispatch.
type VLANShortcut struct {
	request       switches.Mutation
	dryRun, force bool
}

func IsVLANShortcut(words []string) bool {
	return len(words) >= 2 && strings.EqualFold(words[0], "vlan") &&
		(strings.EqualFold(words[1], "dot1q") || strings.EqualFold(words[1], "rename"))
}

// ParseVLANShortcut validates the command and its flags before connecting.
func ParseVLANShortcut(words []string, dryRun, force bool) (*VLANShortcut, error) {
	if !IsVLANShortcut(words) {
		return nil, nil
	}
	options, operands, err := splitCommandArgs(words)
	if err != nil {
		return nil, err
	}
	flags := flag.NewFlagSet("VLAN shortcut", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.BoolVar(&dryRun, "dry-run", dryRun, "preview a VLAN mutation")
	flags.BoolVar(&force, "force", force, "allow a supported protected-port change")
	if err := flags.Parse(options); err != nil {
		return nil, err
	}
	request, err := parseVLANCommand(operands)
	if err != nil {
		return nil, err
	}
	if force && request.VLAN == nil {
		return nil, errors.New("--force is not supported for VLAN mode changes")
	}
	if err := switchclient.ValidateMutation(request); err != nil {
		return nil, errors.New("invalid write command fields; see command --help")
	}
	return &VLANShortcut{request: request, dryRun: dryRun, force: force}, nil
}

func (cmd *VLANShortcut) Execute(ctx context.Context, s *LanConsole, stderr io.Writer) error {
	if s == nil || s.Connection() == nil {
		return errors.New("VLAN shortcuts require a wired connection")
	}
	if s.Configuring() || s.Pending() {
		return errors.New("finish or abort the configuration session before running a VLAN shortcut")
	}
	return s.state.executeCommandMutation(ctx, cmd.request, cmd.dryRun, cmd.force, stderr)
}

func (s *LanConsole) Commands() []string { return s.state.completionCommands() }

func (s *LanConsole) ShowLanCapabilities(_ context.Context, all bool, label func(string) string) error {
	return s.state.showCapabilitiesNamed(true, all, label)
}

func (s *LanConsole) Prompt() string    { return s.state.prompt() }
func (s *LanConsole) Pending() bool     { return s.state.pending() }
func (s *LanConsole) Configuring() bool { return s.state.configuring }
func (s *LanConsole) Close()            { s.state.disconnect() }

// Connection exposes the current typed services for composed operations; it
// is nil after disconnect or when a lifecycle action closed the connection.
func (s *LanConsole) Connection() *switches.Connection { return s.state.device }

// LanHistoryAllowed applies the standalone console's credential filtering.
func LanHistoryAllowed(line string) bool { return snmpHistoryAllowed(line) }
