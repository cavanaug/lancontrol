package wificli

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

type sessionAP struct {
	fakeAP
	operations []changeset.Operation[wireless.Mutation]
	broken     bool
	closed     bool
}

func (a *sessionAP) Close() { a.closed = true }

func (a *sessionAP) PreviewChangeSet(context.Context, []changeset.Operation[wireless.Mutation]) (changeset.Preview, error) {
	if a.broken {
		return changeset.Preview{}, wireless.OperationFailed("fixture shell closed")
	}
	return changeset.Preview{}, nil
}

func (a *sessionAP) CommitChangeSet(_ context.Context, ops []changeset.Operation[wireless.Mutation], _ *changeset.Preview) (changeset.Result, error) {
	a.operations = append(a.operations, ops...)
	return changeset.Result{Steps: []changeset.Step{{Step: ops[0].Step, Status: "verified"}}}, nil
}

func TestAPISessionReconnectsOnNextRequestAfterReadFailure(t *testing.T) {
	first, second := &sessionAP{broken: true}, &sessionAP{}
	calls := 0
	cli := CLI{Connect: func(context.Context, Target) (wireless.Backend, error) {
		calls++
		if calls == 1 {
			return first, nil
		}
		if !first.closed {
			t.Fatal("unavailable backend was retained")
		}
		return second, nil
	}}
	in := strings.NewReader(`{"op":"stage","method":"delete","path":"/wlans/%2E"}
{"op":"preview"}
{"op":"commit"}
{"op":"exit"}
`)
	var out, stderr bytes.Buffer
	code := cli.Run(t.Context(), []string{"api", "session", "--host", "ap.example"}, in, &out, &stderr)
	if code != 0 || calls != 2 || len(second.operations) != 1 || second.operations[0].Mutation.SSID != "." ||
		!strings.Contains(out.String(), `"code":"operation_failed"`) {
		t.Fatalf("exit %d, connections %d, responses %s", code, calls, &out)
	}
}

func TestAPISessionWirelessUsesTypedPathAndRedacts(t *testing.T) {
	ap := &sessionAP{}
	cli := CLI{Connect: func(context.Context, Target) (wireless.Backend, error) { return ap, nil }}
	const secret = "fixture-private-passphrase"
	in := strings.NewReader(`{"op":"stage","method":"patch","path":"/wlans/guest%2Flab/credentials","body":{"security":"wpa2-personal","bands":["5ghz"],"vlan":10,"credentials":[{"passphrase":"` + secret + `"}]}}
{"op":"commit"}
{"op":"exit"}
`)
	var out, stderr bytes.Buffer
	if exit := cli.Run(t.Context(), []string{"api", "session", "--host", "ap.example"}, in, &out, &stderr); exit != 0 {
		t.Fatalf("exit %d: %s %s", exit, &out, &stderr)
	}
	if len(ap.operations) != 1 || ap.operations[0].Mutation.SSID != "guest/lab" ||
		ap.operations[0].Mutation.Operation != wireless.RotateWLAN {
		t.Fatal("session did not send the typed credential rotation")
	}
	if strings.Contains(out.String()+stderr.String(), secret) ||
		!strings.Contains(out.String(), `"status":"verified"`) || !strings.Contains(out.String(), `"exited":true`) {
		t.Fatalf("unexpected responses: %s %s", &out, &stderr)
	}
}

func TestVerifiedOnlyReachesWirelessConnector(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		in   string
		want bool
	}{
		{"default", []string{"command", "--host", "ap.example", "show", "device"}, "", false},
		{"command", []string{"command", "--verified-only", "--host", "ap.example", "show", "device"}, "", true},
		{"shell", []string{"--verified-only", "connect", "ap.example"}, "exit\n", true},
		{"API request", []string{"api", "get", "/device", "--host", "ap.example", "--verified-only"}, "", true},
		{"API session", []string{"api", "session", "--host", "ap.example", "--verified-only"},
			"{\"op\":\"stage\",\"method\":\"delete\",\"path\":\"/wlans/guest\"}\n{\"op\":\"preview\"}\n{\"op\":\"exit\"}\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			cli := CLI{Connect: func(_ context.Context, target Target) (wireless.Backend, error) {
				calls++
				if target.VerifiedOnly != tc.want {
					t.Errorf("VerifiedOnly = %t, want %t", target.VerifiedOnly, tc.want)
				}
				return &sessionAP{}, nil
			}}
			var out, stderr bytes.Buffer
			exit := cli.Run(t.Context(), tc.args, strings.NewReader(tc.in), &out, &stderr)
			if exit != 0 || calls != 1 {
				t.Fatalf("exit %d, connections %d: %s %s", exit, calls, &out, &stderr)
			}
		})
	}
}
