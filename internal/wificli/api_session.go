package wificli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/cavanaug/switchctl/internal/apisession"
	"github.com/cavanaug/switchctl/internal/changeset"
	"github.com/cavanaug/switchctl/internal/wireless"
)

type wirelessSessionTarget struct {
	cli     CLI
	target  Target
	backend wireless.Backend
}

func (t *wirelessSessionTarget) service(ctx context.Context) (changeset.Service[wireless.Mutation], error) {
	if t.cli.Connect == nil {
		return nil, wireless.Unavailable("no wireless connector is configured")
	}
	if t.backend == nil {
		backend, err := t.cli.Connect(ctx, t.target)
		if err != nil {
			return nil, err
		}
		t.backend = backend
	}
	service, ok := t.backend.(changeset.Service[wireless.Mutation])
	if !ok {
		return nil, wireless.Unsupported("configuration sessions are not qualified for this profile")
	}
	return service, nil
}

func (t *wirelessSessionTarget) discardUnavailable(err error) {
	var failure *wireless.Failure
	if t.backend != nil && errors.As(err, &failure) && failure.Code == "unavailable" {
		t.backend.Close()
		t.backend = nil
	}
}

func (t *wirelessSessionTarget) PreviewChangeSet(ctx context.Context, ops []changeset.Operation[wireless.Mutation]) (changeset.Preview, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	service, err := t.service(ctx)
	if err != nil {
		return changeset.Preview{}, err
	}
	preview, err := service.PreviewChangeSet(ctx, ops)
	t.discardUnavailable(err)
	return preview, err
}

func (t *wirelessSessionTarget) CommitChangeSet(ctx context.Context, ops []changeset.Operation[wireless.Mutation], expected *changeset.Preview) (changeset.Result, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	service, err := t.service(ctx)
	if err != nil {
		return changeset.Result{}, err
	}
	result, err := service.CommitChangeSet(ctx, ops, expected)
	if !result.Attempted {
		t.discardUnavailable(err)
	}
	return result, err
}

func (c CLI) runAPISession(ctx context.Context, args []string, in io.Reader, out io.Writer) int {
	target := wirelessSessionTarget{cli: c}
	flags := flag.NewFlagSet("api session", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.Func("host", "one AP management target", singleValue(&target.target.Host))
	flags.Func("username", "management username", singleValue(&target.target.Username))
	flags.BoolVar(&target.target.VerifiedOnly, "verified-only", false, "require verified firmware for profile-specific operations")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 || target.target.Host == "" {
		_ = json.NewEncoder(out).Encode(envelope{
			Version: 1, Error: oneShotFailure(invalid("api session requires --host and accepts --username and --verified-only")),
		})
		return 1
	}
	resolved, err := target.target.resolve()
	if err != nil {
		_ = json.NewEncoder(out).Encode(envelope{Version: 1, Error: oneShotFailure(err)})
		return 1
	}
	target.target = resolved
	defer func() {
		if target.backend != nil {
			target.backend.Close()
		}
	}()
	if err := apisession.Run(ctx, in, out, apisession.Adapter[wireless.Mutation]{
		Parse:   parseSessionMutation,
		Service: &target,
		Failure: func(err error) apisession.Failure {
			var failure *wireless.Failure
			if errors.As(err, &failure) {
				return apisession.Failure{Code: failure.Code, Message: failure.Message}
			}
			return apisession.Failure{Code: "unavailable", Message: "wireless operation failed"}
		},
	}); err != nil {
		return 1
	}
	return 0
}

type wirelessMutationRoute struct {
	method, path, operation, payload, identifier string
}

var wirelessMutationRoutes = []wirelessMutationRoute{
	{"POST", "/wlans", wireless.CreateWLAN, "wlan", ""},
	{"PATCH", "/wlans/{ssid}", wireless.UpdateWLAN, "wlan", "ssid"},
	{"DELETE", "/wlans/{ssid}", wireless.DeleteWLAN, "", "ssid"},
	{"PATCH", "/wlans/{ssid}/credentials", wireless.RotateWLAN, "wlan", "ssid"},
	{"PATCH", "/radios/{id}", wireless.UpdateRadio, "radio", "id"},
	{"PATCH", "/regulatory", wireless.UpdateRegulatory, "regulatory", ""},
	{"POST", "/clients/{mac}/disconnect", wireless.DisconnectClient, "client", "mac"},
}

func (r wirelessMutationRoute) supportsSession() bool {
	return r.operation != wireless.UpdateRegulatory && r.operation != wireless.DisconnectClient
}

func parseSessionMutation(method, path string, body json.RawMessage, force bool) (wireless.Mutation, error) {
	if force {
		return wireless.Mutation{}, wireless.Unsupported("wireless session operations do not accept force")
	}
	route, id, err := findWirelessMutationRoute(method, path)
	if err != nil {
		return wireless.Mutation{}, err
	}
	if !route.supportsSession() {
		return wireless.Mutation{}, wireless.Unsupported("this operation requires a standalone apply")
	}
	return route.mutation(id, body)
}

func findWirelessMutationRoute(method, path string) (wirelessMutationRoute, string, error) {
	if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "?#\\") || strings.ContainsFunc(path, unicode.IsSpace) {
		return wirelessMutationRoute{}, "", invalid("expected an absolute wireless resource path")
	}
	raw := strings.Split(path[1:], "/")
	parts := make([]string, len(raw))
	for i, part := range raw {
		decoded, err := url.PathUnescape(part)
		if err != nil || decoded == "" || part == "." || part == ".." ||
			!utf8.ValidString(decoded) || strings.ContainsFunc(decoded, unicode.IsControl) {
			return wirelessMutationRoute{}, "", invalid("invalid wireless resource path segment")
		}
		parts[i] = decoded
	}
	method = strings.ToUpper(method)
	for _, route := range wirelessMutationRoutes {
		id, match := route.match(method, raw, parts)
		if match {
			return route, id, nil
		}
	}
	return wirelessMutationRoute{}, "", invalid("unknown wireless mutation route")
}

func (r wirelessMutationRoute) match(method string, raw, decoded []string) (string, bool) {
	want := strings.Split(r.path[1:], "/")
	if method != r.method || len(raw) != len(want) {
		return "", false
	}
	var id string
	for i, part := range want {
		if part == "{"+r.identifier+"}" {
			id = decoded[i]
		} else if part != raw[i] {
			return "", false
		}
	}
	return id, true
}

func (r wirelessMutationRoute) mutation(id string, body json.RawMessage) (wireless.Mutation, error) {
	if (r.payload != "") != (body != nil) {
		return wireless.Mutation{}, invalid("request body must match the mutation route")
	}
	if body != nil && !validMutationJSON(body) {
		return wireless.Mutation{}, invalid("invalid wireless request body")
	}
	doc := map[string]any{"api_version": 1, "operation": r.operation}
	if r.identifier == "ssid" {
		doc["ssid"] = id
	}
	switch {
	case r.payload == "":
	case r.identifier == "":
		doc[r.payload] = body
	default:
		fields, err := pathIdentifiedBody(body, r.identifier, id)
		if err != nil {
			return wireless.Mutation{}, err
		}
		doc[r.payload] = fields
	}
	encoded, err := json.Marshal(doc)
	if err != nil {
		return wireless.Mutation{}, invalid("invalid wireless request body")
	}
	return decodeMutationBody(encoded)
}

func pathIdentifiedBody(body json.RawMessage, id, value string) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &fields) != nil || len(fields) == 0 || fields[id] != nil {
		return nil, invalid("body must be an object without the identifier supplied by its path")
	}
	fields[id], _ = json.Marshal(value)
	return fields, nil
}
