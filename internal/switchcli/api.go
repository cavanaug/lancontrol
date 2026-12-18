package switchcli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/cavanaug/switchctl/internal/drivers/switching"
	"github.com/cavanaug/switchctl/internal/firmware"
	"github.com/cavanaug/switchctl/internal/switchclient"
)

const (
	apiVersion  = 1
	maxAPIInput = 64 << 10
)

var errAPIReported = errors.New("automation request failed")

const apiUsage = `Usage:
  switchctl api RESOURCE --host HOST [--username USER] [--allow-http] [--verified-only]
  switchctl api RESOURCE --host HOST -X {POST|PATCH|DELETE} --input - {--dry-run|--apply} < mutation.json

Use POST to create, PATCH to update or enable, and DELETE to delete.
-X is short for --method.
RESOURCE and the method must match the mutation JSON. Reads default to GET.
The legacy form without RESOURCE or -X still accepts JSON on stdin.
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
	Version  int            `json:"api_version"`
	Data     any            `json:"data,omitempty"`
	Error    *apiFailure    `json:"error,omitempty"`
	Warnings []portAdvisory `json:"warnings,omitempty"`
}

func runAPI(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	if asksForHelp(args) || len(args) == 2 && !strings.HasPrefix(args[0], "-") && asksForHelp(args[1:]) {
		help := apiUsage + "\n\nReadable resources: " + strings.Join(slices.Sorted(maps.Keys(apiReads)), ", ") +
			"\nWritable resources: " + strings.Join(slices.Sorted(maps.Keys(apiWrites)), ", ") + "\n"
		_, err := io.WriteString(out, help)
		return err
	}
	var warnings []portAdvisory
	data, err := executeAPI(ctx, args, in, func(warning portAdvisory) {
		warnings = append(warnings, warning)
	})
	return writeAPIResponse(out, data, err, warnings...)
}

func writeAPIResponse(out io.Writer, data any, err error, warnings ...portAdvisory) error {
	response := apiEnvelope{Version: apiVersion, Data: data, Warnings: warnings}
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

func executeAPI(ctx context.Context, args []string, in io.Reader, warn func(portAdvisory)) (any, error) {
	var operation string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		operation, args = args[0], args[1:]
	}
	config, dryRun, method, err := parseAPIFlags(operation, args)
	if err != nil {
		return nil, err
	}
	var request switchclient.Mutation
	routedWrite := method != "" && method != "GET"
	if routedWrite || isAPIMutation(operation) {
		request, err = readAPIInput(in)
		if err != nil {
			return nil, err
		}
		if routedWrite && !matchesSwitchRoute(operation, method, request) {
			return nil, invalidAPI("resource and method must match the mutation document")
		}
		operation = ""
	}
	config.Password = os.Getenv("SWITCHCTL_PASSWORD")
	if config.Password == "" && switching.RequiresPassword(config.Host) {
		return nil, invalidAPI("set SWITCHCTL_PASSWORD in the environment")
	}
	client, err := switchclient.Connect(ctx, config)
	if err != nil {
		return nil, err
	}
	defer client.Close()
	if read := apiReads[operation]; read != nil {
		return read(client, ctx)
	}
	ports := client.LiveMutationPorts(ctx, request)
	run := client.Apply
	if dryRun {
		run = client.Plan
	}
	result, err := run(ctx, request)
	if result.Changed || !dryRun && errors.Is(err, switchclient.ErrApplyUncertain) {
		if len(ports) != 0 {
			warn(portWarning(ports))
		}
		if request.Interface != nil && request.Interface.Force {
			warn(forcePortAdvisory(request.Interface.Port))
		}
	}
	return result, err
}

func isAPIMutation(operation string) bool {
	return operation == "" || operation == "plan" || operation == "apply"
}

func matchesSwitchRoute(resource, method string, request switchclient.Mutation) bool {
	route, ok := apiWrites[resource]
	if !ok || route.bodyKey != request.Resource {
		return false
	}
	switch request.Action {
	case "create":
		return method == "POST"
	case "delete":
		return method == "DELETE"
	default:
		return method == "PATCH"
	}
}

func parseAPIFlags(operation string, args []string) (switchclient.Config, bool, string, error) {
	var config switchclient.Config
	var input, method string
	seen := make(map[string]bool)
	for len(args) > 0 {
		key, value, inline := strings.Cut(args[0], "=")
		args = args[1:]
		if key == "-X" {
			key = "--method"
		}
		if seen[key] {
			return config, false, "", invalidAPI("each automation flag can be supplied only once")
		}
		seen[key] = true
		switch key {
		case "--host", "--username", "--input", "--method":
			if !inline {
				if len(args) == 0 || strings.HasPrefix(args[0], "--") {
					return config, false, "", invalidAPI("expected a value for the automation flag")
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
			case "--method":
				method = value
			}
		case "--allow-http", "--apply", "--dry-run", "--verified-only":
			if inline {
				return config, false, "", invalidAPI("automation toggle flags do not take values")
			}
		default:
			return config, false, "", invalidAPI("unrecognized automation flag or argument")
		}
	}
	config.AllowHTTP = seen["--allow-http"]
	config.VerifiedOnly = seen["--verified-only"]
	if strings.TrimSpace(config.Host) == "" {
		return config, false, "", invalidAPI("--host is required")
	}
	if seen["--method"] {
		switch method {
		case "GET":
			if isAPIMutation(operation) {
				return config, false, "", invalidAPI("GET requires a readable resource")
			}
		case "POST", "PATCH", "DELETE":
			if _, ok := apiWrites[operation]; !ok || input != "-" || seen["--dry-run"] == seen["--apply"] {
				return config, false, "", invalidAPI("writes require a writable resource, --input -, and exactly one of --dry-run or --apply")
			}
			return config, seen["--dry-run"], method, nil
		default:
			return config, false, "", invalidAPI("method must be GET, POST, PATCH, or DELETE")
		}
	}
	switch operation {
	case "plan", "apply":
		if input != "-" {
			return config, false, "", invalidAPI("plan and apply require --input -")
		}
		if seen["--dry-run"] || (operation == "apply") != seen["--apply"] {
			return config, false, "", invalidAPI("legacy mutations require plan or apply --apply; use api --dry-run for previews")
		}
	case "":
		if (seen["--input"] && input != "-") || seen["--apply"] {
			return config, false, "", invalidAPI("send the mutation on stdin; use --dry-run to preview")
		}
	default:
		if apiReads[operation] == nil {
			return config, false, "", invalidAPI("unknown resource; see api --help")
		}
		if seen["--input"] || seen["--apply"] || seen["--dry-run"] {
			return config, false, "", invalidAPI("mutation flags require a mutation request")
		}
	}
	return config, operation == "plan" || seen["--dry-run"], method, nil
}

func readAPIInput(in io.Reader) (switchclient.Mutation, error) {
	var wire struct {
		Version int `json:"api_version"`
		switchclient.Mutation
	}
	data, err := io.ReadAll(io.LimitReader(in, maxAPIInput+1))
	if err != nil || len(data) > maxAPIInput {
		return wire.Mutation, invalidAPI("could not read the request or its size exceeds 64 KiB")
	}
	keys := []string{"api_version", "resource", "action"}
	for _, route := range apiWrites {
		keys = append(keys, route.bodyKey)
	}
	fields, err := apiObject(data, keys...)
	if err != nil {
		return wire.Mutation, err
	}
	for _, route := range apiWrites {
		if setting, ok := fields[route.bodyKey]; ok {
			nested, err := apiObject(setting, route.fields...)
			if err != nil {
				return wire.Mutation, err
			}
			for scope, scopeFields := range nestedWriteFields[route.bodyKey] {
				if value, exists := nested[scope]; exists {
					if _, err := apiObject(value, scopeFields...); err != nil {
						return wire.Mutation, err
					}
				}
			}
		}
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return wire.Mutation, invalidAPI("invalid automation request field types")
	}
	if wire.Version != apiVersion {
		return wire.Mutation, invalidAPI("request must specify api_version 1")
	}
	if err := switchclient.ValidateMutation(wire.Mutation); err != nil {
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
		if len(value) != 0 && value[0] == '[' {
			var items []json.RawMessage
			if err := json.Unmarshal(value, &items); err != nil ||
				slices.ContainsFunc(items, func(item json.RawMessage) bool { return bytes.Equal(item, []byte("null")) }) {
				return nil, invalidAPI("request arrays must not contain null values")
			}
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
	var outdated *firmware.Outdated
	switch {
	case errors.As(err, &failure):
		return failure
	case errors.As(err, &outdated):
		return &apiFailure{Code: "unsupported", Message: outdated.Error()}
	case errors.Is(err, switchclient.ErrApplyUncertain):
		return &apiFailure{Code: "apply_uncertain", Message: "A switch write was attempted. Reread running state before retrying."}
	case errors.Is(err, switchclient.ErrInvalidRequest):
		return invalidAPI("invalid host, credentials configuration, or resource fields")
	case errors.Is(err, switchclient.ErrNotFound):
		return &apiFailure{Code: "not_found", Message: "The specified resource does not exist."}
	case errors.Is(err, switchclient.ErrUnsupported):
		return &apiFailure{Code: "unsupported", Message: "This switch profile, operation, or field is unsupported."}
	case errors.Is(err, switchclient.ErrConflict):
		return &apiFailure{Code: "conflict", Message: "The change conflicts with running state, a switch safety guard, or another apply."}
	default:
		return &apiFailure{Code: "unavailable", Message: "Could not connect to, authenticate with, or read the switch."}
	}
}
