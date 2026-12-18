package wificli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cavanaug/switchctl/internal/firmware"
	"github.com/cavanaug/switchctl/internal/shellio"
	"github.com/cavanaug/switchctl/internal/wireless"
)

const maxRequest = 1 << 20

const usage = `Usage:
  wifictl --version
  wifictl [shell] [--editing-mode MODE] [--output MODE] [connect HOST [USERNAME]]
  wifictl command [--output MODE] --host HOST [--username USER] show RESOURCE
  wifictl api {device|capabilities|wlans|radios|clients|neighbors|survey} --host HOST
  wifictl api scan --host HOST -X POST --radio RADIO
  wifictl api RESOURCE --host HOST -X {POST|PATCH|DELETE} --input - {--dry-run|--apply} < request.json
  wifictl api {device|capabilities|wlans|radios} --replay DIRECTORY

Shell tables default to pretty on a terminal; use --output simple for classic tables.
One-shot command tables default to simple.

Use POST to create, PATCH to update, and DELETE to delete. Writable resources
are wlans, radios, and wlans/credentials. -X is short for --method.
RESOURCE and the method must match the mutation JSON. Reads default to GET.
OpenWrt uses ssh://[USER@]HOST[:PORT] or a bare host, with a known host key.
An optional --username overrides the default SSH username.
An explicit scan also requires --radio RADIO.
`

type Target struct {
	Host, Username, Replay string
}

type CLI struct {
	Version string
	Connect func(context.Context, Target) (wireless.Backend, error)
}

type envelope struct {
	Version int               `json:"api_version"`
	Data    any               `json:"data,omitempty"`
	Error   *wireless.Failure `json:"error,omitempty"`
}

func (c CLI) Run(ctx context.Context, args []string, in io.Reader, out, stderr io.Writer) int {
	ctx = firmware.WithWarningOutput(ctx, stderr)
	if len(args) == 0 && shellio.IsTerminal(in) && shellio.IsTerminal(out) {
		args = []string{"shell"}
	}
	if len(args) == 0 || asksHelp(args) || len(args) == 1 && args[0] == "help" ||
		args[0] == "api" && (asksHelp(args[1:]) ||
			len(args) == 3 && !strings.HasPrefix(args[1], "-") && asksHelp(args[2:])) {
		fmt.Fprint(out, usage)
		return 0
	}
	if len(args) == 1 && args[0] == "--version" {
		fmt.Fprintln(out, "wifictl", c.Version)
		return 0
	}
	switch args[0] {
	case "shell", "connect", "--editing-mode", "--output":
		if args[0] == "shell" {
			args = args[1:]
		}
		return humanStatus(stderr, c.runShell(ctx, args, in, out, stderr))
	case "command":
		return humanStatus(stderr, c.runCommand(ctx, args[1:], out))
	}
	if strings.HasPrefix(args[0], "--editing-mode=") || strings.HasPrefix(args[0], "--output=") {
		return humanStatus(stderr, c.runShell(ctx, args, in, out, stderr))
	}
	if args[0] != "api" {
		fmt.Fprintln(stderr, "wifictl: unknown subcommand; see --help")
		return 1
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	data, err := c.execute(ctx, args[1:], in)
	reply := envelope{Version: 1, Data: data}
	if err != nil {
		reply.Data = nil
		if !errors.As(err, &reply.Error) {
			reply.Error = &wireless.Failure{Code: "unavailable", Message: "wireless operation failed"}
		} else if change, ok := data.(wireless.Change); ok && change.Resource != "" && reply.Error.Code == "apply_uncertain" {
			failure := *reply.Error
			failure.Change = &change
			reply.Error = &failure
		}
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
	var operation string
	if len(args) != 0 && !strings.HasPrefix(args[0], "-") {
		operation, args = args[0], args[1:]
	}
	var target Target
	var radio, method, input string
	flags := flag.NewFlagSet("api", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.Func("host", "one management endpoint", singleValue(&target.Host))
	flags.Func("username", "management username", singleValue(&target.Username))
	flags.Func("replay", "one local Omada fixture directory", singleValue(&target.Replay))
	flags.Func("radio", "radio to scan", singleValue(&radio))
	flags.Func("method", "request method", singleValue(&method))
	flags.Func("X", "request method", singleValue(&method))
	flags.Func("input", "read a mutation from stdin with -", singleValue(&input))
	preview := flags.Bool("dry-run", false, "preview without applying")
	apply := flags.Bool("apply", false, "apply a change")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 || (target.Host == "") == (target.Replay == "") ||
		target.Username != "" && target.Host == "" {
		return nil, invalid("provide exactly one of --host or --replay and valid flags")
	}
	var mutation wireless.Mutation
	if method != "" && method != "GET" && method != "POST" && method != "PATCH" && method != "DELETE" {
		return nil, invalid("method must be GET, POST, PATCH, or DELETE")
	}
	if operation == "scan" && (method != "" && method != "POST" || input != "") {
		return nil, invalid("scan uses POST with --radio and does not accept an input body")
	}
	routedWrite := operation != "scan" && method != "" && method != "GET"
	if routedWrite && (input != "-" || !validWriteResource(operation)) {
		return nil, invalid("writes require a writable resource and --input -")
	}
	if !routedWrite && (input != "" || method == "GET" && operation == "") {
		return nil, invalid("GET requires a readable resource and does not use --input")
	}
	if (operation == "scan") != (radio != "") {
		return nil, invalid("only scan accepts --radio, and it requires an explicit radio")
	}
	if operation == "" || routedWrite {
		if *preview == *apply {
			return nil, invalid("mutations require exactly one of --dry-run or --apply")
		}
		if target.Replay != "" {
			return nil, wireless.Unsupported("local Omada replay supports reads only")
		}
		var err error
		mutation, err = readMutation(ctx, in)
		if err != nil {
			return nil, err
		}
		if routedWrite && !matchesWirelessRoute(operation, method, mutation) {
			return nil, invalid("resource and method must match the mutation document")
		}
		operation = ""
	} else if *preview || *apply || !validRead(operation) {
		return nil, invalid("unknown read operation or invalid read flags")
	}
	if c.Connect == nil {
		return nil, wireless.Unavailable("no wireless connector is configured")
	}
	backend, err := c.Connect(ctx, target)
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
	if operation == "" {
		return runMutation(ctx, backend, capabilities, mutation, *apply)
	}
	return runRead(ctx, backend, operation, radio, capabilities)
}

func validWriteResource(resource string) bool {
	return resource == "wlans" || resource == "radios" || resource == "wlans/credentials"
}

func matchesWirelessRoute(resource, method string, mutation wireless.Mutation) bool {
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
	return wireless.Change{}, wireless.Unsupported("wireless mutations are unavailable")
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

func readMutation(ctx context.Context, in io.Reader) (wireless.Mutation, error) {
	type result struct {
		mutation wireless.Mutation
		err      error
	}
	done := make(chan result, 1)
	// Stdin may be a pipe whose producer never closes it. The command can
	// return on cancellation even if this read is still waiting for EOF.
	go func() {
		mutation, err := decodeMutation(in)
		done <- result{mutation, err}
	}()
	select {
	case decoded := <-done:
		if ctx.Err() == nil {
			return decoded.mutation, decoded.err
		}
	case <-ctx.Done():
	}
	return wireless.Mutation{}, wireless.Unavailable("canceled while reading wireless mutation")
}

func decodeMutation(in io.Reader) (wireless.Mutation, error) {
	var mutation wireless.Mutation
	body, err := io.ReadAll(io.LimitReader(in, maxRequest+1))
	if err != nil || len(body) > maxRequest {
		return mutation, invalid("could not read mutation or input exceeds 1 MiB")
	}
	if !utf8.Valid(body) || !validUnicodeEscapes(body) || checkJSONValue(json.NewDecoder(bytes.NewReader(body)), 0) != nil {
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

// Reject lone UTF-16 surrogates before encoding/json can replace them with
// U+FFFD and change the identity of an exact SSID.
func validUnicodeEscapes(body []byte) bool {
	for i := 0; i+1 < len(body); i++ {
		if body[i] != '\\' {
			continue
		}
		i++
		if body[i] != 'u' || i+5 > len(body) {
			continue
		}
		code, err := strconv.ParseUint(string(body[i+1:i+5]), 16, 16)
		if err != nil {
			return false
		}
		i += 4
		if code >= 0xdc00 && code <= 0xdfff {
			return false
		}
		if code >= 0xd800 && code <= 0xdbff {
			if i+7 > len(body) || body[i+1] != '\\' || body[i+2] != 'u' {
				return false
			}
			low, err := strconv.ParseUint(string(body[i+3:i+7]), 16, 16)
			if err != nil || low < 0xdc00 || low > 0xdfff {
				return false
			}
			i += 6
		}
	}
	return true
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
	case "device", "capabilities", "wlans", "radios", "clients", "neighbors", "survey", "scan":
		return true
	}
	return false
}

func runRead(ctx context.Context, backend wireless.Backend, operation, radio string, caps wireless.Capabilities) (any, error) {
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
	case "scan":
		if reader, ok := backend.(wireless.Scanner); ok && caps.Scan {
			return reader.Scan(ctx, radio)
		}
	}
	return nil, wireless.Unsupported("operation is not available on this profile")
}
