package switchcli

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/shellio"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestCableTestStandaloneArguments(t *testing.T) {
	for _, flags := range [][]string{nil, {"--dry-run"}, {"--apply", "--force"}, {"--apply", "--data", "{}"}} {
		var out bytes.Buffer
		args := append([]string{"post", "/interfaces/7/cable-test", "--host", "http://127.0.0.1:1"}, flags...)
		err := runAPI(t.Context(), args, strings.NewReader(""), &out)
		var got apiEnvelope
		if err == nil || json.Unmarshal(out.Bytes(), &got) != nil || got.Error == nil || got.Error.Code != "invalid_request" {
			t.Errorf("flags %v: got %v, %s; want invalid_request before connecting", flags, err, &out)
		}
	}
	if err := runCommand(t.Context(), []string{"--host", "http://127.0.0.1:1", "test", "cable", "interface", "7"}, nil, &bytes.Buffer{}, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "requires --apply") {
		t.Fatalf("one-shot test without --apply: %v", err)
	}
}

func TestCableTestOpenAPIDescribesBodylessAction(t *testing.T) {
	document := testAPIOpenAPI(t, apiOperations()...)
	path := testAPIMap(document, "paths", "/interfaces/{id}/cable-test")
	post := testAPIMap(path, "post")
	if post["operationId"] != "testInterfaceCable" || post["requestBody"] != nil || path["get"] != nil {
		t.Fatalf("unexpected cable test route: %+v", path)
	}
	required, ok := post["x-lanctl-required-arguments"].([]any)
	if !ok || len(required) != 1 || required[0] != "--apply" {
		t.Fatalf("unexpected cable test requirements: %v", required)
	}
}

type cableTestFixture struct {
	ports []string
}

func (f *cableTestFixture) CableTest(_ context.Context, port string) (switches.CableTestResult, error) {
	f.ports = append(f.ports, port)
	return switches.CableTestResult{Port: port, Status: "normal"}, nil
}

func TestConsoleEOSCableTestRequiresApplyInExecMode(t *testing.T) {
	var out bytes.Buffer
	service := &cableTestFixture{}
	c := console{out: &out, device: &switches.Connection{
		Session: testReadOnlySwitch{}, Services: switches.Services{CableTest: service},
	}}
	const command = "test l1 cable base-t interfaces Ethernet 7"
	if err := c.execute(t.Context(), strings.Fields(command)); err == nil || !strings.Contains(err.Error(), "requires --apply") {
		t.Fatalf("missing confirmation: %v", err)
	}
	c.configuring = true
	if err := c.execute(t.Context(), strings.Fields(command+" --apply")); err == nil || !strings.Contains(err.Error(), "configuration") {
		t.Fatalf("in configuration mode: %v", err)
	}
	if len(service.ports) != 0 {
		t.Fatalf("rejected commands dispatched cable tests: %v", service.ports)
	}
	c.configuring = false
	if err := c.execute(t.Context(), strings.Fields(command+" --apply")); err != nil {
		t.Fatal(err)
	}
	if strings.Join(service.ports, ",") != "7" || !strings.Contains(out.String(), "Cable test on 7") {
		t.Fatalf("test calls %v, output %q", service.ports, out.String())
	}
}

func TestPreviewOnlyRejectsCableTestBeforeServiceLookup(t *testing.T) {
	// No cable service is bound: this checks the console guard without
	// issuing a diagnostic or relying on the device to reject it.
	c := console{device: &switches.Connection{Session: testReadOnlySwitch{}}}
	if err := c.executeCableTest(shellio.WithPreviewOnly(t.Context()), "7"); err == nil || !strings.Contains(err.Error(), "preview-only") {
		t.Fatalf("expected preview-only rejection, got %v", err)
	}
}
