package apisession

import (
	"regexp"
	"strings"
)

type Route struct {
	Method, Path string
	IDPattern    string
	Body         map[string]any
	Force        bool
}

// pathPattern uses the same single encoded path-segment boundary as the
// request parsers. Device-specific identifier validation is still required.
func (r Route) pathPattern() string {
	path := regexp.QuoteMeta(r.Path)
	id := r.IDPattern
	if id == "" {
		id = `[^/?#\\\s]+`
	}
	for _, wildcard := range []string{"id", "ssid"} {
		path = strings.ReplaceAll(path, regexp.QuoteMeta("{"+wildcard+"}"), id)
	}
	return "^" + path + "$"
}

func methodPattern(method string) string {
	var result strings.Builder
	result.WriteString("^")
	for _, char := range method {
		result.WriteString("[" + strings.ToUpper(string(char)) + strings.ToLower(string(char)) + "]")
	}
	result.WriteString("$")
	return result.String()
}

// OpenAPI adds the process protocol and its shared message schemas to a
// document without making session messages look like HTTP resource paths.
func OpenAPI(components map[string]any, argv []string, options [][]string, routes []Route) map[string]any {
	text := map[string]any{"type": "string"}
	number := map[string]any{"type": "integer", "minimum": 1}
	object := func(required []string, props map[string]any) map[string]any {
		return map[string]any{"type": "object", "required": required, "properties": props, "additionalProperties": false}
	}
	ref := func(name string) map[string]any {
		return map[string]any{"$ref": "#/components/schemas/" + name}
	}
	op := func(name string, required []string, props map[string]any) map[string]any {
		props["op"] = map[string]any{"const": name}
		return object(append([]string{"op"}, required...), props)
	}
	requests := []any{
		op("unstage", []string{"step"}, map[string]any{"step": number}),
		op("preview", nil, map[string]any{}),
		op("commit", nil, map[string]any{"preview_id": number}),
		op("exit", nil, map[string]any{}),
	}
	for _, route := range routes {
		force := map[string]any{"const": false}
		if route.Force {
			force = map[string]any{"type": "boolean"}
		}
		fields := map[string]any{
			"method": map[string]any{"type": "string", "pattern": methodPattern(route.Method)},
			"path":   map[string]any{"type": "string", "pattern": route.pathPattern()},
			"force":  force,
		}
		required := []string{"method", "path"}
		if route.Body != nil {
			required = append(required, "body")
			fields["body"] = route.Body
		}
		requests = append(requests, op("stage", required, fields))
	}
	components["sessionRequest"] = map[string]any{"oneOf": requests}
	components["sessionPersistence"] = object([]string{"save_mode"}, map[string]any{
		"save_mode": map[string]any{"enum": []string{"automatic", "separate_save", "unknown"}},
	})
	components["sessionStep"] = object([]string{"step", "status"}, map[string]any{
		"step": number, "status": map[string]any{
			"enum": []string{"planned", "verified", "unchanged", "failed_before_write", "uncertain", "not_attempted"},
		},
		"before": map[string]any{}, "after": map[string]any{}, "persistence": ref("sessionPersistence"),
		"warnings": map[string]any{"type": "array", "items": text},
	})
	steps := map[string]any{"type": "array", "items": ref("sessionStep")}
	reply := object([]string{"api_version"}, map[string]any{
		"api_version": map[string]any{"const": 1},
		"data": map[string]any{"oneOf": []any{
			object([]string{"step"}, map[string]any{"step": number}),
			object([]string{"exited"}, map[string]any{"exited": map[string]any{"const": true}}),
			object([]string{"steps"}, map[string]any{"steps": steps}),
			object([]string{"preview_id", "steps"}, map[string]any{"preview_id": number, "steps": steps}),
		}},
		"error": object([]string{"code", "message"}, map[string]any{
			"code": text, "message": text, "outcome": text, "steps": steps,
		}),
	})
	reply["oneOf"] = []any{map[string]any{"required": []string{"data"}}, map[string]any{"required": []string{"error"}}}
	components["sessionResponse"] = reply
	return map[string]any{
		"argv": argv, "connectionOptions": options, "framing": "json-lines",
		"request": ref("sessionRequest"), "response": ref("sessionResponse"),
		"limits": map[string]int{"lineBytes": maxLine, "bodyBytes": maxBody, "draftBytes": maxDraft, "steps": maxSteps},
		"description": "Send one newline-terminated request and read its response before sending the next. " +
			"Preview is optional; commit verifies the draft and keeps the session open. " +
			"Exit or EOF discards pending work. After a failed write attempt, exit and reread the device.",
	}
}
