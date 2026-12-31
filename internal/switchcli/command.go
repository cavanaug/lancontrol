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

	"github.com/cavanaug/lancontrol/internal/shellio"
	"github.com/cavanaug/lancontrol/internal/switchclient"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func runCommand(ctx context.Context, args []string, in *os.File, out, errOut io.Writer) error {
	flags := flag.NewFlagSet("lanctl command", flag.ContinueOnError)
	flags.SetOutput(errOut)
	host := flags.String("host", "", "switch management target")
	username := flags.String("username", "", "switch username (overrides LANCONTROL_USERNAME)")
	allowHTTP := flags.Bool("allow-http", false, "force plain HTTP for a bare host")
	verifiedOnly := flags.Bool("verified-only", false, "exclude draft profiles and local replay")
	dryRun := flags.Bool("dry-run", false, "preview a write without changing the switch")
	apply := flags.Bool("apply", false, "confirm a standalone boot, lifecycle, or cable test action")
	force := flags.Bool("force", false, "allow a supported protected-port change")
	output := flags.String("output", "simple", "table output: simple or pretty")
	flags.Usage = func() {
		fmt.Fprintln(errOut, `Usage: lanctl command [OPTIONS] COMMAND
       lanctl command [OPTIONS] 'configure session [NAME]
  ... configuration commands ...
commit'

Bare hosts detect HTTP or HTTPS and use SSH for recognized OpenWrt hosts.
An explicit URL forces its scheme.

  show capabilities [all]
  show running-config
  show startup-config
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
  show visual poe
  show visual vlan [all]
  show visual lagg
  show ip interface
  show ipv6 interface
  copy client:PATH running-config {--dry-run|--apply}

Standalone boot selection (requires --apply or --dry-run):
  boot system {image1:|image2:}
  boot startup-config {config1:|config2:} (lanctl extension)

Standalone lifecycle commands (require --apply):
  write memory
  reload

Standalone diagnostics (require --apply):
  test l1 cable base-t interfaces [Ethernet] PORT
  test cable interface PORT (alias)

Legacy one-command writes:
  hostname NAME
  no hostname
  snmp-server {contact|location} TEXT
  no snmp-server {contact|location}
  logging host HOST [add PORT protocol udp]
  no logging host HOST
  ntp server HOST [version N]
  no ntp server HOST
  vlan dot1q {enable|disable}
  vlan create ID NAME [with tagged ports LIST]
  vlan rename ID NAME
  vlan ID tagged ports LIST
  no vlan ID
  interface PORT switchport access vlan ID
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
	testPort := cableTestPort(words)
	copyConfig := strings.EqualFold(words[0], "copy")
	var request switches.Mutation
	if sessionCommands != nil {
		if *dryRun {
			sessionCommands[len(sessionCommands)-1] = append(sessionCommands[len(sessionCommands)-1], "--dry-run")
		}
		if *force {
			sessionCommands[len(sessionCommands)-1] = append(sessionCommands[len(sessionCommands)-1], "--force")
		}
	} else if copyConfig {
		if len(words) != 3 || *dryRun == *apply || *force {
			return fmt.Errorf("usage: %s {--dry-run|--apply}", copyRunningConfigCommand)
		}
	} else if testPort != "" {
		if !*apply || *dryRun || *force {
			return fmt.Errorf("%s requires --apply without --dry-run or --force", cableTestCommand)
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
	if *apply && !boot && lifecycle == "" && testPort == "" && !copyConfig {
		return errors.New("--apply is only used for standalone boot, lifecycle, configuration copy, or cable test actions")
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
		if *dryRun {
			ctx = shellio.WithPreviewOnly(ctx)
		}
		for i, command := range sessionCommands {
			if stagedBlockEdit(command) && (!c.configuring || c.liveConfig || c.configSession == "") {
				return fmt.Errorf("configuration command %d: staged edits require staged configuration mode", i+1)
			}
			if err := c.execute(ctx, command); err != nil {
				return fmt.Errorf("configuration command %d: %w", i+1, err)
			}
		}
		return nil
	}
	if read {
		return c.execute(ctx, words)
	}
	if copyConfig {
		option := "--dry-run"
		if *apply {
			option = "--apply"
		}
		return c.copyRunningConfig(ctx, append(words[1:], option))
	}
	if lifecycle != "" {
		return c.executeLifecycle(ctx, lifecycle)
	}
	if testPort != "" {
		return c.executeCableTest(ctx, testPort)
	}
	return c.executeCommandMutation(ctx, request, *dryRun, *force, errOut)
}

func (c *console) executeCommandMutation(ctx context.Context, request switches.Mutation, dryRun, force bool, errOut io.Writer) error {
	if !dryRun {
		if err := shellio.CheckApply(ctx); err != nil {
			return err
		}
	}
	if err := c.checkMirrorClear(request.Mirror); err != nil {
		return err
	}
	protectionForce := force && c.device.PortProtectionForce
	if force && !protectionForce {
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
		return c.commit(ctx, dryRun, false)
	}
	if request.AccessVLAN != nil {
		if err := c.stageAccessVLAN(ctx, request); err != nil {
			return err
		}
		return c.commit(ctx, dryRun, false)
	}
	live := c.device.LiveMutationPorts(ctx, request)
	if !dryRun {
		printLivePortWarning(errOut, live)
	}
	result, err := c.device.Mutate(ctx, request, !dryRun)
	for _, warning := range result.Warnings {
		fmt.Fprintf(errOut, "Warning: %s\n", warning)
	}
	if force && !protectionForce && (result.Changed || errors.Is(err, switches.ErrApplyUncertain)) {
		printPortAdvisory(errOut, forcePortAdvisory(request.Interface.Port))
	}
	if err != nil {
		return err
	}
	if !result.Changed {
		_, err := fmt.Fprintln(c.out, "No changes.")
		return err
	}
	if dryRun {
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
	if dryRun {
		label = "Would change"
	}
	_, err = fmt.Fprintf(c.out, "%s:\n- %s\n+ %s\n", label, before, after)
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
	last := len(commands) - 1
	if len(commands) < 3 || !isConfigureSession(commands[0]) || len(commands[0]) > 3 ||
		len(commands[last]) != 1 || !strings.EqualFold(commands[last][0], "commit") {
		return nil, errors.New("a configuration block must begin with configure session [NAME] and end with a single commit")
	}
	for i, words := range commands[1:last] {
		if !stagedBlockCommand(words) {
			return nil, fmt.Errorf("configuration block command %d: only staged edits, reads, and mode navigation are allowed before the final commit", i+2)
		}
	}
	return commands, nil
}

// Match the legacy console's token boundaries. Only staged verbs, reads, and
// exact navigation commands may be dispatched from the body of a block.
func stagedBlockCommand(words []string) bool {
	switch strings.ToLower(words[0]) {
	case "exit", "end", "help", "?":
		return len(words) == 1
	case "show":
		return len(words) > 1
	default:
		return stagedBlockEdit(words)
	}
}

func stagedBlockEdit(words []string) bool {
	if strings.EqualFold(words[0], "no") {
		words = words[1:]
	}
	if len(words) == 0 {
		return false
	}
	switch strings.ToLower(words[0]) {
	case "description", "hostname", "interface", "ip", "ipv6", "lacp", "lldp", "logging",
		"loop-protection", "management", "mld", "monitor", "name", "ntp", "poe", "port-channel",
		"qos", "shutdown", "snmp-server", "spanning-tree", "storm-control", "switchport", "tagged", "vlan":
		return true
	default:
		return false
	}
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
	if request, handled, err := parseManagementWebCommand(words); handled {
		return request, err
	}
	if request, handled, err := parseNTPCommand(words); handled {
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
					if len(words) < 8 || !strings.EqualFold(words[5], "tagged") || !strings.EqualFold(words[6], "ports") {
						return switches.Mutation{}, errors.New("expected with tagged ports LIST")
					}
					name = words[3]
					if err := setCommandTaggedMembers(request.VLAN, strings.Join(words[7:], " ")); err != nil {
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
		if len(words) >= 5 && strings.EqualFold(words[2], "tagged") && strings.EqualFold(words[3], "ports") {
			if err := setCommandTaggedMembers(request.VLAN, strings.Join(words[4:], " ")); err != nil {
				return switches.Mutation{}, err
			}
			return request, nil
		}
	}
	return switches.Mutation{}, errors.New("expected a complete VLAN command; see command --help")
}

func setCommandTaggedMembers(intent *switches.VLANIntent, list string) error {
	members, err := parseMembers(list)
	if err != nil {
		return err
	}
	intent.Tagged = &members
	return nil
}

func parseInterfaceCommand(words []string) (switches.Mutation, error) {
	if len(words) < 3 {
		return switches.Mutation{}, errors.New("expected interface PORT and a setting; see command --help")
	}
	if isAccessVLANCommand(words[2:]) {
		return parseAccessVLANCommand(words[1], words[2:])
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
