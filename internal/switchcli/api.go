package switchcli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"unicode/utf8"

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
  switchctl api get /RESOURCE --host HOST [--username USER] [--allow-http] [--verified-only]
  switchctl api {post|patch|delete} /RESOURCE --host HOST {--dry-run|--apply} [--data JSON | --data-file FILE]
  switchctl api openapi

Use -d for --data, or --data-file - to read a request object from stdin.
Encode slash in an interface ID as %2F, for example /interfaces/1%2F0%2F7.
Set SWITCHCTL_PASSWORD for password-authenticated targets. Use an ssh://
target and SSH keys on OpenWrt. See api openapi for paths and payloads.
`

type apiFailure struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Outcome string `json:"outcome,omitempty"`
}

func (e *apiFailure) Error() string { return e.Message }

type apiEnvelope struct {
	Version  int            `json:"api_version"`
	Data     any            `json:"data,omitempty"`
	Error    *apiFailure    `json:"error,omitempty"`
	Warnings []portAdvisory `json:"warnings,omitempty"`
}

type apiChange struct {
	Changed     bool  `json:"changed"`
	DryRun      bool  `json:"dry_run"`
	WouldChange *bool `json:"would_change,omitempty"`
	Before      any   `json:"before"`
	After       any   `json:"after"`
}

func runAPI(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	if asksForHelp(args) {
		_, err := io.WriteString(out, apiUsage)
		return err
	}
	if len(args) == 1 && args[0] == "openapi" {
		spec, err := apiOpenAPI(apiOperations())
		if err != nil {
			return writeAPIResponse(out, nil, err)
		}
		_, err = out.Write(spec)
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
	if len(args) < 2 {
		return nil, invalidAPI("provide a method and resource path; see api --help")
	}
	route, id, err := findAPIRoute(args[0], args[1])
	if err != nil {
		return nil, err
	}
	options, err := parseAPIFlags(route, args[2:])
	if err != nil {
		return nil, err
	}
	var request switchclient.Mutation
	if route.WriteResource != "" {
		if route.PreviewOnly && !options.dryRun {
			return nil, switchclient.ErrUnsupported
		}
		request, err = readAPIMutation(route, id, options, in)
		if err != nil {
			return nil, err
		}
	}
	options.config.Password = os.Getenv("SWITCHCTL_PASSWORD")
	if options.config.Password == "" && switching.RequiresPassword(options.config.Host) {
		return nil, invalidAPI("set SWITCHCTL_PASSWORD in the environment")
	}
	client, err := switchclient.Connect(ctx, options.config)
	if err != nil {
		return nil, err
	}
	defer client.Close()
	if route.read != nil {
		return route.read(client, ctx, id)
	}
	ports := client.LiveMutationPorts(ctx, request)
	run := client.Apply
	if options.dryRun {
		run = client.Plan
	}
	result, err := run(ctx, request)
	if result.Changed || !options.dryRun && errors.Is(err, switchclient.ErrApplyUncertain) {
		if len(ports) != 0 {
			warn(portWarning(ports))
		}
		if request.Interface != nil && request.Interface.Force {
			warn(forcePortAdvisory(request.Interface.Port))
		}
	}
	change := apiChange{Changed: result.Changed, Before: result.Before, After: result.After, DryRun: options.dryRun}
	if options.dryRun {
		change.Changed, change.WouldChange = false, &result.Changed
	}
	return change, err
}

type apiOptions struct {
	config   switchclient.Config
	dryRun   bool
	data     string
	dataFile string
}

func parseAPIFlags(route apiRoute, args []string) (apiOptions, error) {
	var options apiOptions
	seen := make(map[string]bool)
	for len(args) > 0 {
		key, value, inline := strings.Cut(args[0], "=")
		args = args[1:]
		if key == "-d" {
			key = "--data"
		}
		if seen[key] {
			return options, invalidAPI("each automation flag can be supplied only once")
		}
		seen[key] = true
		switch key {
		case "--host", "--username", "--data", "--data-file":
			if !inline {
				if len(args) == 0 || strings.HasPrefix(args[0], "--") {
					return options, invalidAPI("expected a value for the automation flag")
				}
				value, args = args[0], args[1:]
			}
			if strings.TrimSpace(value) == "" {
				return options, invalidAPI("automation flag values cannot be empty")
			}
			switch key {
			case "--host":
				options.config.Host = value
			case "--username":
				options.config.Username = value
			case "--data":
				options.data = value
			case "--data-file":
				options.dataFile = value
			}
		case "--allow-http", "--verified-only", "--dry-run", "--apply":
			if inline {
				return options, invalidAPI("automation toggle flags do not take values")
			}
		default:
			return options, invalidAPI("unrecognized automation flag or argument")
		}
	}
	options.config.AllowHTTP = seen["--allow-http"]
	options.config.VerifiedOnly = seen["--verified-only"]
	options.dryRun = seen["--dry-run"]
	if !seen["--host"] {
		return options, invalidAPI("--host is required")
	}
	if route.WriteResource == "" {
		if seen["--data"] || seen["--data-file"] || options.dryRun || seen["--apply"] {
			return options, invalidAPI("GET does not accept request data or mutation flags")
		}
		return options, nil
	}
	if options.dryRun == seen["--apply"] {
		return options, invalidAPI("mutations require exactly one of --dry-run or --apply")
	}
	if route.BodyRequired && seen["--data"] == seen["--data-file"] {
		return options, invalidAPI("provide one JSON object with --data or --data-file")
	}
	if !route.BodyRequired && (seen["--data"] || seen["--data-file"]) {
		return options, invalidAPI("this operation does not accept request data")
	}
	return options, nil
}

func readAPIMutation(route apiRoute, id string, options apiOptions, in io.Reader) (switchclient.Mutation, error) {
	var request switchclient.Mutation
	fields := make(map[string]json.RawMessage)
	if route.BodyRequired {
		switch options.dataFile {
		case "":
			in = strings.NewReader(options.data)
		case "-":
		default:
			file, err := os.Open(options.dataFile)
			if err != nil {
				return request, invalidAPI("could not open the JSON data file")
			}
			defer file.Close()
			in = file
		}
		data, err := io.ReadAll(io.LimitReader(in, maxAPIInput+1))
		if err != nil || len(data) > maxAPIInput {
			return request, invalidAPI("could not read the request or its size exceeds 64 KiB")
		}
		if !utf8.Valid(data) {
			return request, invalidAPI("request data must be UTF-8 JSON")
		}
		allowed := slices.DeleteFunc(slices.Clone(apiWriteFields[route.WriteResource]), func(key string) bool {
			return key == route.IDField
		})
		fields, err = apiObject(data, allowed...)
		if err != nil {
			return request, err
		}
		if len(fields) == 0 {
			return request, invalidAPI("provide at least one writable resource field")
		}
		for scope, scopeFields := range nestedWriteFields[route.WriteResource] {
			if value, exists := fields[scope]; exists {
				if _, err := apiObject(value, scopeFields...); err != nil {
					return request, err
				}
			}
		}
	}
	if route.IDField != "" {
		value := json.RawMessage(id) // Numeric IDs have already been validated.
		if route.IDType != "integer" {
			value, _ = json.Marshal(id)
		}
		fields[route.IDField] = value
	}
	// Route data supplies the internal typed intent envelope; callers cannot
	// supply or override the resource, action, or ID inferred from the path.
	wire, err := json.Marshal(map[string]any{"resource": route.WriteResource, "action": route.Action, route.WriteResource: fields})
	if err != nil || json.Unmarshal(wire, &request) != nil {
		return request, invalidAPI("invalid automation request field types")
	}
	if err := switchclient.ValidateMutation(request); err != nil {
		return request, invalidAPI("expected one valid resource change")
	}
	return request, nil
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
		return &apiFailure{Code: "apply_uncertain", Outcome: "unknown", Message: "A switch write was attempted. Reread running state before retrying."}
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
