package main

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

	"github.com/cavanaug/switchctl/internal/switches"
	automation "github.com/cavanaug/switchctl/switches"
)

func runCommand(ctx context.Context, args []string, in *os.File, out, errOut io.Writer) error {
	flags := flag.NewFlagSet("switchctl command", flag.ContinueOnError)
	flags.SetOutput(errOut)
	host := flags.String("host", "", "switch management target")
	username := flags.String("username", "", "switch username")
	allowHTTP := flags.Bool("allow-http", false, "force plain HTTP for a bare host")
	dryRun := flags.Bool("dry-run", false, "preview a write without changing the switch")
	flags.Usage = func() {
		fmt.Fprintln(errOut, `Usage: switchctl command [OPTIONS] COMMAND

Bare hosts detect HTTP or HTTPS. An explicit URL forces its scheme.

  show capabilities
  show vlan
  show interfaces status
  vlan dot1q enable
  vlan create ID NAME [with {tagged|untagged} ports LIST]
  vlan rename ID NAME
  vlan ID tagged ports LIST
  vlan ID untagged ports LIST
  no vlan ID
  interface PORT switchport pvid ID
  interface PORT switchport accept-frame MODE
  interface PORT description TEXT
  interface PORT shutdown
  interface PORT no shutdown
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
	if strings.TrimSpace(*host) == "" || len(words) == 0 {
		return errors.New("command requires --host and a complete command; see command --help")
	}
	read := strings.EqualFold(words[0], "show")
	var request switches.Mutation
	if read {
		if *dryRun {
			return errors.New("--dry-run is only available for write commands")
		}
		if strings.EqualFold(strings.Join(words, " "), "show pending") {
			return errors.New("show pending is only available in the interactive shell")
		}
	} else {
		var err error
		request, err = parseCommandMutation(words)
		if err != nil {
			return err
		}
		if err := automation.ValidateMutation(request); err != nil {
			return errors.New("invalid write command fields; see command --help")
		}
	}
	c := console{out: out, stdin: in, in: bufio.NewScanner(in), allowHTTP: *allowHTTP}
	defer c.disconnect()
	target := []string{*host}
	if *username != "" {
		target = append(target, *username)
	}
	if err := c.openDevice(ctx, target); err != nil {
		return err
	}
	if read {
		return c.execute(ctx, words)
	}
	result, err := c.device.Mutate(ctx, request, !*dryRun)
	if err != nil {
		return err
	}
	if !result.Changed {
		_, err := fmt.Fprintln(out, "No changes.")
		return err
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
		case "host", "username":
			if inline {
				continue
			}
			if len(args) == 0 || strings.HasPrefix(args[0], "-") {
				return nil, nil, fmt.Errorf("%s requires a value", key)
			}
			options, args = append(options, args[0]), args[1:]
		case "dry-run", "allow-http":
			if inline {
				return nil, nil, fmt.Errorf("%s does not take a value", key)
			}
		}
	}
	return options, words, nil
}

func parseCommandMutation(words []string) (switches.Mutation, error) {
	switch strings.ToLower(words[0]) {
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
	if len(words) == 3 && strings.EqualFold(words[0], "vlan") && strings.EqualFold(words[1], "dot1q") && strings.EqualFold(words[2], "enable") {
		return switches.Mutation{Resource: "vlan_mode", Action: "enable", VLANMode: &switches.VLANModeIntent{Mode: "802.1q"}}, nil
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
	intent := &switches.InterfaceIntent{Port: words[1]}
	switch {
	case len(words) == 5 && strings.EqualFold(words[2], "switchport") && strings.EqualFold(words[3], "pvid"):
		pvid, _ := strconv.Atoi(words[4])
		intent.PVID = &pvid
	case len(words) == 5 && strings.EqualFold(words[2], "switchport") && strings.EqualFold(words[3], "accept-frame"):
		intent.Admission = &words[4]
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
