package switchcli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/cavanaug/lancontrol/internal/apisession"
	"github.com/cavanaug/lancontrol/internal/drivers/switching"
	"github.com/cavanaug/lancontrol/internal/firmware"
	"github.com/cavanaug/lancontrol/internal/inventory"
	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switchclient"
	"github.com/cavanaug/lancontrol/internal/switches"
)

const (
	apiVersion  = 1
	maxAPIInput = 64 << 10
)

var errAPIReported = errors.New("automation request failed")

const apiUsage = `Automation API v1 (local process; no HTTP server)

Before constructing an API call, export the complete OpenAPI 3.1 contract:
  lanctl api openapi > lanctl-openapi.json

This works offline, without a target or credentials. In the document:
  paths                  Methods, resource paths, and path parameters
  requestBody            JSON fields and constraints for each write
  responses              Success, warning, and error schemas
  x-lanctl-transport  Argument arrays, input sources, and exit codes

For example, look up paths["/vlans/{id}"].patch before updating /vlans/10.

Usage:
  lanctl api openapi
  lanctl api session TARGET
  lanctl api get /RESOURCE TARGET
  lanctl api {post|patch} /RESOURCE TARGET MODE BODY
  lanctl api delete /RESOURCE/ID TARGET MODE
  lanctl api post {/startup-config/save|/system/reboot} TARGET --apply
  lanctl api post /interfaces/{id}/cable-test TARGET --apply

Put all API request options after METHOD /RESOURCE, in any order.

Target and connection (TARGET, required for all resource requests):
  --host HOST [--username USER] [--allow-http] [--verified-only]
  Set LANCONTROL_USERNAME for a default login and LANCONTROL_PASSWORD for web
  authentication. Use an ssh:// target and SSH keys on OpenWrt.

Mutation controls (MODE, writes only):
  --dry-run | --apply
  Choose one. Dry runs never write, and preview-only operations require
  --dry-run. Inspect warnings and data.would_change before applying.
  A verified apply confirms running state. Firmware may save automatically;
  apply does not verify startup configuration.
  --force is available for VLAN or interface writes when the target
  advertises port_protection_force.
  Firmware prepare takes no mode flag. Firmware deploy and upgrade require
  --apply. See the /firmware routes in api openapi.
  Startup save and reboot require --apply and take no request body.
  Cable tests require --apply and take no request body.

Request body (where required by a POST or PATCH route):
  -d JSON | --data JSON | --data-file FILE
  Choose one input source. Use --data-file - to read JSON from stdin.
  POST creates a resource. PATCH changes only the fields in the JSON object.
  GET and DELETE take no body; DELETE takes its ID from the path.

Examples:
  lanctl api get /capabilities --host switch.example
  lanctl api get /interfaces/1%2F0%2F7 --host switch.example
  lanctl api patch /vlans/10 --host switch.example --dry-run -d '{"name":"Guest"}'

In the PATCH example, --host selects the switch, --dry-run previews the
change, and -d supplies the requested fields.
Use /capabilities to check support on the selected switch. Encode each
resource ID as one path segment: a slash within an ID is %2F.

Resource requests emit one JSON result on stdout. Exit 0 means success;
exit 1 means a structured error. Use error.code to handle failures. On
apply_uncertain, reread live state before retrying.

The session reads one JSON request per line and returns one response per
request. A commit can use the returned preview_id to require the same baseline.
`

type apiFailure struct {
	Code              string   `json:"code"`
	Message           string   `json:"message"`
	Outcome           string   `json:"outcome,omitempty"`
	Reason            string   `json:"reason,omitempty"`
	AffectedResources []string `json:"affected_resources,omitempty"`
	SuggestedReadback []string `json:"suggested_readback,omitempty"`
}

func (e *apiFailure) Error() string { return e.Message }

type apiEnvelope struct {
	Version  int            `json:"api_version"`
	Data     any            `json:"data,omitempty"`
	Error    *apiFailure    `json:"error,omitempty"`
	Warnings []portAdvisory `json:"warnings,omitempty"`
}

type apiChange struct {
	Changed      bool   `json:"changed"`
	DryRun       bool   `json:"dry_run"`
	WouldChange  *bool  `json:"would_change,omitempty"`
	Before       any    `json:"before"`
	After        any    `json:"after"`
	Verification string `json:"verification,omitempty"`
}

func runAPI(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	if asksForHelp(args) || len(args) > 0 && args[0] == "session" && asksForHelp(args[1:]) {
		_, err := io.WriteString(out, apiUsage+apisession.Example("lanctl", "switch.example",
			`{"op":"stage","method":"patch","path":"/vlans/10","body":{"name":"Guest"}}`))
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
	if len(args) > 0 && args[0] == "session" {
		return runAPISession(ctx, args[1:], in, out)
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
		return nil, invalidAPI("provide a method and resource path; see api openapi for the API contract")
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
	connection, closeOwner, err := resolveLANAPIConnection(ctx, options.config)
	if err != nil {
		return nil, err
	}
	var client *switchclient.Client
	if connection != nil {
		defer closeOwner()
		// A recognized composed target never falls through to a different
		// protocol. Its bound services gate both typed reads and mutations.
		if route.RequestSchema != "" {
			return nil, switchclient.ErrUnsupported
		}
		client = switchclient.BindConnection(connection)
	} else {
		if route.RequestSchema != "" {
			return executeFirmwareAPI(ctx, route.Action, options, in)
		}
		options.config, err = apiCredentials(ctx, options.config)
		if err != nil {
			return nil, err
		}
		if options.config.Password == "" && switching.RequiresPassword(options.config.Host) {
			return nil, invalidAPI("set LANCONTROL_PASSWORD in the environment")
		}
		client, err = switchclient.Connect(ctx, options.config)
		if err != nil {
			return nil, err
		}
		defer client.Close()
	}
	if route.read != nil {
		data, err := route.read(client, readsnapshot.Ensure(ctx), id)
		return data, route.capabilityError(client, err)
	}
	ports := client.LiveMutationPorts(ctx, request)
	ctx = withPortWarnings(ctx, options.force, warn)
	run := client.Apply
	if options.dryRun {
		run = client.Plan
	}
	result, err := run(ctx, request)
	for _, advisory := range result.Warnings {
		warn(portAdvisory{Code: "configuration_advisory", Message: advisory})
	}
	if result.Changed || !options.dryRun && errors.Is(err, switchclient.ErrApplyUncertain) {
		if len(ports) != 0 {
			warn(portWarning(ports))
		}
		if request.Interface != nil && request.Interface.Force {
			warn(forcePortAdvisory(request.Interface.Port))
		}
		if request.ManagementIPv4 != nil {
			var before *switches.ManagementIPv4
			if state, ok := result.Before.(switches.ManagementIPv4); ok {
				before = &state
			}
			if advisory := managementIPv4ReconnectWarning(before, *request.ManagementIPv4); advisory.Code != "" {
				warn(advisory)
			}
		}
	}
	change := apiChange{Changed: result.Changed, Before: result.Before, After: result.After, DryRun: options.dryRun,
		Verification: result.Verification}
	if options.dryRun {
		change.Changed, change.WouldChange = false, &result.Changed
	}
	if errors.Is(err, switchclient.ErrConflict) && !errors.Is(err, switchclient.ErrApplyUncertain) {
		return nil, mutationConflict(err, route, id, request)
	}
	return change, route.capabilityError(client, err)
}

func mutationConflict(err error, route apiRoute, id string, request switchclient.Mutation) *apiFailure {
	failure := reportAPIError(err)
	vlanPath := func(id int) string { return "/vlans/" + strconv.Itoa(id) }
	path := strings.Replace(route.Path, "{id}", url.PathEscape(id), 1)
	if request.VLAN != nil {
		path = vlanPath(request.VLAN.ID)
	}
	failure.AffectedResources = []string{path}
	if _, _, err := findAPIRoute("get", path); err == nil {
		failure.SuggestedReadback = []string{path}
	} else if parent, ok := strings.CutSuffix(route.Path, "/{id}"); ok {
		if _, _, err := findAPIRoute("get", parent); err == nil {
			failure.SuggestedReadback = []string{parent}
		}
	}
	var conflict *switches.ConflictError
	if errors.As(err, &conflict) {
		if (route.WriteResource == "rstp" || route.WriteResource == "lldp") && conflict.Message != "" {
			failure.Message = conflict.Message
		}
		switch conflict.Reason {
		case switches.ConflictRSTPTopology:
			failure.SuggestedReadback = append(failure.SuggestedReadback, "/interfaces", "/lags")
		case switches.ConflictRSTPBPDUPassthrough, switches.ConflictRSTPBPDUUnknown:
			failure.SuggestedReadback = append(failure.SuggestedReadback, "/spanning-tree/bpdu-passthrough")
		}
		if conflict.Port != "" {
			port := "/interfaces/" + url.PathEscape(conflict.Port)
			if port != path {
				failure.AffectedResources = append(failure.AffectedResources, port)
			}
			failure.SuggestedReadback = append(failure.SuggestedReadback, port+"/vlan")
		}
		if conflict.VLAN != 0 {
			vlan := vlanPath(conflict.VLAN)
			failure.AffectedResources = append(failure.AffectedResources, vlan)
			failure.SuggestedReadback = append(failure.SuggestedReadback, vlan)
		}
	}
	return failure
}

func apiCredentials(ctx context.Context, config switchclient.Config) (switchclient.Config, error) {
	target, err := inventory.Resolve(config.Host)
	if err != nil {
		return switchclient.Config{}, invalidAPI(err.Error())
	}
	config.Host, config.Username = target.Endpoint(config.Username)
	config.Vendor, config.Model = target.Vendor, target.Model
	if config.Username == "" {
		config.Username = usernameFromEnvironment(config.Host)
	}
	if switching.RequiresPassword(config.Host) {
		config.Password, err = target.Password(ctx)
		if err != nil {
			return switchclient.Config{}, invalidAPI(err.Error())
		}
	}
	if config.Password == "" {
		config.Password = os.Getenv("LANCONTROL_PASSWORD")
	}
	return config, nil
}

type apiOptions struct {
	config        switchclient.Config
	dryRun        bool
	force         bool
	data          string
	dataFile      string
	verifyAddress string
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
		case "--host", "--username", "--data", "--data-file", "--verify-address":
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
			case "--verify-address":
				options.verifyAddress = value
			}
		case "--allow-http", "--verified-only", "--dry-run", "--apply", "--force":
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
	options.force = seen["--force"]
	if !seen["--host"] {
		return options, invalidAPI("--host is required")
	}
	if options.verifyAddress != "" && (route.WriteResource != "management_ipv4" || !seen["--apply"] ||
		!switches.IPv4Host(options.verifyAddress)) {
		return options, invalidAPI("--verify-address requires an IPv4 address and management IPv4 apply")
	}
	if route.RequestSchema != "" {
		if options.dryRun || options.force || seen["--apply"] && !route.ApplyOnly {
			return options, invalidAPI("firmware prepare takes no mode flag; deploy and upgrade take --apply only")
		}
		if route.ApplyOnly && !seen["--apply"] {
			return options, invalidAPI("firmware deployment requires --apply")
		}
		if seen["--data"] == seen["--data-file"] {
			return options, invalidAPI("provide one JSON object with --data or --data-file")
		}
		return options, nil
	}
	if route.ApplyOnly {
		if !seen["--apply"] || options.dryRun || options.force || seen["--data"] || seen["--data-file"] {
			return options, invalidAPI("this standalone operation requires --apply and takes no request body")
		}
		return options, nil
	}
	if route.WriteResource == "" {
		if seen["--data"] || seen["--data-file"] || options.dryRun || seen["--apply"] || options.force {
			return options, invalidAPI("GET does not accept request data or mutation flags")
		}
		return options, nil
	}
	if options.dryRun == seen["--apply"] {
		return options, invalidAPI("mutations require exactly one of --dry-run or --apply")
	}
	if options.force && route.WriteResource != "vlan" && route.WriteResource != "interface" {
		return options, invalidAPI("--force requires a VLAN or interface mutation")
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
		data, err := readAPIData(options, in)
		if err != nil {
			return request, err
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
		if route.WriteResource == "syslog" && bytes.Equal(fields["port"], []byte("null")) {
			return request, invalidAPI("syslog port must be an integer")
		}
		if route.WriteResource == "ntp" {
			if err := validateNTPBody(fields); err != nil {
				return request, err
			}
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
	if request.ManagementIPv4 != nil {
		request.ManagementIPv4.VerifyAddress = options.verifyAddress
	}
	if err := switchclient.ValidateMutation(request); err != nil {
		return request, invalidAPI("expected one valid resource change")
	}
	return request, nil
}

func validateNTPBody(fields map[string]json.RawMessage) error {
	var servers []json.RawMessage
	switch {
	case fields["mode"] != nil && fields["add"] == nil && fields["remove"] == nil:
		var mode string
		if json.Unmarshal(fields["mode"], &mode) != nil || mode != "unicast" {
			return invalidAPI("NTP activation requires mode unicast")
		}
		if raw := fields["servers"]; raw != nil && (json.Unmarshal(raw, &servers) != nil || len(servers) < 1 || len(servers) > 2) {
			return invalidAPI("provide one or two NTP servers for activation")
		}
	case len(fields) == 1 && fields["add"] != nil:
		servers = []json.RawMessage{fields["add"]}
	case len(fields) == 1 && fields["remove"] != nil:
		return nil
	default:
		return invalidAPI("provide exactly one NTP operation: add, remove, or activate")
	}
	for _, server := range servers {
		nested, err := apiObject(server, "host", "role", "port", "priority", "version")
		if err != nil {
			return err
		}
		for _, key := range []string{"port", "priority", "version"} {
			var value int
			if json.Unmarshal(nested[key], &value) == nil && value <= 0 {
				return invalidAPI("NTP server options must be positive when supplied")
			}
		}
		if raw := nested["role"]; raw != nil {
			var role string
			if json.Unmarshal(raw, &role) != nil || role != "primary" && role != "secondary" {
				return invalidAPI("NTP server role must be primary or secondary when supplied")
			}
		}
	}
	return nil
}

func readAPIData(options apiOptions, in io.Reader) ([]byte, error) {
	switch options.dataFile {
	case "":
		in = strings.NewReader(options.data)
	case "-":
	default:
		file, err := os.Open(options.dataFile)
		if err != nil {
			return nil, invalidAPI("could not open the JSON data file")
		}
		defer file.Close()
		in = file
	}
	if in == nil {
		return nil, invalidAPI("request data is unavailable")
	}
	data, err := io.ReadAll(io.LimitReader(in, maxAPIInput+1))
	if err != nil || len(data) > maxAPIInput {
		return nil, invalidAPI("could not read the request or its size exceeds 64 KiB")
	}
	if !utf8.Valid(data) {
		return nil, invalidAPI("request data must be UTF-8 JSON")
	}
	return data, nil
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
	var conflict *switches.ConflictError
	var invalid *switches.InvalidRequestError
	var ntpGuard *switches.NTPGuard
	var unavailableWriter *switches.WriteUnavailableError
	var missing switches.MissingCapability
	var verification switches.VerificationRequired
	switch {
	case errors.As(err, &failure):
		return failure
	case errors.As(err, &outdated):
		return &apiFailure{Code: "unsupported", Message: outdated.Error()}
	case errors.Is(err, switchclient.ErrApplyUncertain):
		return &apiFailure{Code: "apply_uncertain", Outcome: "unknown", Message: "A switch write was attempted. Reread running state before retrying."}
	case errors.As(err, &verification):
		return &apiFailure{Code: "unsupported", Reason: "verification_required", Message: verification.Error()}
	case errors.As(err, &unavailableWriter):
		if unavailableWriter.Reason == "writer_missing" {
			return &apiFailure{Code: "unavailable", Reason: unavailableWriter.Reason, Message: unavailableWriter.Message}
		}
		return &apiFailure{Code: "unsupported", Reason: unavailableWriter.Reason, Message: unavailableWriter.Message}
	case errors.As(err, &missing):
		return &apiFailure{Code: "unavailable", Reason: "not_implemented", Message: missing.Error()}
	case errors.As(err, &ntpGuard):
		code := "conflict"
		if errors.Is(err, switchclient.ErrUnsupported) {
			code = "unsupported"
		}
		return &apiFailure{Code: code, Reason: ntpGuard.Reason, Message: ntpGuard.Message}
	case errors.As(err, &invalid):
		return &apiFailure{Code: "invalid_request", Reason: invalid.Reason, Message: invalid.Message}
	case errors.Is(err, switchclient.ErrInvalidRequest):
		return invalidAPI("invalid host, credentials configuration, or resource fields")
	case errors.Is(err, switchclient.ErrNotFound):
		return &apiFailure{Code: "not_found", Message: "The specified resource does not exist."}
	case errors.Is(err, switches.ErrLoginRejected):
		return &apiFailure{Code: "authentication_failed", Reason: "login_rejected", Message: "The switch rejected the login."}
	case errors.Is(err, switchclient.ErrUnsupported):
		return &apiFailure{Code: "unsupported", Message: "Lancontrol does not offer this operation or field for the selected profile or options. This does not establish a firmware limitation."}
	case errors.Is(err, switchclient.ErrConflict):
		reason := "state_conflict"
		if errors.As(err, &conflict) && conflict.Reason != "" {
			reason = conflict.Reason
		}
		return &apiFailure{Code: "conflict", Reason: reason, Message: "The change conflicts with running state, a switch safety guard, or another apply."}
	default:
		return &apiFailure{Code: "operation_failed", Message: "Could not connect to the switch or complete a required read or probe."}
	}
}
