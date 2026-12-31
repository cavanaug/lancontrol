package lancli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/url"
	"os"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/cavanaug/lancontrol/internal/debuglog"
	wiredOpenWrt "github.com/cavanaug/lancontrol/internal/drivers/switching/openwrt"
	"github.com/cavanaug/lancontrol/internal/drivers/wireless/omada"
	"github.com/cavanaug/lancontrol/internal/drivers/wireless/openwrt"
	"github.com/cavanaug/lancontrol/internal/inventory"
	"github.com/cavanaug/lancontrol/internal/switchcli"
	"github.com/cavanaug/lancontrol/internal/wificli"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

const (
	switchSchema   = "switch-v1"
	wirelessSchema = "wireless-v1"
)

const lanAPIUsage = `Automation API v1 (local process, not HTTP)

  lanctl api openapi                                      List contracts offline
  lanctl api openapi --schema {switch-v1|wireless-v1}      Export one OpenAPI document
  lanctl api METHOD /RESOURCE [--schema SCHEMA] TARGET [OPTIONS]
  lanctl api session --schema {switch-v1|wireless-v1} --host HOST

Unique method/path pairs select their contract automatically. GET /device
and GET /capabilities require --schema immediately after the path because
the domain-specific response shapes differ. A JSON Lines session requires one
schema and does not mix contracts. The schema selects a wire contract,
not a device type. Check its /capabilities before using a resource.

Append --host HOST or use --replay DIRECTORY on replay-enabled wireless
reads. See the selected OpenAPI document for target options, body input,
mutation flags and session framing. One-shot requests emit one JSON result;
check both exit status and error.code. Check each JSON Lines reply separately.
`

func runAPI(ctx context.Context, args []string, in *os.File, out, stderr io.Writer, version string) int {
	if asksLANAPIHelp(args) {
		if _, err := io.WriteString(out, lanAPIUsage); err != nil {
			return 1
		}
		return 0
	}
	if len(args) != 0 && args[0] == "openapi" {
		schema, remaining, ok := takeAPISchema(args[1:])
		if !ok || len(remaining) != 0 {
			return lanAPIError(out, "invalid_request", "Use lanctl api openapi [--schema switch-v1|wireless-v1] without a target.")
		}
		return runLANOpenAPI(out, schema)
	}
	var input io.Reader = strings.NewReader("")
	if in != nil {
		input = in
	}
	if len(args) != 0 && args[0] == "session" {
		schema, remaining, ok := takeAPISchema(args[1:])
		if !ok || schema == "" {
			return lanAPIError(out, "invalid_request", "JSON Lines sessions require --schema switch-v1 or --schema wireless-v1 immediately after session; sessions cannot mix contracts.")
		}
		return runAPISchema(ctx, schema, append([]string{"session"}, remaining...), input, out, stderr, version)
	}
	if len(args) < 2 {
		return lanAPIError(out, "invalid_request", "Provide a method and resource path; see lanctl api openapi.")
	}
	method, path := strings.ToUpper(args[0]), args[1]
	switch method {
	case "GET", "POST", "PATCH", "DELETE":
	default:
		return lanAPIError(out, "invalid_request", "Method must be get, post, patch, or delete.")
	}
	if !validLANAPIPath(path) {
		return lanAPIError(out, "invalid_request", "Expected an absolute resource path with valid UTF-8 segments and no query or fragment.")
	}
	switchPath, switchMethod := switchcli.LANAPIRoute(method, path)
	wirelessPath, wirelessMethod := wificli.LANAPIRoute(method, path)
	schema, remaining, ok := takeAPISchema(args[2:])
	if !ok {
		return lanAPIError(out, "invalid_request", "Select --schema switch-v1 or --schema wireless-v1 immediately after the resource path.")
	}
	if !switchMethod && !wirelessMethod {
		if switchPath || wirelessPath {
			return lanAPIError(out, "method_not_allowed", "The resource does not support this method.")
		}
		return lanAPIError(out, "not_found", "The resource path does not exist.")
	}
	if schema == "" {
		if switchMethod && wirelessMethod {
			return lanAPIError(out, "invalid_request", "This route has two v1 response contracts; select --schema switch-v1 or --schema wireless-v1 immediately after the resource path.")
		}
		if switchMethod {
			schema = switchSchema
		} else {
			schema = wirelessSchema
		}
	} else if schema == switchSchema && !switchMethod || schema == wirelessSchema && !wirelessMethod {
		return lanAPIError(out, "invalid_request", "The selected schema does not define this method and path.")
	}
	return runAPISchema(ctx, schema, append([]string{args[0], path}, remaining...), input, out, stderr, version)
}

func asksLANAPIHelp(args []string) bool {
	if len(args) > 0 && (args[0] == "openapi" || args[0] == "session") {
		_, remaining, ok := takeAPISchema(args[1:])
		if !ok {
			return false
		}
		args = remaining
	}
	return len(args) == 1 && (args[0] == "--help" || args[0] == "-h")
}

// Schema selection is positional so it cannot consume a backend option's value.
func takeAPISchema(args []string) (schema string, remaining []string, ok bool) {
	if len(args) == 0 {
		return "", args, true
	}
	key, schema, inline := strings.Cut(args[0], "=")
	if key != "--schema" {
		return "", args, true
	}
	remaining = args[1:]
	if !inline {
		if len(remaining) == 0 {
			return "", nil, false
		}
		schema, remaining = remaining[0], remaining[1:]
	}
	return schema, remaining, schema == switchSchema || schema == wirelessSchema
}

func runLANOpenAPI(out io.Writer, schema string) int {
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	if schema == "" {
		type contract struct {
			Schema string   `json:"schema"`
			Argv   []string `json:"argv"`
		}
		contracts := []contract{
			{switchSchema, []string{"api", "openapi", "--schema", switchSchema}},
			{wirelessSchema, []string{"api", "openapi", "--schema", wirelessSchema}},
		}
		if err := encoder.Encode(map[string]any{"api_version": 1, "executable": "lanctl", "contracts": contracts}); err != nil {
			return 1
		}
		return 0
	}
	load := switchcli.LANOpenAPI
	if schema == wirelessSchema {
		load = wificli.LANOpenAPI
	}
	source, err := load()
	if err != nil {
		return lanAPIError(out, "operation_failed", "Could not load the requested OpenAPI contract.")
	}
	decoder := json.NewDecoder(bytes.NewReader(source))
	decoder.UseNumber() // Preserve exact integer bounds in the source schema.
	var document map[string]any
	if err := decoder.Decode(&document); err != nil {
		return lanAPIError(out, "operation_failed", "Could not decode the requested OpenAPI contract.")
	}
	// These are the generated in-process documents. Keep their schemas and
	// operation metadata; only describe how to invoke them through lanctl.
	info := document["info"].(map[string]any)
	info["title"] = "lanctl Automation API (" + schema + ")"
	info["description"] = "Local process API for the " + schema + " contract. There is no HTTP listener. GET /capabilities reports target-specific operation support."
	transport := document["x-lanctl-transport"].(map[string]any)
	transport["executable"] = "lanctl"
	transport["argv"] = slices.Insert[[]any, any](transport["argv"].([]any), 3, "--schema", schema)
	transport["schema"] = schema
	session := transport["session"].(map[string]any)
	session["argv"] = slices.Insert[[]any, any](session["argv"].([]any), 2, "--schema", schema)
	for _, item := range transport["examples"].([]any) {
		example := item.(map[string]any)
		example["argv"] = slices.Insert[[]any, any](example["argv"].([]any), 3, "--schema", schema)
	}
	if err := encoder.Encode(document); err != nil {
		return 1
	}
	return 0
}

func runAPISchema(ctx context.Context, schema string, args []string, in io.Reader, out, stderr io.Writer, version string) int {
	if schema == switchSchema {
		return switchcli.LANAPIWithConnectionResolver(ctx, args, in, out, stderr, arubaWiredAPI)
	}
	connect := func(ctx context.Context, target wificli.Target) (ap wireless.Backend, err error) {
		if target.Replay != "" {
			ap, err = omada.OpenReplay(target.Replay)
			debuglog.FromContext(ctx).Transportf(1, debuglog.Info, "replay", "qualify", "Qualify device",
				"driver=%q%s outcome=%s", "Omada replay", wirelessLogIdentity(ctx, ap, err).LogFields(), debuglog.Outcome(err))
			return ap, err
		}
		defer func() {
			debuglog.SSHQualification(ctx, "OpenWrt wireless", wirelessLogIdentity(ctx, ap, err), err)
		}()
		if strings.HasPrefix(target.Host, "ssh://") {
			// A unified inventory URI may scope wired operations to a bridge.
			// Validate the entire endpoint before using its SSH origin for RF.
			endpoint, err := url.Parse(target.Host)
			if err != nil {
				return nil, &wireless.Failure{Code: "invalid_request", Message: "invalid SSH management URI"}
			}
			if endpoint.Path != "" {
				if _, err := wiredOpenWrt.SSHAddress(target.Host, target.Username); err != nil {
					return nil, &wireless.Failure{Code: "invalid_request", Message: "provide ssh://[USER@]HOST[:PORT][/BRIDGE] without a password"}
				}
				endpoint.Path, endpoint.RawPath = "", ""
				target.Host = endpoint.String()
			}
		}
		return openwrt.Open(ctx, target.Host, target.Username, target.VerifiedOnly)
	}
	cli := wificli.CLI{Version: version, Connect: connect, ConnectInventory: func(ctx context.Context, target wificli.Target, resolved inventory.Target) (wireless.Backend, error) {
		if arubaHint(resolved) {
			return openAruba(ctx, resolved, target.Username, target.VerifiedOnly)
		}
		target.Host, target.Username = resolved.Endpoint(target.Username)
		return connect(ctx, target)
	}}
	return cli.LANAPI(ctx, args, in, out, stderr)
}

func wirelessLogIdentity(ctx context.Context, ap wireless.Backend, err error) debuglog.DeviceIdentity {
	if err != nil || !debuglog.FromContext(ctx).Enabled(1) {
		return debuglog.DeviceIdentity{}
	}
	id, err := ap.Device(ctx)
	if err != nil {
		return debuglog.DeviceIdentity{}
	}
	return debuglog.DeviceIdentity{Vendor: id.Vendor, Model: id.Model, Board: id.Board, Firmware: id.Firmware}
}

func validLANAPIPath(path string) bool {
	if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "?#\\") || strings.ContainsFunc(path, unicode.IsSpace) {
		return false
	}
	for _, raw := range strings.Split(path[1:], "/") {
		segment, err := url.PathUnescape(raw)
		if err != nil || raw == "." || raw == ".." || segment == "" || !utf8.ValidString(segment) || strings.ContainsFunc(segment, unicode.IsControl) {
			return false
		}
	}
	return true
}

func lanAPIError(out io.Writer, code, message string) int {
	_ = json.NewEncoder(out).Encode(map[string]any{
		"api_version": 1,
		"error":       map[string]string{"code": code, "message": message},
	})
	return 1
}
