package switchcli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/cavanaug/switchctl/internal/shellio"
	"github.com/cavanaug/switchctl/internal/switchclient"
	"github.com/cavanaug/switchctl/internal/switches"
)

func runCommand(ctx context.Context, args []string, in *os.File, out, errOut io.Writer) error {
	flags := flag.NewFlagSet("switchctl command", flag.ContinueOnError)
	flags.SetOutput(errOut)
	host := flags.String("host", "", "switch management target")
	username := flags.String("username", "", "switch username (overrides SWITCHCTL_USERNAME)")
	allowHTTP := flags.Bool("allow-http", false, "force plain HTTP for a bare host")
	verifiedOnly := flags.Bool("verified-only", false, "exclude draft profiles and local replay")
	dryRun := flags.Bool("dry-run", false, "preview a write without changing the switch")
	apply := flags.Bool("apply", false, "apply a boot selection, save startup configuration, or reload")
	force := flags.Bool("force", false, "allow a supported protected-port change")
	output := flags.String("output", "simple", "table output: simple or pretty")
	flags.Usage = func() {
		fmt.Fprintln(errOut, `Usage: switchctl command [OPTIONS] COMMAND
       switchctl command [OPTIONS] 'configure session [NAME]
  ... configuration commands ...
commit'

Bare hosts detect HTTP or HTTPS and use SSH for recognized OpenWrt hosts.
An explicit URL forces its scheme.

  show capabilities [all]
  show vlan
  show interfaces status
  show system
  show inventory
  show snmp
  show logging
  show ntp [status]
  show boot-config
  show images [available [detail]]
  show configuration slots
  show spanning-tree configuration
  show spanning-tree bpdu-passthrough
  show visual
  show visual vlan [all]
  show visual lagg
  show ip interface
  show ipv6 interface

Standalone boot selection (requires --apply or --dry-run):
  boot system {image1:|image2:}
  boot startup-config {config1:|config2:} (switchctl extension)

Standalone lifecycle commands (require --apply):
  write memory
  reload

Legacy one-command writes:
  hostname NAME
  no hostname
  snmp-server {contact|location} TEXT
  no snmp-server {contact|location}
  [no] logging host HOST
  vlan dot1q {enable|disable}
  vlan create ID NAME [with {tagged|untagged} ports LIST]
  vlan rename ID NAME
  vlan ID tagged ports LIST
  vlan ID untagged ports LIST
  no vlan ID
  interface PORT switchport pvid ID
  interface PORT switchport accept-frame MODE
  interface PORT [no] switchport isolated
  interface PORT storm-control CLASS level kbps RATE
  interface PORT no storm-control CLASS
  interface PORT qos cos PRIORITY
  interface PORT description TEXT
  interface PORT shutdown
  interface PORT no shutdown
  [no] lldp run
  lldp timer SECONDS
  lldp hold-multiplier COUNT
  spanning-tree mode {rstp|mstp|none} [expected-live-ports PORTS]
  [interface PORT] [no] spanning-tree bpdu-passthrough [expected-live-ports PORTS]
  {telnet_cli|ssh_cli} {enable|disable}`)
		flags.PrintDefaults()
	}
	options, words, err := splitCommandArgs(args)
	if err != nil {
		return err
	}
	if err := flags.Parse(options); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	mode, err := shellio.ParseOutputMode(*output)
	if err != nil {
		return err
	}
	if strings.TrimSpace(*host) == "" || len(words) == 0 {
		return errors.New("command requires --host and a complete command; see command --help")
	}
	sessionCommands, err := parseSessionBlock(words)
	if err != nil {
		return err
	}
	read := strings.EqualFold(words[0], "show")
	lifecycle := lifecycleCommand(words)
	var request switches.Mutation
	if sessionCommands != nil {
		if *dryRun {
			sessionCommands[len(sessionCommands)-1] = append(sessionCommands[len(sessionCommands)-1], "--dry-run")
		}
		if *force {
			sessionCommands[len(sessionCommands)-1] = append(sessionCommands[len(sessionCommands)-1], "--force")
		}
	} else if lifecycle != "" {
		if !*apply || *dryRun || *force {
			return fmt.Errorf("%s requires --apply without --dry-run or --force", lifecycle)
		}
	} else if read {
		if *force {
			return errors.New("--force requires a description-only edit")
		}
		if *dryRun {
			return errors.New("--dry-run is only available for write commands")
		}
		switch strings.ToLower(strings.Join(words, " ")) {
		case "show pending", "show session-config diffs":
			return errors.New("a draft diff requires a configuration session")
		}
	} else {
		var err error
		request, err = parseCommandMutation(words)
		if err != nil {
			return err
		}
		if *force && request.VLAN == nil && request.Interface == nil {
			return errors.New("--force requires a VLAN or interface mutation")
		}
		if err := switchclient.ValidateMutation(request); err != nil {
			return errors.New("invalid write command fields; see command --help")
		}
	}
	boot := request.BootFirmware != nil || request.BootConfig != nil
	if boot && *apply == *dryRun {
		return errors.New("boot selection requires exactly one of --apply or --dry-run")
	}
	if *apply && !boot && lifecycle == "" {
		return errors.New("--apply is only used for standalone boot selection, startup save, or reload")
	}
	c := console{out: shellio.WithOutputMode(out, mode), stdin: in, in: bufio.NewScanner(in), allowHTTP: *allowHTTP, verifiedOnly: *verifiedOnly}
	defer c.disconnect()
	target := []string{*host}
	if *username != "" {
		target = append(target, *username)
	}
	if err := c.openDevice(ctx, target); err != nil {
		return err
	}
	if sessionCommands != nil {
		for i, command := range sessionCommands {
			if err := c.execute(ctx, command); err != nil {
				return fmt.Errorf("configuration command %d: %w", i+1, err)
			}
		}
		return nil
	}
	if read {
		return c.execute(ctx, words)
	}
	if lifecycle != "" {
		return c.executeLifecycle(ctx, lifecycle)
	}
	protectionForce := *force && c.device.PortProtectionForce
	if *force && !protectionForce {
		if request.Interface == nil || !request.Interface.DescriptionOnly() {
			return errors.New("--force requires a description-only edit on this switch profile")
		}
		request.Interface.Force = true
	}
	ctx = withPortWarnings(ctx, protectionForce, func(warning portAdvisory) {
		printPortAdvisory(errOut, warning)
	})
	if request.MSTPInstance != nil {
		if err := c.retryExpiredRead(ctx, func() error { return c.stageMSTConfig(ctx, request) }); err != nil {
			return err
		}
		return c.commit(ctx, *dryRun, false)
	}
	live := c.device.LiveMutationPorts(ctx, request)
	if !*dryRun {
		printLivePortWarning(errOut, live)
	}
	result, err := c.device.Mutate(ctx, request, !*dryRun)
	if *force && !protectionForce && (result.Changed || errors.Is(err, switches.ErrApplyUncertain)) {
		printPortAdvisory(errOut, forcePortAdvisory(request.Interface.Port))
	}
	if err != nil {
		return err
	}
	if !result.Changed {
		_, err := fmt.Fprintln(out, "No changes.")
		return err
	}
	if *dryRun {
		printLivePortWarning(errOut, live)
	}
	before, err := json.Marshal(result.Before)
	if err != nil {
		return err
	}
	after, err := json.Marshal(result.After)
	if err != nil {
		return err
	}
	label := "Applied and verified"
	if *dryRun {
		label = "Would change"
	}
	_, err = fmt.Fprintf(out, "%s:\n- %s\n+ %s\n", label, before, after)
	return err
}

func parseSessionBlock(args []string) ([][]string, error) {
	if !strings.ContainsAny(args[0], "\r\n") {
		if isConfigureSession(args) {
			return nil, errors.New("pass the entire configure session block as one argument")
		}
		return nil, nil
	}
	if len(args) != 1 {
		return nil, errors.New("pass the entire configure session block as one argument")
	}
	var commands [][]string
	for line := range strings.SplitSeq(args[0], "\n") {
		if words := strings.Fields(line); len(words) != 0 {
			commands = append(commands, words)
		}
	}
	if len(commands) < 3 || !isConfigureSession(commands[0]) ||
		!strings.EqualFold(strings.Join(commands[len(commands)-1], " "), "commit") {
		return nil, errors.New("a configuration block must begin with configure session and end with commit")
	}
	for _, words := range commands[1 : len(commands)-1] {
		switch strings.ToLower(words[0]) {
		case "configure", "commit", "abort", "connect", "disconnect", "export", "install", "write", "reload":
			return nil, errors.New("a configuration block can contain only one session and one final commit")
		}
	}
	return commands, nil
}

func splitCommandArgs(args []string) (options, words []string, err error) {
	for len(args) > 0 {
		arg := args[0]
		args = args[1:]
		if arg == "--" {
			words = append(words, args...)
			break
		}
		if arg == "-" || !strings.HasPrefix(arg, "-") {
			words = append(words, arg)
			continue
		}
		options = append(options, arg)
		key, _, inline := strings.Cut(arg, "=")
		switch strings.TrimLeft(key, "-") {
		case "host", "username", "output":
			if inline {
				continue
			}
			if len(args) == 0 || strings.HasPrefix(args[0], "-") {
				return nil, nil, fmt.Errorf("%s requires a value", key)
			}
			options, args = append(options, args[0]), args[1:]
		case "dry-run", "allow-http", "force", "apply":
			if inline {
				return nil, nil, fmt.Errorf("%s does not take a value", key)
			}
		}
	}
	return options, words, nil
}

func parseCommandMutation(words []string) (switches.Mutation, error) {
	if request, handled, err := parseSyslogCommand(words); handled {
		return request, err
	}
	if request, handled, err := parseSystemCommand(words); handled {
		return request, err
	}
	if intent, handled, err := parseLLDPCommand(words); handled {
		return switches.Mutation{Resource: "lldp", Action: "update", LLDP: &intent}, err
	}
	if request, handled, err := parseInfrastructureCommand("", words); handled {
		return request, err
	}
	switch strings.ToLower(words[0]) {
	case "boot":
		return parseBootCommand(words)
	case "vlan", "no":
		return parseVLANCommand(words)
	case "interface":
		return parseInterfaceCommand(words)
	case "telnet_cli", "ssh_cli":
		if len(words) == 2 {
			var enabled bool
			switch strings.ToLower(words[1]) {
			case "enable":
				enabled = true
			case "disable":
			default:
				return switches.Mutation{}, errors.New("expected enable or disable")
			}
			request := switches.Mutation{Resource: strings.ToLower(words[0]), Action: "update"}
			intent := &switches.CLIAccessIntent{Enabled: &enabled}
			if request.Resource == "telnet_cli" {
				request.TelnetCLI = intent
			} else {
				request.SSHCLI = intent
			}
			return request, nil
		}
	}
	return switches.Mutation{}, errors.New("expected a complete write command; see command --help")
}

func parseVLANCommand(words []string) (switches.Mutation, error) {
	if len(words) == 3 && strings.EqualFold(words[0], "vlan") && strings.EqualFold(words[1], "dot1q") {
		switch strings.ToLower(words[2]) {
		case "enable":
			return switches.Mutation{Resource: "vlan_mode", Action: "enable", VLANMode: &switches.VLANModeIntent{Mode: "802.1q"}}, nil
		case "disable":
			return switches.Mutation{Resource: "vlan_mode", Action: "update", VLANMode: &switches.VLANModeIntent{Mode: "none"}}, nil
		default:
			return switches.Mutation{}, errors.New("expected vlan dot1q {enable|disable}")
		}
	}
	request := switches.Mutation{Resource: "vlan", Action: "update", VLAN: &switches.VLANIntent{}}
	if len(words) == 3 && strings.EqualFold(words[0], "no") && strings.EqualFold(words[1], "vlan") {
		request.Action = "delete"
		request.VLAN.ID, _ = strconv.Atoi(words[2])
		return request, nil
	}
	if len(words) >= 4 && strings.EqualFold(words[0], "vlan") {
		switch strings.ToLower(words[1]) {
		case "create", "rename":
			name := strings.Join(words[3:], " ")
			if strings.EqualFold(words[1], "create") {
				request.Action = "create"
				if len(words) >= 5 && strings.EqualFold(words[4], "with") {
					if len(words) < 8 || !strings.EqualFold(words[6], "ports") ||
						(!strings.EqualFold(words[5], "tagged") && !strings.EqualFold(words[5], "untagged")) {
						return switches.Mutation{}, errors.New("expected with tagged ports LIST or with untagged ports LIST")
					}
					name = words[3]
					if err := setCommandMembers(request.VLAN, words[5], strings.Join(words[7:], " ")); err != nil {
						return switches.Mutation{}, err
					}
				}
			}
			request.VLAN.ID, _ = strconv.Atoi(words[2])
			request.VLAN.Name = &name
			return request, nil
		}
		request.VLAN.ID, _ = strconv.Atoi(words[1])
		if strings.EqualFold(words[2], "name") {
			name := strings.Join(words[3:], " ")
			request.VLAN.Name = &name
			return request, nil
		}
		if len(words) >= 5 && strings.EqualFold(words[3], "ports") &&
			(strings.EqualFold(words[2], "tagged") || strings.EqualFold(words[2], "untagged")) {
			if err := setCommandMembers(request.VLAN, words[2], strings.Join(words[4:], " ")); err != nil {
				return switches.Mutation{}, err
			}
			return request, nil
		}
	}
	return switches.Mutation{}, errors.New("expected a complete VLAN command; see command --help")
}

func setCommandMembers(intent *switches.VLANIntent, mode, list string) error {
	members, err := parseMembers(list)
	if err != nil {
		return err
	}
	if strings.EqualFold(mode, "tagged") {
		intent.Tagged = &members
	} else {
		intent.Untagged = &members
	}
	return nil
}

func parseInterfaceCommand(words []string) (switches.Mutation, error) {
	if len(words) < 3 {
		return switches.Mutation{}, errors.New("expected interface PORT and a setting; see command --help")
	}
	if request, handled, err := parsePortPolicy(words[1], words[2:]); handled {
		return request, err
	}
	if request, handled, err := parseInfrastructureCommand(words[1], words[2:]); handled {
		return request, err
	}
	intent := &switches.InterfaceIntent{Port: words[1]}
	switch {
	case len(words) == 5 && strings.EqualFold(words[2], "switchport") && strings.EqualFold(words[3], "pvid"):
		pvid, _ := strconv.Atoi(words[4])
		intent.PVID = &pvid
	case len(words) == 5 && strings.EqualFold(words[2], "switchport") && strings.EqualFold(words[3], "accept-frame"):
		intent.Admission = &words[4]
	case len(words) == 4 && strings.EqualFold(words[2], "switchport") && strings.EqualFold(words[3], "isolated"):
		isolated := true
		intent.Isolated = &isolated
	case len(words) == 5 && strings.EqualFold(words[2], "no") && strings.EqualFold(words[3], "switchport") && strings.EqualFold(words[4], "isolated"):
		isolated := false
		intent.Isolated = &isolated
	case len(words) >= 4 && strings.EqualFold(words[2], "description"):
		description := strings.Join(words[3:], " ")
		intent.Description = &description
	case len(words) == 3 && strings.EqualFold(words[2], "shutdown"):
		enabled := false
		intent.Enabled = &enabled
	case len(words) == 4 && strings.EqualFold(words[2], "no") && strings.EqualFold(words[3], "shutdown"):
		enabled := true
		intent.Enabled = &enabled
	default:
		return switches.Mutation{}, errors.New("expected a complete interface command; see command --help")
	}
	return switches.Mutation{Resource: "interface", Action: "update", Interface: intent}, nil
}

func parseInfrastructureCommand(port string, words []string) (switches.Mutation, bool, error) {
	for _, parse := range []func(string, []string) (switches.Mutation, bool, error){
		parseAdvancedCommand, parseTopologyCommand, parseSnoopingCommand, parsePhysicalCommand,
	} {
		if request, handled, err := parse(port, words); handled {
			return request, true, err
		}
	}
	return switches.Mutation{}, false, nil
}
