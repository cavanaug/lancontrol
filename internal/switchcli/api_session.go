package switchcli

import (
	"context"
	"encoding/json"
	"io"

	"github.com/cavanaug/switchctl/internal/apisession"
	"github.com/cavanaug/switchctl/internal/changeset"
	"github.com/cavanaug/switchctl/internal/switchclient"
)

type apiSessionTarget struct {
	config switchclient.Config
	client *switchclient.Client
}

func (t *apiSessionTarget) connect(ctx context.Context) (*switchclient.Client, error) {
	if t.client != nil {
		return t.client, nil
	}
	config, err := apiCredentials(ctx, t.config)
	if err != nil {
		return nil, err
	}
	client, err := switchclient.Connect(ctx, config)
	if err == nil {
		t.client = client
	}
	return client, err
}

func (t *apiSessionTarget) PreviewChangeSet(ctx context.Context, ops []changeset.Operation[switchclient.Mutation]) (changeset.Preview, error) {
	client, err := t.connect(ctx)
	if err != nil {
		return changeset.Preview{}, err
	}
	return client.PreviewChangeSet(ctx, ops)
}

func (t *apiSessionTarget) CommitChangeSet(ctx context.Context, ops []changeset.Operation[switchclient.Mutation], expected *changeset.Preview) (changeset.Result, error) {
	client, err := t.connect(ctx)
	if err != nil {
		return changeset.Result{}, err
	}
	return client.CommitChangeSet(ctx, ops, expected)
}

func runAPISession(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	options, err := parseAPIFlags(apiRoute{}, args)
	if err != nil {
		return writeAPIResponse(out, nil, err)
	}
	target := apiSessionTarget{config: options.config}
	defer func() {
		if target.client != nil {
			target.client.Close()
		}
	}()
	return apisession.Run(ctx, in, out, apisession.Adapter[switchclient.Mutation]{
		Parse:   parseSessionMutation,
		Service: &target,
		Failure: func(err error) apisession.Failure {
			report := reportAPIError(err)
			return apisession.Failure{Code: report.Code, Message: report.Message, Outcome: report.Outcome}
		},
	})
}

func parseSessionMutation(method, path string, body json.RawMessage, force bool) (switchclient.Mutation, error) {
	route, id, err := findAPIRoute(method, path)
	if err != nil {
		return switchclient.Mutation{}, err
	}
	if !canStageSessionRoute(route.apiOperation) {
		return switchclient.Mutation{}, switchclient.ErrUnsupported
	}
	if route.BodyRequired != (body != nil) {
		return switchclient.Mutation{}, invalidAPI("body must match the staged operation")
	}
	if force && route.WriteResource != "vlan" && route.WriteResource != "interface" {
		return switchclient.Mutation{}, invalidAPI("force requires a VLAN or interface mutation")
	}
	return readAPIMutation(route, id, apiOptions{data: string(body)}, nil)
}

func canStageSessionRoute(route apiOperation) bool {
	switch route.WriteResource {
	case "vlan", "interface", "syslog":
		return !route.PreviewOnly
	default:
		return false
	}
}
