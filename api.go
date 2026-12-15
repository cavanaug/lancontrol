package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/cavanaug/switchctl/internal/drivers"
	"github.com/cavanaug/switchctl/switches"
)

const (
	apiVersion  = 1
	maxAPIInput = 64 << 10
)

var errAPIReported = errors.New("automation request failed")

const apiUsage = `Usage:
  switchctl api [--dry-run] --host HOST [--username USER] [--allow-http] [--verified-only] < mutation.json
  switchctl api {snapshot|device|vlans|interfaces|lags|management_ipv4} --host HOST [--username USER] [--allow-http] [--verified-only]

Mutation requests use JSON on stdin. They execute unless --dry-run is set.
Bare hosts detect HTTP or HTTPS. An explicit URL forces its scheme.
Set SWITCHCTL_PASSWORD for password-authenticated targets.
OpenWrt DSA uses ssh://[USER@]HOST[:PORT][/BRIDGE] and SSH keys.
JetStream local replay uses jetstream-fixture:///absolute/directory.
Use --verified-only to exclude draft profiles and local replay.`

type apiFailure struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *apiFailure) Error() string { return e.Message }

type apiEnvelope struct {
	Version int         `json:"api_version"`
	Data    any         `json:"data,omitempty"`
	Error   *apiFailure `json:"error,omitempty"`
}

func runAPI(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	if asksForHelp(args) || len(args) == 2 && !strings.HasPrefix(args[0], "-") && asksForHelp(args[1:]) {
		_, err := io.WriteString(out, apiUsage+"\n")
		return err
	}
	data, err := executeAPI(ctx, args, in)
	return writeAPIResponse(out, data, err)
}

func writeAPIResponse(out io.Writer, data any, err error) error {
	response := apiEnvelope{Version: apiVersion, Data: data}
	if err != nil {
		response.Data = nil
		response.Error = reportAPIError(err)
	}
	if err := json.NewEncoder(out).Encode(response); err != nil {
		return errors.New("could not write the automation response")
	}
	if response.Error != nil {
		return errAPIReported
	}
	return nil
}

func executeAPI(ctx context.Context, args []string, in io.Reader) (any, error) {
	var operation string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		operation, args = args[0], args[1:]
		if !slices.Contains([]string{"snapshot", "device", "vlans", "interfaces", "lags", "management_ipv4", "plan", "apply"}, operation) {
			return nil, invalidAPI("expected an inventory command or a mutation on stdin; see api --help")
		}
	}
	config, dryRun, err := parseAPIFlags(operation, args)
	if err != nil {
		return nil, err
	}
	var request switches.Mutation
	if isAPIMutation(operation) {
		request, err = readAPIInput(in)
		if err != nil {
			return nil, err
		}
	}
	config.Password = os.Getenv("SWITCHCTL_PASSWORD")
	if config.Password == "" && drivers.RequiresPassword(config.Host) {
		return nil, invalidAPI("set SWITCHCTL_PASSWORD in the environment")
	}
	client, err := switches.Connect(ctx, config)
	if err != nil {
		return nil, err
	}
	defer client.Close()
	switch operation {
	case "snapshot":
		return client.Snapshot(ctx)
	case "device":
		return client.Device(), nil
	case "vlans":
		return client.VLANs(ctx)
	case "interfaces":
		return client.Interfaces(ctx)
	case "lags":
		return client.LAGs(ctx)
	case "management_ipv4":
		return client.ManagementIPv4(ctx)
	default:
		if dryRun {
			return client.Plan(ctx, request)
		}
		return client.Apply(ctx, request)
	}
}

func isAPIMutation(operation string) bool {
	return operation == "" || operation == "plan" || operation == "apply"
}

func parseAPIFlags(operation string, args []string) (switches.Config, bool, error) {
	var config switches.Config
	var input string
	seen := make(map[string]bool)
	for len(args) > 0 {
		key, value, inline := strings.Cut(args[0], "=")
		args = args[1:]
		if seen[key] {
			return config, false, invalidAPI("each automation flag can be supplied only once")
		}
		seen[key] = true
		switch key {
		case "--host", "--username", "--input":
			if !inline {
				if len(args) == 0 || strings.HasPrefix(args[0], "--") {
					return config, false, invalidAPI("expected a value for the automation flag")
				}
				value, args = args[0], args[1:]
			}
			switch key {
			case "--host":
				config.Host = value
			case "--username":
				config.Username = value
			case "--input":
				input = value
			}
		case "--allow-http", "--apply", "--dry-run", "--verified-only":
			if inline {
				return config, false, invalidAPI("automation toggle flags do not take values")
			}
		default:
			return config, false, invalidAPI("unrecognized automation flag or argument")
		}
	}
	config.AllowHTTP = seen["--allow-http"]
	config.VerifiedOnly = seen["--verified-only"]
	if strings.TrimSpace(config.Host) == "" {
		return config, false, invalidAPI("--host is required")
	}
	switch operation {
	case "plan", "apply":
		if input != "-" {
			return config, false, invalidAPI("plan and apply require --input -")
		}
		if seen["--dry-run"] || (operation == "apply") != seen["--apply"] {
			return config, false, invalidAPI("legacy mutations require plan or apply --apply; use api --dry-run for previews")
		}
	case "":
		if (seen["--input"] && input != "-") || seen["--apply"] {
			return config, false, invalidAPI("send the mutation on stdin; use --dry-run to preview")
		}
	default:
		if seen["--input"] || seen["--apply"] || seen["--dry-run"] {
			return config, false, invalidAPI("mutation flags require a mutation request")
		}
	}
	return config, operation == "plan" || seen["--dry-run"], nil
}

func readAPIInput(in io.Reader) (switches.Mutation, error) {
	var wire struct {
		Version int `json:"api_version"`
		switches.Mutation
	}
	data, err := io.ReadAll(io.LimitReader(in, maxAPIInput+1))
	if err != nil || len(data) > maxAPIInput {
		return wire.Mutation, invalidAPI("could not read the request or its size exceeds 64 KiB")
	}
	fields, err := apiObject(data, "api_version", "resource", "action", "vlan", "vlan_mode", "interface", "telnet_cli", "ssh_cli", "management_ipv4")
	if err != nil {
		return wire.Mutation, err
	}
	if vlan, ok := fields["vlan"]; ok {
		if _, err := apiObject(vlan, "vlan_id", "name", "tagged_ports", "untagged_ports"); err != nil {
			return wire.Mutation, err
		}
	}
	if setting, ok := fields["vlan_mode"]; ok {
		if _, err := apiObject(setting, "mode"); err != nil {
			return wire.Mutation, err
		}
	}
	if port, ok := fields["interface"]; ok {
		if _, err := apiObject(port, "port", "pvid", "description", "enabled", "admission"); err != nil {
			return wire.Mutation, err
		}
	}
	if management, ok := fields["management_ipv4"]; ok {
		if _, err := apiObject(management, "mode", "address", "gateway", "name_servers"); err != nil {
			return wire.Mutation, err
		}
	}
	for _, key := range []string{"telnet_cli", "ssh_cli"} {
		if setting, ok := fields[key]; ok {
			if _, err := apiObject(setting, "enabled"); err != nil {
				return wire.Mutation, err
			}
		}
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return wire.Mutation, invalidAPI("invalid automation request field types")
	}
	if wire.Version != apiVersion {
		return wire.Mutation, invalidAPI("request must specify api_version 1")
	}
	if err := switches.ValidateMutation(wire.Mutation); err != nil {
		return wire.Mutation, invalidAPI("expected one valid resource change")
	}
	return wire.Mutation, nil
}

// Reject duplicate keys, unknown fields, and null instead of letting the JSON
// decoder treat them as a write intent or silently turn null into omission.
func apiObject(data []byte, allowed ...string) (map[string]json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return nil, invalidAPI("expected one JSON request object")
	}
	fields := make(map[string]json.RawMessage)
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		if err != nil || !ok || !slices.Contains(allowed, key) || fields[key] != nil {
			return nil, invalidAPI("request contains an unknown or duplicate field")
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil || bytes.Equal(value, []byte("null")) {
			return nil, invalidAPI("request fields must have non-null JSON values")
		}
		fields[key] = value
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') {
		return nil, invalidAPI("expected a complete JSON request object")
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, invalidAPI("expected a single JSON request object")
	}
	return fields, nil
}

func invalidAPI(message string) *apiFailure {
	return &apiFailure{Code: "invalid_request", Message: message}
}

func reportAPIError(err error) *apiFailure {
	var failure *apiFailure
	switch {
	case errors.As(err, &failure):
		return failure
	case errors.Is(err, switches.ErrApplyUncertain):
		return &apiFailure{Code: "apply_uncertain", Message: "A switch write was attempted. Reread running state before retrying."}
	case errors.Is(err, switches.ErrInvalidRequest):
		return invalidAPI("invalid host, credentials configuration, or resource fields")
	case errors.Is(err, switches.ErrNotFound):
		return &apiFailure{Code: "not_found", Message: "The specified resource does not exist."}
	case errors.Is(err, switches.ErrUnsupported):
		return &apiFailure{Code: "unsupported", Message: "This switch profile, operation, or field is unsupported."}
	case errors.Is(err, switches.ErrConflict):
		return &apiFailure{Code: "conflict", Message: "The change conflicts with running state, a switch safety guard, or another apply."}
	default:
		return &apiFailure{Code: "unavailable", Message: "Could not connect to, authenticate with, or read the switch."}
	}
}
