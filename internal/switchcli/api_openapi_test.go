package switchcli

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"
)

func TestAPIOpenAPIRequestFieldsMatchRouter(t *testing.T) {
	document := testAPIOpenAPI(t, apiOperations()...)
	for _, route := range apiRoutes {
		body := testAPIMap(document, "paths", route.Path, strings.ToLower(route.Method), "requestBody")
		if !route.BodyRequired {
			if body != nil {
				t.Errorf("%s %s advertises request data", route.Method, route.Path)
			}
			continue
		}
		fields := testAPIMap(body, "content", "application/json", "schema", "properties")
		allowed := slices.DeleteFunc(slices.Clone(apiWriteFields[route.WriteResource]), func(field string) bool {
			return field == route.IDField
		})
		slices.Sort(allowed)
		if advertised := slices.Sorted(maps.Keys(fields)); !slices.Equal(advertised, allowed) {
			t.Errorf("%s %s: schema fields %v, dispatch fields %v", route.Method, route.Path, advertised, allowed)
		}
	}
}

func TestAPIOpenAPIBundlesResourceOperations(t *testing.T) {
	document := testAPIOpenAPI(t,
		apiOperation{Method: "GET", Path: "/interfaces/{id}/counters", ID: "getInterfaceCounters", IDType: "string", ReadSchema: "interface_counter_row"},
		apiOperation{Method: "POST", Path: "/vlans", ID: "createVLAN", WriteResource: "vlan", Action: "create", BodyRequired: true},
		apiOperation{Method: "PATCH", Path: "/vlans/{id}", ID: "updateVLAN", WriteResource: "vlan", Action: "update", IDField: "vlan_id", IDType: "integer", BodyRequired: true},
		apiOperation{Method: "DELETE", Path: "/vlans/{id}", ID: "deleteVLAN", WriteResource: "vlan", Action: "delete", IDField: "vlan_id", IDType: "integer"},
		apiOperation{Method: "POST", Path: "/spanning-tree/mstp/instances", ID: "createMSTP", WriteResource: "mstp_instances", Action: "create", BodyRequired: true},
		apiOperation{Method: "PATCH", Path: "/management/ipv4", ID: "previewManagementIPv4", WriteResource: "management_ipv4", Action: "update", BodyRequired: true, PreviewOnly: true},
	)
	if document["openapi"] != "3.1.0" || document["servers"] != nil {
		t.Fatal("expected a process-only OpenAPI 3.1 document")
	}
	transport := document["x-switchctl-transport"].(map[string]any)
	if got := transport["argv"].([]any); !slices.Equal(got, []any{"api", "{method-lowercase}", "{resource-path}"}) {
		t.Errorf("transport argv is %v", got)
	}
	paths := document["paths"].(map[string]any)
	get := testAPIMap(paths, "/interfaces/{id}/counters", "get")
	if get["operationId"] != "getInterfaceCounters" || get["requestBody"] != nil {
		t.Errorf("unexpected counters operation: %v", get)
	}
	id := get["parameters"].([]any)[0].(map[string]any)
	if id["required"] != true || testAPIMap(id, "schema")["type"] != "string" {
		t.Errorf("unexpected interface path parameter: %v", id)
	}
	data := testAPIMap(get, "responses", "200", "content", "application/json", "schema", "properties", "data")
	if data["$ref"] != "#/components/schemas/resource_interface_counter_row" {
		t.Errorf("counters response does not reference the row schema: %v", data)
	}
	post := testAPIMap(paths, "/vlans", "post", "requestBody", "content", "application/json", "schema")
	if got := post["required"].([]any); !slices.Contains(got, "vlan_id") || !slices.Contains(got, "name") {
		t.Errorf("VLAN create required fields: %v", got)
	}
	patch := testAPIMap(paths, "/vlans/{id}", "patch")
	body := testAPIMap(patch, "requestBody", "content", "application/json", "schema")
	if body["additionalProperties"] != false || body["minProperties"] != json.Number("1") ||
		testAPIMap(body, "properties")["vlan_id"] != nil || body["required"] != nil {
		t.Errorf("VLAN patch still accepts or requires the path ID in its body: %v", body)
	}
	if name := testAPIMap(body, "properties", "name"); name["minLength"] != json.Number("1") {
		t.Errorf("VLAN patch lost its name constraint: %v", name)
	}
	snapshot := testAPIMap(patch, "responses", "200", "content", "application/json", "schema", "properties", "data", "properties", "after")
	options := snapshot["anyOf"].([]any)
	if len(options) != 2 || options[0].(map[string]any)["type"] != "null" ||
		options[1].(map[string]any)["$ref"] != "#/components/schemas/resource_vlan" {
		t.Errorf("VLAN patch result is not a nullable VLAN: %v", snapshot)
	}
	if delete := testAPIMap(paths, "/vlans/{id}", "delete"); delete["requestBody"] != nil {
		t.Errorf("path-addressed DELETE advertises a request body: %v", delete)
	}
	instance := testAPIMap(paths, "/spanning-tree/mstp/instances", "post", "requestBody", "content", "application/json", "schema")
	if got := instance["required"].([]any); !slices.Contains(got, "id") || !slices.Contains(got, "vlans") {
		t.Errorf("MSTP instance create lost its action-specific requirement: %v", got)
	}
	preview := testAPIMap(paths, "/management/ipv4", "patch")
	if preview["x-switchctl-preview-only"] != true {
		t.Error("management IPv4 operation does not declare its preview-only policy")
	}
	if got := testAPIMap(document, "components", "schemas", "resource_traffic_counter_direction", "properties", "hc_octets")["maximum"]; got != json.Number("18446744073709551615") {
		t.Errorf("64-bit counter bound lost precision: %v", got)
	}
	checkAPILocalRefs(t, document, document)
}

func TestAPIOpenAPIRejectsInvalidRoutes(t *testing.T) {
	get := apiOperation{Method: "GET", Path: "/vlans", ID: "listVLANs", ReadSchema: "vlans"}
	for name, operations := range map[string][]apiOperation{
		"duplicate method path":    {get, {Method: "GET", Path: "/vlans", ID: "listAgain", ReadSchema: "vlans"}},
		"duplicate operation ID":   {get, {Method: "GET", Path: "/interfaces", ID: "listVLANs", ReadSchema: "interfaces"}},
		"missing read schema":      {{Method: "GET", Path: "/vlans", ID: "listVLANs", ReadSchema: "wrong"}},
		"missing intent ID field":  {{Method: "PATCH", Path: "/interfaces/{id}", ID: "patchInterface", WriteResource: "interface", Action: "update", IDField: "wrong", IDType: "string"}},
		"missing address type":     {{Method: "GET", Path: "/interfaces/{id}", ID: "getInterface", ReadSchema: "interface"}},
		"unsupported write action": {{Method: "POST", Path: "/interfaces", ID: "createInterface", WriteResource: "interface", Action: "create"}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := apiOpenAPI(operations); err == nil {
				t.Fatalf("exported invalid operations: %v", operations)
			}
		})
	}
}

func testAPIOpenAPI(t *testing.T, operations ...apiOperation) map[string]any {
	t.Helper()
	encoded, err := apiOpenAPI(operations)
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(strings.NewReader(string(encoded)))
	decoder.UseNumber()
	var document map[string]any
	if err := decoder.Decode(&document); err != nil {
		t.Fatal(err)
	}
	return document
}

func testAPIMap(object map[string]any, keys ...string) map[string]any {
	for _, key := range keys {
		object, _ = object[key].(map[string]any)
	}
	return object
}

func checkAPILocalRefs(t *testing.T, document map[string]any, value any) {
	t.Helper()
	switch node := value.(type) {
	case map[string]any:
		if ref, ok := node["$ref"].(string); ok {
			pointer, local := strings.CutPrefix(ref, "#/")
			if !local || testAPIMap(document, strings.Split(pointer, "/")...) == nil {
				t.Errorf("unresolved/broken schema reference: %s", ref)
			}
		}
		for _, child := range node {
			checkAPILocalRefs(t, document, child)
		}
	case []any:
		for _, child := range node {
			checkAPILocalRefs(t, document, child)
		}
	}
}
