package switchcli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/cavanaug/lancontrol/internal/apisession"
	switchschema "github.com/cavanaug/lancontrol/schemas/switch/v1"
)

// apiOperation is the part of a registered route that defines its public contract.
type apiOperation struct {
	Method, Path, ID, ReadSchema, WriteResource, Action, IDField, IDType string
	BodyRequired, PreviewOnly                                            bool
	RequestSchema                                                        string
	ApplyOnly                                                            bool
}

type apiSchema = map[string]any

func apiOpenAPI(operations []apiOperation) ([]byte, error) {
	document, err := loadAPISchema("openapi-base.json")
	if err != nil {
		return nil, err
	}
	resources, err := loadAPISchema("resources.json")
	if err != nil {
		return nil, err
	}
	mutation, err := loadAPISchema("mutation.json")
	if err != nil {
		return nil, err
	}
	components := document["components"].(apiSchema)
	components["responses"] = apiErrorResponses()
	bundle := apiSchemaBundle{
		resources:  resources["$defs"].(apiSchema),
		mutation:   mutation,
		components: components["schemas"].(apiSchema),
	}
	paths := make(map[string]apiSchema)
	var sessionRoutes []apisession.Route
	ids := make(map[string]bool, len(operations))
	for _, op := range operations {
		method := strings.ToLower(op.Method)
		if op.ID == "" || ids[op.ID] {
			return nil, fmt.Errorf("empty or duplicate operation ID %q", op.ID)
		}
		if paths[op.Path] == nil {
			paths[op.Path] = make(apiSchema)
		}
		if _, exists := paths[op.Path][method]; exists {
			return nil, fmt.Errorf("duplicate OpenAPI route %s %s", op.Method, op.Path)
		}
		operation, err := bundle.operation(op)
		if err != nil {
			return nil, fmt.Errorf("%s %s: %w", op.Method, op.Path, err)
		}
		paths[op.Path][method] = operation
		if canStageSessionRoute(op) {
			sessionRoute := apisession.Route{Method: op.Method, Path: op.Path, Force: op.WriteResource == "vlan" || op.WriteResource == "interface"}
			if op.IDType == "integer" {
				sessionRoute.IDPattern = `(?:[1-9][0-9]{0,2}|[1-3][0-9]{3}|40(?:[0-8][0-9]|9[0-4]))`
			}
			if op.BodyRequired {
				body := operation["requestBody"].(apiSchema)["content"].(apiSchema)["application/json"].(apiSchema)
				sessionRoute.Body = body["schema"].(apiSchema)
			}
			sessionRoutes = append(sessionRoutes, sessionRoute)
		}
		ids[op.ID] = true
	}
	document["paths"] = paths
	transport := document["x-lanctl-transport"].(apiSchema)
	transport["session"] = apisession.OpenAPI(bundle.components,
		[]string{"api", "session", "--host", "{host}"},
		[][]string{{"--username", "{username}"}, {"--allow-http"}, {"--verified-only"}}, sessionRoutes)
	encoded, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(encoded, '\n'), nil
}

func loadAPISchema(name string) (apiSchema, error) {
	source, err := switchschema.Files.ReadFile(name)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(source))
	decoder.UseNumber() // Keep integer bounds such as uint64's maximum exact.
	var result apiSchema
	if err := decoder.Decode(&result); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return result, nil
}

type apiSchemaBundle struct {
	resources, mutation, components apiSchema
}

func apiComponentRef(name string) apiSchema {
	return apiSchema{"$ref": "#/components/schemas/" + name}
}

func (b apiSchemaBundle) definition(source, name string) (apiSchema, error) {
	defs := b.resources
	if source == "mutation" {
		defs = b.mutation["$defs"].(apiSchema)
	}
	schema, ok := defs[name].(apiSchema)
	if !ok {
		return nil, fmt.Errorf("unknown %s schema %q", source, name)
	}
	return schema, nil
}

func (b apiSchemaBundle) ref(source, name string) (apiSchema, error) {
	component := source + "_" + name
	if _, ok := b.components[component]; !ok {
		schema, err := b.definition(source, name)
		if err != nil {
			return nil, err
		}
		b.components[component] = nil // Reserve the component for recursive refs.
		normalized, err := b.normalize(source, schema)
		if err != nil {
			return nil, err
		}
		b.components[component] = normalized
	}
	return apiComponentRef(component), nil
}

func apiSourceRef(source, ref string) (string, string, error) {
	if name, ok := strings.CutPrefix(ref, "#/$defs/"); ok {
		return source, name, nil
	}
	if name, ok := strings.CutPrefix(ref, "resources.json#/$defs/"); ok {
		return "resource", name, nil
	}
	return "", "", fmt.Errorf("cannot bundle schema reference %q", ref)
}

func (b apiSchemaBundle) normalize(source string, value any) (any, error) {
	switch node := value.(type) {
	case apiSchema:
		result := make(apiSchema, len(node))
		for key, child := range node {
			if ref, ok := child.(string); key == "$ref" && ok {
				target, name, err := apiSourceRef(source, ref)
				if err != nil {
					return nil, err
				}
				component, err := b.ref(target, name)
				if err != nil {
					return nil, err
				}
				result[key] = component[key]
				continue
			}
			entry, err := b.normalize(source, child)
			if err != nil {
				return nil, err
			}
			result[key] = entry
		}
		return result, nil
	case []any:
		result := make([]any, len(node))
		for i, child := range node {
			entry, err := b.normalize(source, child)
			if err != nil {
				return nil, err
			}
			result[i] = entry
		}
		return result, nil
	default:
		return value, nil
	}
}

func (b apiSchemaBundle) operation(op apiOperation) (apiSchema, error) {
	hasID := slices.Contains(strings.Split(op.Path, "/"), "{id}")
	literal := op.Path
	if hasID {
		literal = strings.Replace(literal, "{id}", "", 1)
	}
	if len(op.Path) < 2 || op.Path[0] != '/' || strings.ContainsAny(literal, "{}?#") ||
		hasID && op.IDType != "string" && op.IDType != "integer" ||
		!hasID && (op.IDField != "" || op.IDType != "") {
		return nil, fmt.Errorf("invalid path template or ID metadata")
	}
	operation := apiSchema{"operationId": op.ID}
	var data, idSchema apiSchema
	if hasID {
		idSchema = apiSchema{"type": op.IDType}
		if op.IDType == "integer" {
			idSchema["minimum"] = 1
		} else {
			idSchema["minLength"] = 1
		}
	}
	switch op.Method {
	case "GET":
		if op.WriteResource != "" || op.BodyRequired || op.PreviewOnly || op.ApplyOnly {
			return nil, fmt.Errorf("GET must describe a read")
		}
		var err error
		data, err = b.ref("resource", op.ReadSchema)
		if err != nil {
			return nil, err
		}
		if hasID && op.ReadSchema == "vlan" {
			idSchema, err = b.ref("mutation", "vlan_id")
			if err != nil {
				return nil, err
			}
		}
	case "POST", "PATCH", "DELETE":
		if op.RequestSchema != "" {
			body, err := b.ref("resource", op.RequestSchema)
			if err != nil {
				return nil, err
			}
			data, err = b.ref("resource", op.ReadSchema)
			if err != nil {
				return nil, err
			}
			operation["requestBody"] = apiSchema{"required": true, "content": apiJSONContent(body)}
			if op.ApplyOnly {
				operation["x-lanctl-required-arguments"] = []string{"--apply"}
			} else {
				operation["x-lanctl-required-arguments"] = []string{}
			}
			break
		}
		if op.ApplyOnly {
			if op.Method != "POST" || op.BodyRequired || op.PreviewOnly || op.WriteResource != "" {
				return nil, fmt.Errorf("invalid standalone apply operation")
			}
			var err error
			data, err = b.ref("resource", op.ReadSchema)
			if err != nil {
				return nil, err
			}
			operation["x-lanctl-required-arguments"] = []string{"--apply"}
			break
		}
		expectedAction := map[string]string{"POST": "create", "PATCH": "update", "DELETE": "delete"}[op.Method]
		if op.Action != expectedAction || hasID != (op.IDField != "") || op.Method == "DELETE" && hasID && op.BodyRequired {
			return nil, fmt.Errorf("invalid mutation action, ID, or body policy")
		}
		body, id, err := b.mutationBody(op)
		if err != nil {
			return nil, err
		}
		if id != nil {
			maps.Copy(idSchema, id)
		}
		if op.BodyRequired {
			operation["requestBody"] = apiSchema{"required": true, "content": apiJSONContent(body)}
		}
		snapshot, err := b.mutationSnapshot(op.WriteResource)
		if err != nil {
			return nil, err
		}
		data = apiComponentRef("change")
		properties := apiSchema{"before": snapshot, "after": snapshot}
		if op.WriteResource == "management_ipv4" && !op.PreviewOnly {
			operation["x-lanctl-verification-address"] = apiSchema{
				"flag": "--verify-address", "description": "Optional IPv4 address for readback after enabling DHCP with --apply.",
			}
		}
		if op.PreviewOnly {
			operation["x-lanctl-preview-only"] = true
			properties["dry_run"] = apiSchema{"const": true}
		}
		data["properties"] = properties
	default:
		return nil, fmt.Errorf("unsupported method %q", op.Method)
	}
	if idSchema != nil {
		operation["parameters"] = []apiSchema{{
			"name": "id", "in": "path", "required": true, "schema": idSchema,
			"description": "Device-local resource ID. Encode as one path segment.",
		}}
	}
	operation["responses"] = apiOperationResponses(op, data)
	return operation, nil
}

// Result values come from the driver, so some operations report a scoped row
// or a full configuration rather than the type used for the request body.
var apiMutationResultShapes = map[string][]string{
	"access_vlan":        {"access_vlan"},
	"boot_firmware":      {"boot_firmware"},
	"boot_configuration": {"boot_configuration"},

	"arp_inspection":   {"dai"},
	"bpdu_passthrough": {"bpdu_passthrough"},
	"dhcp_snooping":    {"dhcp_global", "dhcp_vlan", "trusted_port"},
	"igmp_config":      {"multicast_global", "multicast_vlan"},
	"igmp_fast_leave":  {"fast_leave_port"},
	"interface":        {"interface"},
	"lacp":             {"lacp_settings"},
	"lacp_ports":       {"lacp_port"},
	"lag_config":       {"lag_slot"},
	"lldp":             {"lldp"},
	"loop_detection":   {"loop_detection"},
	"management_ipv4":  {"management_ipv4"},
	"management_web":   {"management_web"},
	"mirror_sessions":  {"mirror_session"},
	"mld_config":       {"multicast_global", "multicast_vlan"},
	"mld_fast_leave":   {"fast_leave_port"},
	"mstp_instances":   {"mstp_instance"},
	"mstp_region":      {"mstp_region"},
	"ntp":              {"ntp"},
	"poe_ports":        {"poe_config"},
	"qos":              {"qos_global"},
	"qos_ports":        {"qos_port"},
	"rstp":             {"rstp"},
	"rstp_ports":       {"rstp_port"},
	"ssh_cli":          {"cli_access"},
	"storm_control":    {"storm_port"},
	"syslog":           {"syslog"},
	"system_settings":  {"system_settings"},
	"telnet_cli":       {"cli_access"},
	"vlan":             {"vlan"},
	"vlan_mode":        {"vlan_mode"},
}

func (b apiSchemaBundle) mutationSnapshot(resource string) (apiSchema, error) {
	shapes := apiMutationResultShapes[resource]
	if len(shapes) == 0 {
		return b.ref("resource", "mutation_value")
	}
	alternatives := []apiSchema{{"type": "null"}}
	for _, shape := range shapes {
		ref, err := b.ref("resource", shape)
		if err != nil {
			return nil, err
		}
		alternatives = append(alternatives, ref)
	}
	return apiSchema{"anyOf": alternatives}, nil
}

// The intent envelope stores action-specific constraints separately from the
// shared field definitions. Follow the applicable branch (including nested
// action choices) before projecting away a path-supplied field.
func apiMutationRules(choices any, resource, action string) ([]apiSchema, bool) {
	variants, _ := choices.([]any)
	for _, entry := range variants {
		variant := entry.(apiSchema)
		properties := variant["properties"].(apiSchema)
		resourceRule, _ := properties["resource"].(apiSchema)
		actionRule, _ := properties["action"].(apiSchema)
		actions, _ := actionRule["enum"].([]any)
		if resourceRule["const"] != nil && resourceRule["const"] != resource ||
			actionRule != nil && actionRule["const"] != action && !slices.Contains(actions, any(action)) {
			continue
		}
		var rules []apiSchema
		if body, ok := properties[resource].(apiSchema); ok {
			rules = append(rules, body)
		}
		if nested := variant["oneOf"]; nested != nil {
			child, ok := apiMutationRules(nested, resource, action)
			if !ok {
				continue
			}
			rules = append(rules, child...)
		}
		return rules, true
	}
	return nil, false
}

func (b apiSchemaBundle) mutationBody(op apiOperation) (body, id apiSchema, err error) {
	source := "mutation"
	properties := b.mutation["properties"].(apiSchema)
	intent, found := properties[op.WriteResource].(apiSchema)
	var rules []apiSchema
	if found {
		var supported bool
		if rules, supported = apiMutationRules(b.mutation["oneOf"], op.WriteResource, op.Action); !supported {
			return nil, nil, fmt.Errorf("%s does not support %s", op.WriteResource, op.Action)
		}
		if ref, ok := intent["$ref"].(string); ok {
			var name string
			source, name, err = apiSourceRef(source, ref)
			if err != nil {
				return nil, nil, err
			}
			intent, err = b.definition(source, name)
		}
	} else {
		intent, err = b.definition(source, op.WriteResource)
	}
	if err != nil {
		return nil, nil, err
	}
	normalized, err := b.normalize(source, intent)
	if err != nil {
		return nil, nil, err
	}
	body = normalized.(apiSchema)
	fields, ok := body["properties"].(apiSchema)
	if !ok {
		return nil, nil, fmt.Errorf("mutation schema %q has no properties", op.WriteResource)
	}
	required, _ := body["required"].([]any)
	for _, rule := range rules {
		extra, _ := rule["required"].([]any)
		for _, field := range extra {
			if !slices.Contains(required, field) {
				required = append(required, field)
			}
		}
		for key, value := range rule {
			switch key {
			case "properties":
				for field, constraints := range value.(apiSchema) {
					maps.Copy(fields[field].(apiSchema), constraints.(apiSchema))
				}
			case "minProperties", "maxProperties":
				body[key] = value
			}
		}
	}
	if op.IDField != "" {
		id, ok = fields[op.IDField].(apiSchema)
		if !ok {
			return nil, nil, fmt.Errorf("unknown path ID field %q in %s", op.IDField, op.WriteResource)
		}
		delete(fields, op.IDField)
		required = slices.DeleteFunc(required, func(field any) bool { return field == op.IDField })
	}
	if len(required) == 0 {
		delete(body, "required")
	} else {
		body["required"] = required
	}
	if !op.BodyRequired {
		return nil, id, nil
	}
	// A body is one nonempty object. Intent limits count the ID even when
	// the path supplies it, so adjust them after projection.
	for _, key := range []string{"minProperties", "maxProperties"} {
		var limit int64
		if count, ok := body[key].(json.Number); ok {
			limit, err = count.Int64()
			if err != nil {
				return nil, nil, fmt.Errorf("invalid %s: %w", key, err)
			}
			if id != nil {
				limit--
			}
		} else if key == "maxProperties" {
			continue
		}
		if key == "minProperties" {
			limit = max(1, limit)
		}
		body[key] = limit
	}
	body["additionalProperties"] = false
	return body, id, nil
}

func apiJSONContent(schema apiSchema) apiSchema {
	return apiSchema{"application/json": apiSchema{"schema": schema}}
}

func apiOpenAPIEnvelope(key string, payload apiSchema) apiSchema {
	return apiSchema{
		"type": "object", "required": []string{"api_version", key}, "additionalProperties": false,
		"properties": apiSchema{
			"api_version": apiSchema{"type": "integer", "const": apiVersion},
			"warnings":    apiComponentRef("warnings"),
			key:           payload,
		},
	}
}

var apiOpenAPIFailures = [...]struct{ status, code, description string }{
	{"400", "invalid_request", "Invalid arguments, path encoding, or request fields."},
	{"401", "authentication_failed", "The device rejected authentication."},
	{"404", "not_found", "The resource does not exist."},
	{"405", "method_not_allowed", "The method is not registered for the requested path."},
	{"409", "conflict", "A mutation conflicts with running state or a safety check."},
	{"500", "apply_uncertain", "A write was attempted but the resulting state could not be verified. Reread live state before retrying."},
	{"501", "unavailable", "Lancontrol has not implemented the requested operation for this profile."},
	{"503", "operation_failed", "The invocation could not connect or complete a required operation, read, or probe."},
	{"422", "unsupported", "Lancontrol cannot offer the requested operation, fields, or options; firmware absence is not established."},
	{"424", "fw_unsupported", "The exact stock firmware was confirmed not to support the requested capability."},
}

func apiErrorResponses() apiSchema {
	responses := make(apiSchema, len(apiOpenAPIFailures))
	for _, failure := range apiOpenAPIFailures {
		payload := apiComponentRef("error")
		payload["properties"] = apiSchema{"code": apiSchema{"const": failure.code}}
		responses[failure.code] = apiSchema{
			"description": failure.description,
			"content":     apiJSONContent(apiOpenAPIEnvelope("error", payload)),
		}
	}
	return responses
}

func apiOperationResponses(op apiOperation, data apiSchema) apiSchema {
	responses := apiSchema{
		"200": apiSchema{"description": "Successful invocation.", "content": apiJSONContent(apiOpenAPIEnvelope("data", data))},
	}
	for _, failure := range apiOpenAPIFailures {
		if failure.code == "conflict" && op.Method == "GET" ||
			failure.code == "apply_uncertain" && (op.Method == "GET" || op.PreviewOnly || op.RequestSchema != "" && !op.ApplyOnly) {
			continue
		}
		responses[failure.status] = apiSchema{"$ref": "#/components/responses/" + failure.code}
	}
	return responses
}
