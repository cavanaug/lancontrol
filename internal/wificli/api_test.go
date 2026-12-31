package wificli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/cavanaug/lancontrol/internal/wireless"
)

func TestRejectsInputBeforeConnecting(t *testing.T) {
	const secret = "fixture-secret-never-echo"
	for _, test := range []struct {
		name string
		args []string
		body string
	}{
		{"second host", []string{"api", "--host", "first", "--host", "second", "--apply"}, "{}"},
		{"host and replay", []string{"api", "device", "--host", "ap", "--replay", "fixture"}, ""},
		{"replay with SSH user", []string{"api", "wlans", "--replay", "fixture", "--username", "admin"}, ""},
		{"wrong api version", []string{"api", "--host", "ap", "--dry-run"}, `{"api_version":2,"operation":"wlan.create"}`},
		{"second host in body", []string{"api", "--host", "ap", "--dry-run"}, `{"api_version":1,"host":"second"}`},
		{"duplicate field", []string{"api", "--host", "ap", "--apply"}, `{"api_version":2,"api_version":1,"operation":"wlan.delete","ssid":"Lab"}`},
		{"folded field alias", []string{"api", "--host", "ap", "--apply"}, `{"api_version":1,"operation":"wlan.delete","ssid":"Lab","ſsid":"Other"}`},
		{"unpaired high surrogate", []string{"api", "--host", "ap", "--apply"}, `{"api_version":1,"operation":"wlan.delete","ssid":"\ud800"}`},
		{"unpaired low surrogate", []string{"api", "--host", "ap", "--apply"}, `{"api_version":1,"operation":"wlan.delete","ssid":"\udc00"}`},
		{"null credentials", []string{"api", "--host", "ap", "--apply"}, `{"api_version":1,"operation":"wlan.update","ssid":"Lab","wlan":{"ssid":"Lab","security":"wpa2-personal","bands":["5ghz"],"vlan":2,"credentials":null}}`},
		{"extra document", []string{"api", "--host", "ap", "--dry-run"}, "{} {}"},
		{"no explicit mode", []string{"api", "--host", "ap"}, "{}"},
		{"invalid ppsk", []string{"api", "--host", "ap", "--apply"}, `{"api_version":1,"operation":"wlan.create","wlan":{"ssid":"Lab","security":"wpa3-personal","bands":["5ghz"],"vlan":2,"credentials":[{"passphrase":"` + secret + `"},{"passphrase":"fixture-second"}]}}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			run := CLI{Connect: func(context.Context, Target) (wireless.Backend, error) {
				t.Fatal("invalid request reached a connector")
				return nil, nil
			}}
			if code := run.Run(t.Context(), test.args, strings.NewReader(test.body), &stdout, &stderr); code != 1 {
				t.Fatalf("exit %d, stdout %q", code, stdout.String())
			}
			var reply struct {
				Version int `json:"api_version"`
				Error   struct{ Code string }
			}
			if err := json.Unmarshal(stdout.Bytes(), &reply); err != nil || reply.Version != 1 || reply.Error.Code != "invalid_request" || strings.Contains(stdout.String()+stderr.String(), secret) {
				t.Fatalf("invalid error envelope: %q, stderr %q", stdout.String(), stderr.String())
			}
		})
	}
}

func TestReplaySelectsOnlyLocalTarget(t *testing.T) {
	var output bytes.Buffer
	cli := CLI{Connect: func(_ context.Context, target Target) (wireless.Backend, error) {
		if target.Replay != "fixture" || target.Host != "" || target.Username != "" {
			t.Fatalf("replay selected incorrect target: %+v", target)
		}
		return &fakeAP{}, nil
	}}
	if exit := cli.Run(t.Context(), []string{"api", "device", "--replay", "fixture"}, strings.NewReader(""), &output, io.Discard); exit != 0 {
		t.Fatalf("exit %d, output %s", exit, &output)
	}
}

func TestAPICapabilityGapAndOperationalFailureHaveSeparateCodes(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		err        error
	}{
		{"missing reader", "unavailable", nil},
		{"failed read", "operation_failed", wireless.OperationFailed("could not read device state")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cli := CLI{Connect: func(context.Context, Target) (wireless.Backend, error) { return &fakeAP{}, tc.err }}
			var out bytes.Buffer
			status := cli.Run(t.Context(), []string{"api", "get", "/neighbors", "--host", "ap"}, nil, &out, io.Discard)
			var reply envelope
			if err := json.Unmarshal(out.Bytes(), &reply); err != nil || status != 1 || reply.Error == nil || reply.Error.Code != tc.want {
				t.Fatalf("exit %d, reply %s; want %s", status, &out, tc.want)
			}
		})
	}
}

func TestMutationStdinHonorsCancellation(t *testing.T) {
	in, writer := io.Pipe()
	defer in.Close()
	defer writer.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan int, 1)
	var output bytes.Buffer
	go func() {
		result <- (CLI{}).Run(ctx, []string{"api", "--host", "ap", "--apply"}, in, &output, io.Discard)
	}()
	// The read has started, but the producer never closes stdin.
	if _, err := io.WriteString(writer, `{"api_version":1`); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case code := <-result:
		if code != 1 || !strings.Contains(output.String(), `"code":"operation_failed"`) {
			t.Fatalf("exit %d, output %s", code, &output)
		}
	case <-time.After(time.Second):
		t.Fatal("API waited for stdin after cancellation")
	}
}

func TestMutationPreservesUnicodeSSID(t *testing.T) {
	for _, tt := range []struct{ encoded, want string }{
		{`\ud83d\udcf6`, "📶"},
		{`\ufffd`, "�"},
		{`\\ud800`, `\ud800`},
	} {
		body := `{"api_version":1,"operation":"wlan.delete","ssid":"` + tt.encoded + `"}`
		mutation, err := decodeMutationBody([]byte(body))
		if err != nil || mutation.SSID != tt.want {
			t.Fatalf("SSID %q, error %v; want %q", mutation.SSID, err, tt.want)
		}
	}
}

type fakeAP struct {
	writes int
}

func (*fakeAP) Close() {}
func (*fakeAP) Device(context.Context) (wireless.Device, error) {
	return wireless.Device{Model: "fixture"}, nil
}
func (*fakeAP) Capabilities(context.Context) (wireless.Capabilities, error) {
	return wireless.Capabilities{WLANWrite: true, Bands: []wireless.Band{wireless.Band5GHz}}, nil
}
func (f *fakeAP) Mutate(_ context.Context, m wireless.Mutation, apply bool) (wireless.Change, error) {
	if apply {
		f.writes++
	}
	return wireless.Change{Changed: true, Applied: apply, Resource: m.WLAN.SSID}, nil
}

func TestPreviewAndApplyAreExplicit(t *testing.T) {
	backend := &fakeAP{}
	cli := CLI{Connect: func(context.Context, Target) (wireless.Backend, error) { return backend, nil }}
	const body = `{"api_version":1,"operation":"wlan.create","wlan":{"ssid":"Fixture","security":"wpa2-personal","bands":["5ghz"],"vlan":2,"credentials":[{"passphrase":"keep-this-secret"}]}}`
	for _, mode := range []string{"--dry-run", "--apply"} {
		var out bytes.Buffer
		if exit := cli.Run(t.Context(), []string{"api", "--host", "ap", mode}, strings.NewReader(body), &out, &out); exit != 0 {
			t.Fatalf("%s: exit %d, output %q", mode, exit, out.String())
		}
		var response struct{ Data wireless.Change }
		if err := json.Unmarshal(out.Bytes(), &response); err != nil || !response.Data.Changed ||
			response.Data.Applied != (mode == "--apply") || strings.Contains(out.String(), "keep-this-secret") {
			t.Fatalf("%s: unexpected reply %q", mode, out.String())
		}
		if mode == "--dry-run" && backend.writes != 0 {
			t.Fatal("preview applied a change")
		}
	}
	if backend.writes != 1 {
		t.Fatalf("writes = %d, want 1", backend.writes)
	}
}

func TestResourceFirstPreviewChecksMethodAndResource(t *testing.T) {
	backend := &fakeAP{}
	connections := 0
	cli := CLI{Connect: func(context.Context, Target) (wireless.Backend, error) {
		connections++
		return backend, nil
	}}
	const body = `{"api_version":1,"operation":"wlan.create","wlan":{"ssid":"Fixture","security":"wpa2-personal","bands":["5ghz"],"vlan":2,"credentials":[{"passphrase":"keep-this-secret"}]}}`
	for _, tc := range []struct {
		resource, method, mode string
		exit                   int
	}{
		{"wlans", "POST", "--dry-run", 0},
		{"radios", "POST", "--apply", 1},
		{"wlans", "PATCH", "--apply", 1},
		{"wlans", "POST", "", 1},
	} {
		args := []string{"api", tc.resource, "--host", "ap", "-X", tc.method, "--input", "-"}
		if tc.mode != "" {
			args = append(args, tc.mode)
		}
		var out bytes.Buffer
		if exit := cli.Run(t.Context(), args, strings.NewReader(body), &out, io.Discard); exit != tc.exit {
			t.Fatalf("%v exit %d, want %d: %s", args, exit, tc.exit, &out)
		}
	}
	if connections != 1 || backend.writes != 0 {
		t.Fatalf("connections = %d, writes = %d; want one preview and no writes", connections, backend.writes)
	}
}

type uncertainAP struct{ fakeAP }

func (*uncertainAP) Mutate(context.Context, wireless.Mutation, bool) (wireless.Change, error) {
	return wireless.Change{Resource: "Fixture", Changed: true, SavedConfigurationVerified: true, Verification: "uncertain"},
		&wireless.Failure{Code: "apply_uncertain", Message: "could not verify the WLAN"}
}

func TestUncertainApplyReportsSanitizedProgress(t *testing.T) {
	cli := CLI{Connect: func(context.Context, Target) (wireless.Backend, error) { return &uncertainAP{}, nil }}
	var out bytes.Buffer
	const body = `{"api_version":1,"operation":"wlan.delete","ssid":"Fixture"}`
	if exit := cli.Run(t.Context(), []string{"api", "--host", "ap", "--apply"}, strings.NewReader(body), &out, &out); exit != 1 {
		t.Fatalf("exit %d: %s", exit, out.String())
	}
	var response struct{ Error wireless.Failure }
	if err := json.Unmarshal(out.Bytes(), &response); err != nil || response.Error.Code != "apply_uncertain" ||
		response.Error.Change == nil || response.Error.Change.Resource != "Fixture" || !response.Error.Change.SavedConfigurationVerified {
		t.Fatalf("unexpected response: %s", out.String())
	}
}
