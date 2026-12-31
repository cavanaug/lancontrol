package switchcli

import (
	"context"
	"encoding/json"
	"errors"
	"io"

	"github.com/cavanaug/lancontrol/internal/apisession"
	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/switchclient"
	"github.com/cavanaug/lancontrol/internal/switches"
)

type apiSessionTarget struct {
	config switchclient.Config
	client *switchclient.Client
}

func (t *apiSessionTarget) connect(ctx context.Context) (*switchclient.Client, error) {
	if t.client != nil {
		return t.client, nil
	}
	if connection, closeOwner, err := resolveLANAPIConnection(ctx, t.config); err != nil {
		return nil, err
	} else if connection != nil {
		closeOwner()
		return nil, switchclient.ErrUnsupported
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
	preview, err := client.PreviewChangeSet(ctx, ops)
	return preview, sessionCapabilityError(client, ops, err)
}

func (t *apiSessionTarget) CommitChangeSet(ctx context.Context, ops []changeset.Operation[switchclient.Mutation], expected *changeset.Preview) (changeset.Result, error) {
	client, err := t.connect(ctx)
	if err != nil {
		return changeset.Result{}, err
	}
	result, err := client.CommitChangeSet(ctx, ops, expected)
	if !result.Attempted {
		err = sessionCapabilityError(client, ops, err)
	}
	return result, err
}

func sessionCapabilityError(client *switchclient.Client, ops []changeset.Operation[switchclient.Mutation], err error) error {
	if !errors.Is(err, switches.ErrUnsupported) || errors.Is(err, switches.ErrApplyUncertain) {
		return err
	}
	if client.FirmwareLacks(switches.FirmwareSyslog) {
		for _, op := range ops {
			if op.Mutation.Resource == "syslog" {
				return &apiFailure{Code: "fw_unsupported", Message: "The exact stock firmware was confirmed not to support remote syslog."}
			}
		}
	}
	return err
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
			return apisession.Failure{Code: report.Code, Message: report.Message, Outcome: report.Outcome, Reason: report.Reason}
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
	case "vlan", "interface", "syslog", "access_vlan":
		return !route.PreviewOnly
	default:
		return false
	}
}
