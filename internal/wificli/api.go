package wificli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cavanaug/lancontrol/internal/apisession"
	"github.com/cavanaug/lancontrol/internal/debuglog"
	"github.com/cavanaug/lancontrol/internal/firmware"
	"github.com/cavanaug/lancontrol/internal/inventory"
	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/shellio"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

const maxRequest = 1 << 20

const usage = `Usage:
  lanctl --version
  lanctl devices
  lanctl backup-key generate
  lanctl [shell] [--verified-only] [--editing-mode MODE] [--output MODE] [connect HOST [USERNAME]]
  lanctl command [--output MODE] --host HOST [--username USER] show RESOURCE
  lanctl api GET /{device|capabilities|wlans|radios|clients|neighbors|survey|rf|regulatory} --host HOST
  lanctl api POST /scan --host HOST --radio RADIO [--frequency MHZ ...]
  lanctl api METHOD /RESOURCE --host HOST {--dry-run|--apply} [--data-file FILE|-]
  lanctl api GET /{device|capabilities|wlans|radios|rf} --replay DIRECTORY
  lanctl api openapi
  lanctl api session --host HOST [--username USER]

Put --debug LEVEL (1–4) before the command to enable network logging.
Add --debug-output stderr|DIRECTORY to override the default log directory.
Use --verified-only on shell, command, API requests, or API sessions to
require a verified OpenWrt build for firmware-dependent features.
Shell tables default to pretty on a terminal; use --output simple for classic tables.
One-shot command tables default to simple.

Writes: POST /wlans; PATCH or DELETE /wlans/{ssid};
        PATCH /wlans/{ssid}/credentials; PATCH /radios/{id}; PATCH /regulatory;
        POST /clients/{mac}/disconnect.
Percent-encode the exact identifier as one path segment. Supply a JSON body
with --data-file FILE, --data-file - (stdin), or -d/--data JSON. DELETE takes
no body. Use stdin or a protected file for WLAN passphrases.
OpenWrt uses ssh://[USER@]HOST[:PORT] or a bare host, with a known host key.
HOST can also be a configured device alias. An optional --username overrides the default SSH username.
Use GET /capabilities (legacy: api capabilities) to check profile support.

Legacy aliases:
  lanctl api RESOURCE --host HOST
  lanctl api scan --host HOST -X POST --radio RADIO
  lanctl api RESOURCE --host HOST -X METHOD --input - {--dry-run|--apply} < request.json
  lanctl api --host HOST {--dry-run|--apply} < request.json

Use lanctl api openapi to export the complete contract offline.
`

type Target struct {
	Host, Username, Replay string
	VerifiedOnly           bool
}

func (t Target) resolve() (Target, error) {
	if t.Replay != "" {
		return t, nil
	}
	target, err := inventory.Resolve(t.Host)
	if err != nil {
		return Target{}, invalid(err.Error())
	}
	t.Host, t.Username = target.Endpoint(t.Username)
	return t, nil
}

type CLI struct {
	Version string
	Connect func(context.Context, Target) (wireless.Backend, error)
	// ConnectInventory preserves the resolved origin and lazy auth profile for
	// connectors that need them. The ordinary connector receives just the endpoint.
	ConnectInventory func(context.Context, Target, inventory.Target) (wireless.Backend, error)
}

func (c CLI) openBackend(ctx context.Context, target Target) (wireless.Backend, error) {
	if c.ConnectInventory != nil && target.Replay == "" {
		resolved, err := inventory.Resolve(target.Host)
		if err != nil {
			return nil, invalid(err.Error())
		}
		return c.ConnectInventory(ctx, target, resolved)
	}
	if c.Connect == nil {
		return nil, wireless.OperationFailed("no wireless connector is configured")
	}
	resolved, err := target.resolve()
	if err != nil {
		return nil, err
	}
	return c.Connect(ctx, resolved)
}

type envelope struct {
	Version int         `json:"api_version"`
	Data    any         `json:"data,omitempty"`
	Error   *apiFailure `json:"error,omitempty"`
}

type apiFailure struct {
	*wireless.Failure
	Reason            string   `json:"reason,omitempty"`
	AffectedResources []string `json:"affected_resources,omitempty"`
	SuggestedReadback []string `json:"suggested_readback,omitempty"`
}

func (c CLI) Run(ctx context.Context, args []string, in io.Reader, out, stderr io.Writer) (status int) {
	ctx, args, finish, err := debuglog.Start(ctx, args, "lanctl", stderr)
	if err != nil {
		fmt.Fprintln(stderr, "lanctl:", err)
		return 1
	}
	if finish != nil {
		defer func() { finish(status == 0) }()
	}
	ctx = firmware.WithWarningOutput(ctx, stderr)
	if len(args) == 0 && shellio.IsTerminal(in) && shellio.IsTerminal(out) {
		args = []string{"shell"}
	}
	if len(args) == 0 || asksHelp(args) || len(args) == 1 && args[0] == "help" ||
		args[0] == "api" && (asksHelp(args[1:]) ||
			len(args) == 3 && !strings.HasPrefix(args[1], "-") && asksHelp(args[2:]) ||
			len(args) == 4 && validMethod(strings.ToUpper(args[1])) && strings.HasPrefix(args[2], "/") && asksHelp(args[3:])) {
		fmt.Fprint(out, usage+apisession.Example("lanctl", "ap.example",
			`{"op":"stage","method":"delete","path":"/wlans/Old%20Guest"}`))
		return 0
	}
	if len(args) == 1 && args[0] == "--version" {
		fmt.Fprintln(out, "lanctl", c.Version)
		return 0
	}
	switch args[0] {
	case "backup-key":
		if len(args) != 2 || args[1] != "generate" {
			return humanStatus(stderr, invalid("usage: lanctl backup-key generate"))
		}
		return humanStatus(stderr, generateBackupKey(out))
	case "devices":
		if len(args) != 1 {
			return humanStatus(stderr, invalid("usage: lanctl devices"))
		}
		if err := inventory.List(out); err != nil {
			return humanStatus(stderr, invalid(err.Error()))
		}
		return 0
	case "shell", "connect", "--editing-mode", "--output", "--verified-only":
		if args[0] == "shell" {
			args = args[1:]
		}
		return humanStatus(stderr, c.runShell(ctx, args, in, out, stderr))
	case "command":
		return humanStatus(stderr, c.runCommand(ctx, args[1:], in, out, stderr))
	}
	if strings.HasPrefix(args[0], "--editing-mode=") || strings.HasPrefix(args[0], "--output=") {
		return humanStatus(stderr, c.runShell(ctx, args, in, out, stderr))
	}
	if args[0] != "api" {
		fmt.Fprintln(stderr, "lanctl: unknown subcommand; see --help")
		return 1
	}
	if len(args) > 1 && args[1] == "session" {
		return c.runAPISession(ctx, args[2:], in, out)
	}
	if len(args) == 2 && args[1] == "openapi" {
		return humanStatus(stderr, writeOpenAPI(out))
	}
	return c.runAPIOneShot(ctx, args[1:], in, out)
}

func (c CLI) runAPIOneShot(ctx context.Context, args []string, in io.Reader, out io.Writer) int {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	data, err := c.execute(ctx, args, in)
	reply := envelope{Version: 1, Data: data}
	if err != nil {
		reply.Data = nil
		reply.Error = oneShotFailure(err)
	}
	if json.NewEncoder(out).Encode(reply) != nil || err != nil {
		return 1
	}
	return 0
}

func asksHelp(args []string) bool {
	return len(args) == 1 && (args[0] == "--help" || args[0] == "-h")
}

func (c CLI) execute(ctx context.Context, args []string, in io.Reader) (any, error) {
	var operation, method, path string
	if len(args) != 0 && !strings.HasPrefix(args[0], "-") {
		operation, args = args[0], args[1:]
		if candidate := strings.ToUpper(operation); validMethod(candidate) {
			if len(args) == 0 || !strings.HasPrefix(args[0], "/") {
				return nil, invalid("expected an absolute resource path after the method")
			}
			method, path, args = candidate, args[0], args[1:]
			operation = strings.TrimPrefix(path, "/")
		}
	}
	var target Target
	var radio, input, inline, dataFile string
	var frequencies []int
	flags := flag.NewFlagSet("api", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.Func("host", "one management endpoint", singleValue(&target.Host))
	flags.Func("username", "management username", singleValue(&target.Username))
	flags.Func("replay", "one local Omada fixture directory", singleValue(&target.Replay))
	flags.BoolVar(&target.VerifiedOnly, "verified-only", false, "require verified firmware for profile-specific operations")
	flags.Func("radio", "radio to scan", singleValue(&radio))
	flags.Func("frequency", "scan frequency in MHz (repeatable)", func(value string) error {
		return addScanFrequency(&frequencies, value)
	})
	flags.Func("method", "request method", singleValue(&method))
	flags.Func("X", "request method", singleValue(&method))
	flags.Func("input", "read a mutation from stdin with -", singleValue(&input))
	flags.Func("data", "inline JSON request body", singleValue(&inline))
	flags.Func("d", "inline JSON request body", singleValue(&inline))
	flags.Func("data-file", "read a JSON request body from a file or stdin with -", singleValue(&dataFile))
	preview := flags.Bool("dry-run", false, "preview without applying")
	apply := flags.Bool("apply", false, "apply a change")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 || (target.Host == "") == (target.Replay == "") ||
		target.Username != "" && target.Host == "" {
		return nil, invalid("provide exactly one of --host or --replay and valid flags")
	}
	var mutation wireless.Mutation
	if method != "" && !validMethod(method) {
		return nil, invalid("method must be GET, POST, PATCH, or DELETE")
	}
	canonical := path != ""
	if canonical && input != "" || !canonical && (inline != "" || dataFile != "") || inline != "" && dataFile != "" {
		return nil, invalid("use one request body source appropriate to the invocation")
	}
	hasBody := input != "" || inline != "" || dataFile != ""
	if operation == "scan" && (method != "" && method != "POST" || hasBody) {
		return nil, invalid("scan uses POST with --radio and does not accept an input body")
	}
	routedWrite := operation != "scan" && method != "" && method != "GET"
	if !canonical && routedWrite && (input != "-" || !validLegacyWriteResource(operation)) {
		return nil, invalid("writes require a writable resource and --input -")
	}
	if !routedWrite && (hasBody || method == "GET" && operation == "") {
		return nil, invalid("GET requires a readable resource and does not accept a body")
	}
	if (operation == "scan") != (radio != "") {
		return nil, invalid("only scan accepts --radio, and it requires an explicit radio")
	}
	if operation != "scan" && len(frequencies) != 0 {
		return nil, invalid("only scan accepts --frequency")
	}
	if operation == "" || routedWrite {
		if *preview == *apply {
			return nil, invalid("mutations require exactly one of --dry-run or --apply")
		}
		if target.Replay != "" {
			return nil, wireless.NotImplemented("mutations in local Omada replay")
		}
		var err error
		if canonical {
			mutation, err = readRoutedMutation(ctx, method, path, in, inline, dataFile)
		} else {
			var body []byte
			body, err = readMutationBody(ctx, in)
			if err == nil {
				mutation, err = decodeMutationBody(body)
			}
		}
		if err != nil {
			return nil, err
		}
		if !canonical && routedWrite && !matchesLegacyMutationRoute(operation, method, mutation) {
			return nil, invalid("resource and method must match the mutation document")
		}
		operation = ""
	} else if *preview || *apply || !validRead(operation) {
		return nil, invalid("unknown read operation or invalid read flags")
	}
	backend, err := c.openBackend(ctx, target)
	if err != nil {
		return nil, err
	}
	defer backend.Close()
	if operation == "device" {
		return backend.Device(ctx)
	}
	capabilities, err := backend.Capabilities(ctx)
	if err != nil {
		return nil, err
	}
	if mode := readOperatingMode(backend); mode.restriction != "" && operation != "capabilities" {
		return nil, mode.unsupported()
	}
	if operation == "" {
		change, err := runMutation(ctx, backend, capabilities, mutation, *apply)
		if err != nil {
			failure := oneShotFailure(err)
			if failure.Code == "conflict" {
				failure.AffectedResources, failure.SuggestedReadback = mutationReadback(mutation)
				if failure.Reason == "radio_not_idle" {
					failure.SuggestedReadback = append(failure.SuggestedReadback, "/clients")
				}
			}
			if failure.Code == "apply_uncertain" && change.Resource != "" {
				details := *failure.Failure
				details.Change = &change
				failure.Failure = &details
			}
			return nil, failure
		}
		return change, nil
	}
	data, err := runRead(readsnapshot.Ensure(ctx), backend, operation, radio, capabilities, frequencies...)
	if err != nil && operation == "scan" {
		failure := oneShotFailure(err)
		if failure.Code == "conflict" {
			failure.AffectedResources = []string{wirelessResourcePath("/radios", radio)}
			failure.SuggestedReadback = []string{"/radios", "/clients"}
		}
		return nil, failure
	}
	return data, err
}

func validMethod(method string) bool {
	return method == "GET" || method == "POST" || method == "PATCH" || method == "DELETE"
}

func oneShotFailure(err error) *apiFailure {
	var failure *apiFailure
	if errors.As(err, &failure) {
		return failure
	}
	var detail *wireless.Failure
	if !errors.As(err, &detail) {
		detail = &wireless.Failure{Code: "operation_failed", Message: "wireless operation failed"}
	}
	failure = &apiFailure{Failure: detail}
	if detail.Code == "conflict" {
		failure.Reason = detail.ConflictReason
		if failure.Reason == "" {
			failure.Reason = "state_conflict"
		}
	}
	return failure
}

func mutationReadback(mutation wireless.Mutation) ([]string, []string) {
	collection, id := "/wlans", mutation.SSID
	switch mutation.Operation {
	case wireless.CreateWLAN:
		id = mutation.WLAN.SSID
	case wireless.UpdateRadio:
		collection, id = "/radios", mutation.Radio.ID
	case wireless.UpdateRegulatory:
		return []string{"/regulatory"}, []string{"/regulatory", "/radios"}
	case wireless.DisconnectClient:
		return []string{"/clients"}, []string{"/clients"}
	}
	resource := wirelessResourcePath(collection, id)
	if mutation.Operation == wireless.RotateWLAN {
		resource += "/credentials"
	}
	return []string{resource}, []string{collection}
}

func wirelessResourcePath(collection, id string) string {
	segment := url.PathEscape(id)
	if segment == "." || segment == ".." {
		segment = strings.ReplaceAll(segment, ".", "%2E")
	}
	return collection + "/" + segment
}

func readRoutedMutation(ctx context.Context, method, path string, in io.Reader, inline, dataFile string) (wireless.Mutation, error) {
	route, id, err := findWirelessMutationRoute(method, path)
	if err != nil {
		return wireless.Mutation{}, err
	}
	hasBody := inline != "" || dataFile != ""
	if (route.payload != "") != hasBody {
		return wireless.Mutation{}, invalid("request body must match the mutation route")
	}
	if !hasBody {
		return route.mutation(id, nil)
	}
	if inline != "" {
		in = strings.NewReader(inline)
	} else if dataFile != "-" {
		info, err := os.Stat(dataFile)
		if err != nil || !info.Mode().IsRegular() {
			return wireless.Mutation{}, invalid("request data file must be a regular file")
		}
		file, err := os.Open(dataFile)
		if err != nil {
			return wireless.Mutation{}, invalid("could not open request data file")
		}
		defer file.Close()
		in = file
	}
	body, err := readMutationBody(ctx, in)
	if err != nil {
		return wireless.Mutation{}, err
	}
	return route.mutation(id, body)
}

func validLegacyWriteResource(resource string) bool {
	return resource == "wlans" || resource == "radios" || resource == "wlans/credentials" || resource == "regulatory" ||
		resource == "clients/disconnect"
}

func matchesLegacyMutationRoute(resource, method string, mutation wireless.Mutation) bool {
	switch mutation.Operation {
	case wireless.CreateWLAN:
		return resource == "wlans" && method == "POST"
	case wireless.UpdateWLAN:
		return resource == "wlans" && method == "PATCH"
	case wireless.DeleteWLAN:
		return resource == "wlans" && method == "DELETE"
	case wireless.RotateWLAN:
		return resource == "wlans/credentials" && method == "PATCH"
	case wireless.UpdateRadio:
		return resource == "radios" && method == "PATCH"
	case wireless.UpdateRegulatory:
		return resource == "regulatory" && method == "PATCH"
	case wireless.DisconnectClient:
		return resource == "clients/disconnect" && method == "POST"
	}
	return false
}

func runMutation(ctx context.Context, backend wireless.Backend, caps wireless.Capabilities, mutation wireless.Mutation, apply bool) (wireless.Change, error) {
	if err := mutation.CheckCapabilities(caps); err != nil {
		return wireless.Change{}, err
	}
	if mutator, ok := backend.(wireless.Mutator); ok {
		return mutator.Mutate(ctx, mutation, apply)
	}
	return wireless.Change{}, wireless.NotImplemented("wireless mutations")
}

func singleValue(value *string) func(string) error {
	return func(input string) error {
		if *value != "" || strings.TrimSpace(input) == "" {
			return errors.New("flag requires one nonempty value")
		}
		*value = input
		return nil
	}
}

func invalid(message string) error {
	return &wireless.Failure{Code: "invalid_request", Message: message}
}

func readMutationBody(ctx context.Context, in io.Reader) ([]byte, error) {
	type result struct {
		body []byte
		err  error
	}
	done := make(chan result, 1)
	// Stdin may be a pipe whose producer never closes it. The command can
	// return on cancellation even if this read is still waiting for EOF.
	go func() {
		body, err := readBoundedMutationBody(in)
		done <- result{body, err}
	}()
	select {
	case decoded := <-done:
		if ctx.Err() == nil {
			return decoded.body, decoded.err
		}
	case <-ctx.Done():
	}
	return nil, wireless.OperationFailed("canceled while reading wireless mutation")
}

func readBoundedMutationBody(in io.Reader) ([]byte, error) {
	if in == nil {
		return nil, invalid("missing mutation input")
	}
	body, err := io.ReadAll(io.LimitReader(in, maxRequest+1))
	if err != nil || len(body) > maxRequest {
		return nil, invalid("could not read mutation or input exceeds 1 MiB")
	}
	return body, nil
}

func validMutationJSON(body []byte) bool {
	return utf8.Valid(body) && apisession.ValidUnicodeEscapes(body) &&
		checkJSONValue(json.NewDecoder(bytes.NewReader(body)), 0) == nil
}

func decodeMutationBody(body []byte) (wireless.Mutation, error) {
	var mutation wireless.Mutation
	if !validMutationJSON(body) {
		return mutation, invalid("invalid wireless mutation JSON")
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&mutation); err != nil {
		return mutation, invalid("invalid wireless mutation JSON")
	}
	if err := decoder.Decode(new(json.RawMessage)); err != io.EOF {
		return mutation, invalid("provide exactly one mutation document")
	}
	return mutation, mutation.Validate()
}

// encoding/json otherwise permits duplicate members and treats null fields
// as absent. Neither is intentional in a configuration request.
func checkJSONValue(d *json.Decoder, depth int) error {
	token, err := d.Token()
	if err != nil {
		return err
	}
	if token == nil || depth > 16 {
		return errors.New("invalid value")
	}
	delimiter, container := token.(json.Delim)
	if !container {
		return nil
	}
	keys := make(map[string]bool)
	for d.More() {
		if delimiter == '{' {
			token, err := d.Token()
			if err != nil {
				return err
			}
			key, ok := token.(string)
			if !ok || keys[key] || strings.ContainsFunc(key, func(r rune) bool {
				return r != '_' && (r < 'a' || r > 'z')
			}) {
				return errors.New("duplicate or noncanonical member")
			}
			keys[key] = true
		}
		if err := checkJSONValue(d, depth+1); err != nil {
			return err
		}
	}
	_, err = d.Token()
	return err
}

func validRead(operation string) bool {
	switch operation {
	case "device", "capabilities", "wlans", "radios", "clients", "neighbors", "survey", "rf", "regulatory", "scan":
		return true
	}
	return false
}

func runRead(ctx context.Context, backend wireless.Backend, operation, radio string, caps wireless.Capabilities, frequencies ...int) (any, error) {
	switch operation {
	case "capabilities":
		return caps, nil
	case "wlans":
		if reader, ok := backend.(wireless.WLANReader); ok && caps.WLANs {
			return reader.WLANs(ctx)
		}
	case "radios":
		if reader, ok := backend.(wireless.RadioReader); ok && caps.Radios {
			return reader.Radios(ctx)
		}
	case "clients":
		if reader, ok := backend.(wireless.ClientReader); ok && caps.Clients {
			return reader.Clients(ctx)
		}
	case "neighbors":
		if reader, ok := backend.(wireless.NeighborReader); ok && caps.Neighbors {
			return reader.Neighbors(ctx)
		}
	case "survey":
		if reader, ok := backend.(wireless.SurveyReader); ok && caps.Survey {
			return reader.Survey(ctx)
		}
	case "rf":
		return wireless.ReadRFReport(ctx, backend, caps)
	case "regulatory":
		if reader, ok := backend.(wireless.RegulatoryReader); ok && caps.Regulatory {
			return reader.Regulatory(ctx)
		}
	case "scan":
		if reader, ok := backend.(wireless.Scanner); ok && caps.Scan {
			return reader.Scan(ctx, radio, frequencies...)
		}
	}
	return nil, wireless.NotImplemented("the " + operation + " operation")
}
