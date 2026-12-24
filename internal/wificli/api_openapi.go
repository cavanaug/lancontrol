package wificli

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"strings"

	"github.com/cavanaug/switchctl/internal/apisession"
	"github.com/cavanaug/switchctl/internal/wireless"
	wifischema "github.com/cavanaug/switchctl/schemas/wifictl/v1"
)

func writeOpenAPI(out io.Writer) error {
	var document struct {
		OpenAPI      string         `json:"openapi"`
		Info         map[string]any `json:"info"`
		ExternalDocs map[string]any `json:"externalDocs"`
		Components   map[string]any `json:"components"`
		Paths        map[string]any `json:"paths"`
		CLI          map[string]any `json:"x-cli"`
		Transport    map[string]any `json:"x-switchctl-transport"`
	}
	source, err := wifischema.Files.ReadFile("openapi.json")
	if err != nil {
		return err
	}
	if err := decodeOpenAPISource(source, &document); err != nil {
		return err
	}
	schemas := document.Components["schemas"].(map[string]any)
	inlineReferences(schemas, "")
	for _, file := range []string{"mutation.json", "response.json", "resources.json"} {
		source, err := wifischema.Files.ReadFile(file)
		if err != nil {
			return err
		}
		var schema map[string]any
		if err := decodeOpenAPISource(source, &schema); err != nil {
			return err
		}
		name := strings.TrimSuffix(file, ".json") + "Document"
		inlineReferences(schema, name)
		schemas[name] = schema
	}
	document.ExternalDocs["url"] = "https://github.com/cavanaug/switchctl/blob/main/docs/wifictl/api-v1.md"
	defs := schemas["mutationDocument"].(map[string]any)["$defs"].(map[string]any)
	document.Paths = make(map[string]any)
	legacy := document.CLI["operations"].(map[string]any)
	for _, name := range []string{"device", "capabilities", "wlans", "radios", "clients", "neighbors", "survey", "rf", "regulatory", "scan"} {
		method := "GET"
		if name == "scan" {
			method = "POST"
		}
		data := legacy[name].(map[string]any)["data"].(string)
		addWirelessOpenAPIPath(document.Paths, method, "/"+name, name, data, "", nil)
	}
	var routes []apisession.Route
	for _, route := range wirelessMutationRoutes {
		body := wirelessMutationBodySchema(defs, route)
		addWirelessOpenAPIPath(document.Paths, route.method, route.path, route.operation, "Change", route.identifier, body)
		if route.supportsSession() {
			routes = append(routes, apisession.Route{Method: route.method, Path: route.path, Body: body})
		}
	}
	document.Transport["session"] = apisession.OpenAPI(schemas, []string{"api", "session", "--host", "{host}"},
		[][]string{{"--username", "{username}"}, {"--verified-only"}}, routes)
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return encoder.Encode(document)
}

func decodeOpenAPISource(source []byte, output any) error {
	decoder := json.NewDecoder(bytes.NewReader(source))
	decoder.UseNumber()
	return decoder.Decode(output)
}

func addWirelessOpenAPIPath(paths map[string]any, method, path, operationID, data, identifier string, body map[string]any) {
	jsonContent := func(schema map[string]any) map[string]any {
		return map[string]any{"application/json": map[string]any{"schema": schema}}
	}
	response := map[string]any{
		"type": "object", "required": []string{"api_version", "data"}, "additionalProperties": false,
		"properties": map[string]any{
			"api_version": map[string]any{"const": 1},
			"data":        map[string]any{"$ref": "#/components/schemas/" + data},
		},
	}
	operation := map[string]any{
		"operationId": operationID,
		"responses": map[string]any{
			"200": map[string]any{"description": "Success (exit code 0)", "content": jsonContent(response)},
			"default": map[string]any{"description": "Failure (exit code 1)", "content": jsonContent(map[string]any{
				"$ref": "#/components/schemas/Response", "required": []string{"error"},
			})},
		},
	}
	if identifier != "" {
		operation["parameters"] = []map[string]any{{
			"name": identifier, "in": "path", "required": true, "schema": map[string]any{"type": "string", "minLength": 1},
			"description": "Exact device-local identifier. Encode as one UTF-8 path segment.",
		}}
	}
	if body != nil {
		operation["requestBody"] = map[string]any{"required": true, "content": jsonContent(body)}
	}
	if operationID == "scan" {
		operation["x-cli-required-args"] = []string{"--radio", "{radio_id}"}
		operation["x-cli-optional-args"] = []string{"--frequency", "{frequency_mhz}"}
		operation["description"] = "Trigger passive discovery on the radio's operating channel by default. Repeat --frequency MHZ to select frequencies explicitly. Does not accept a request body or mutation mode."
	}
	if operationID == "rf" {
		operation["description"] = "Combine radio inventory, survey counters, cached neighbors and client observations. Does not trigger a scan."
	}
	if operationID == wireless.DisconnectClient {
		operation["description"] = "Disconnect one associated station and block it from the selected AP interface for 60 seconds. Requires --dry-run or --apply and cannot be staged."
		params := operation["parameters"].([]map[string]any)
		params[0]["schema"] = map[string]any{"type": "string", "pattern": "^([0-9a-fA-F]{2}:){5}[0-9a-fA-F]{2}$"}
	}
	if paths[path] == nil {
		paths[path] = make(map[string]any)
	}
	paths[path].(map[string]any)[strings.ToLower(method)] = operation
}

func wirelessMutationBodySchema(defs map[string]any, route wirelessMutationRoute) map[string]any {
	if route.payload == "" {
		return nil
	}
	schema := maps.Clone(defs[route.payload].(map[string]any))
	properties := maps.Clone(schema["properties"].(map[string]any))
	delete(properties, route.identifier)
	schema["properties"] = properties
	var required []any
	for _, field := range schema["required"].([]any) {
		if field != route.identifier {
			required = append(required, field)
		}
	}
	if route.operation == "wlan.create" || route.operation == "wlan.rotate-credentials" {
		required = append(required, "credentials")
	}
	if len(required) == 0 {
		delete(schema, "required")
	} else {
		schema["required"] = required
	}
	if route.payload == "radio" {
		schema["minProperties"] = 1
	}
	return schema
}

func inlineReferences(value any, document string) {
	switch node := value.(type) {
	case map[string]any:
		if ref, ok := node["$ref"].(string); ok {
			file, fragment, _ := strings.Cut(ref, "#")
			switch file {
			case "":
				if document != "" {
					node["$ref"] = "#/components/schemas/" + document + fragment
				}
			case "mutation.json", "response.json", "resources.json":
				node["$ref"] = "#/components/schemas/" + strings.TrimSuffix(file, ".json") + "Document" + fragment
			}
		}
		for key, child := range node {
			if key != "$ref" {
				inlineReferences(child, document)
			}
		}
	case []any:
		for _, child := range node {
			inlineReferences(child, document)
		}
	}
}
