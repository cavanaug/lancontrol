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

	"github.com/cavanaug/switchctl/switches"
)

const (
	apiVersion  = 1
	maxAPIInput = 64 << 10
)

var errAPIReported = errors.New("automation request failed")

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
	if len(args) == 0 || !slices.Contains([]string{"snapshot", "device", "vlans", "interfaces", "lags", "plan", "apply"}, args[0]) {
		return nil, invalidAPI("expected one of: snapshot, device, vlans, interfaces, lags, plan, apply")
	}
	operation := args[0]
	config, err := parseAPIFlags(operation, args[1:])
	if err != nil {
		return nil, err
	}
	var request switches.Mutation
	if operation == "plan" || operation == "apply" {
		request, err = readAPIInput(in)
		if err != nil {
			return nil, err
		}
	}
	config.Password = os.Getenv("SWITCHCTL_PASSWORD")
	if config.Password == "" {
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
	case "plan":
		return client.Plan(ctx, request)
	case "apply":
		return client.Apply(ctx, request)
	}
	return nil, switches.ErrInvalidRequest
}

func parseAPIFlags(operation string, args []string) (switches.Config, error) {
	var config switches.Config
	var input string
	seen := make(map[string]bool)
	for len(args) > 0 {
		key, value, inline := strings.Cut(args[0], "=")
		args = args[1:]
		if seen[key] {
			return config, invalidAPI("each automation flag can be supplied only once")
		}
		seen[key] = true
		switch key {
		case "--host", "--username", "--input":
			if !inline {
				if len(args) == 0 || strings.HasPrefix(args[0], "--") {
					return config, invalidAPI("expected a value for the automation flag")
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
		case "--allow-http", "--apply":
			if inline {
				return config, invalidAPI("--allow-http and --apply do not take values")
			}
		default:
			return config, invalidAPI("unrecognized automation flag or argument")
		}
	}
	config.AllowHTTP = seen["--allow-http"]
	if strings.TrimSpace(config.Host) == "" {
		return config, invalidAPI("--host is required")
	}
	if operation == "plan" || operation == "apply" {
		if input != "-" {
			return config, invalidAPI("plan and apply require --input -")
		}
	} else if seen["--input"] {
		return config, invalidAPI("--input is only available for plan and apply")
	}
	if (operation == "apply") != seen["--apply"] {
		return config, invalidAPI("apply requires --apply after the operation; other operations do not accept it")
	}
	return config, nil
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
	fields, err := apiObject(data, "api_version", "resource", "action", "vlan", "interface")
	if err != nil {
		return wire.Mutation, err
	}
	if vlan, ok := fields["vlan"]; ok {
		if _, err := apiObject(vlan, "vlan_id", "name", "tagged_ports", "untagged_ports"); err != nil {
			return wire.Mutation, err
		}
	}
	if port, ok := fields["interface"]; ok {
		if _, err := apiObject(port, "port", "pvid", "description", "enabled", "admission"); err != nil {
			return wire.Mutation, err
		}
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return wire.Mutation, invalidAPI("invalid automation request field types")
	}
	if wire.Version != apiVersion {
		return wire.Mutation, invalidAPI("request must specify api_version 1")
	}
	if err := switches.ValidateMutation(wire.Mutation); err != nil {
		return wire.Mutation, invalidAPI("expected one valid VLAN or interface change")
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
