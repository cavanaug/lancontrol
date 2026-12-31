package apisession

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/cavanaug/lancontrol/internal/changeset"
)

type testChanges struct {
	commits int
	partial bool
}

func (*testChanges) PreviewChangeSet(context.Context, []changeset.Operation[string]) (changeset.Preview, error) {
	return changeset.Preview{Steps: []changeset.Step{{Step: 1, Status: "planned"}}}, nil
}

func (f *testChanges) CommitChangeSet(_ context.Context, _ []changeset.Operation[string], _ *changeset.Preview) (changeset.Result, error) {
	f.commits++
	if f.partial {
		return changeset.Result{Attempted: true, Steps: []changeset.Step{{Step: 1, Status: "uncertain"}}},
			errors.New("fixture write outcome unknown")
	}
	return changeset.Result{Steps: []changeset.Step{{Step: 1, Status: "verified"}}}, nil
}

func testAdapter(service *testChanges) Adapter[string] {
	return Adapter[string]{
		Service: service,
		Parse:   func(_, path string, _ json.RawMessage, _ bool) (string, error) { return path, nil },
		Failure: func(err error) Failure { return Failure{Code: "apply_uncertain", Message: err.Error()} },
	}
}

func TestSessionInvalidatesPreviewAndWaitsForExitAfterFailedWrite(t *testing.T) {
	service := &testChanges{partial: true}
	in := strings.NewReader(`{"op":"stage","method":"post","path":"/vlans"}
{"op":"preview"}
{"op":"unstage","step":1}
{"op":"stage","method":"post","path":"/vlans"}
{"op":"commit","preview_id":1}
{"op":"commit"}
{"op":"commit"}
{"op":"exit"}
`)
	var out bytes.Buffer
	if err := Run(t.Context(), in, &out, testAdapter(service)); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 8 || service.commits != 1 ||
		!strings.Contains(lines[4], `"code":"conflict"`) ||
		!strings.Contains(lines[5], `"status":"uncertain"`) ||
		!strings.Contains(lines[6], `"code":"conflict"`) ||
		!strings.Contains(lines[7], `"exited":true`) {
		t.Fatalf("commits %d: %s", service.commits, &out)
	}
}

func TestSessionTruncatedCommitDoesNotWrite(t *testing.T) {
	service := &testChanges{}
	in := strings.NewReader("{\"op\":\"stage\",\"method\":\"patch\",\"path\":\"/vlans/42\"}\n{\"op\":\"commit\"}")
	var out bytes.Buffer
	if err := Run(t.Context(), in, &out, testAdapter(service)); err != nil || service.commits != 0 ||
		strings.Count(out.String(), "\n") != 1 {
		t.Fatalf("error %v, commits %d", err, service.commits)
	}
}

func TestSessionCancellationDoesNotRequireCloseableInput(t *testing.T) {
	in, writer := io.Pipe()
	defer in.Close()
	defer writer.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, struct{ io.Reader }{in}, io.Discard, testAdapter(&testChanges{}))
	}()
	if _, err := io.WriteString(writer, `{"op":"commit"`); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected cancellation, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("session still waiting on stdin after cancellation")
	}
}

func TestSessionRejectsLossyUnicodePath(t *testing.T) {
	var out bytes.Buffer
	in := strings.NewReader(`{"op":"stage","method":"patch","path":"/wlans/\ud800"}
{"op":"commit"}
`)
	service := &testChanges{}
	if err := Run(t.Context(), in, &out, testAdapter(service)); err != nil || service.commits != 0 ||
		!strings.Contains(out.String(), `"code":"invalid_request"`) {
		t.Fatalf("error %v, commits %d, responses %s", err, service.commits, &out)
	}
}

func TestSessionCancellationUnblocksPipe(t *testing.T) {
	in, writer := io.Pipe()
	defer in.Close()
	defer writer.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Run(ctx, in, io.Discard, testAdapter(&testChanges{})) }()
	if _, err := io.WriteString(writer, `{"op":"exit"`); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected cancellation, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("session still waiting on stdin after cancellation")
	}
}
