// Package apisession runs the shared, device-independent JSON Lines session.
package apisession

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"unicode/utf8"

	"github.com/cavanaug/lancontrol/internal/changeset"
)

const (
	maxLine  = 128 << 10
	maxBody  = 64 << 10
	maxSteps = 100
	maxDraft = 1 << 20
)

type Failure struct {
	Code    string           `json:"code"`
	Message string           `json:"message"`
	Outcome string           `json:"outcome,omitempty"`
	Reason  string           `json:"reason,omitempty"`
	Steps   []changeset.Step `json:"steps,omitempty"`
}

type response struct {
	Version int      `json:"api_version"`
	Data    any      `json:"data,omitempty"`
	Error   *Failure `json:"error,omitempty"`
}

type Adapter[T any] struct {
	Parse   func(method, path string, body json.RawMessage, force bool) (T, error)
	Service changeset.Service[T]
	Failure func(error) Failure
}

type request struct {
	op, method, path string
	body             json.RawMessage
	step, previewID  int
	force            bool
	size             int
}

type draft[T any] struct {
	adapter          Adapter[T]
	ops              []changeset.Operation[T]
	sizes            []int
	bytes            int
	lastStep, lastID int
	preview          *changeset.Preview
	blocked          bool
}

func Run[T any](ctx context.Context, in io.Reader, out io.Writer, adapter Adapter[T]) error {
	if input, ok := in.(io.ReadCloser); ok {
		// The session owns its input pipe, so cancellation can interrupt a
		// blocked read without relying on the producer to send another line.
		stop := context.AfterFunc(ctx, func() { _ = input.Close() })
		defer stop()
	}
	d := draft[T]{adapter: adapter}
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 4096), maxLine+1)
	scanner.Split(completeLine)
	encoder := json.NewEncoder(out)
	for scanRequest(ctx, scanner) {
		req, failure := decodeRequest(scanner.Bytes())
		var data any
		if failure == nil {
			data, failure = d.handle(ctx, req)
		}
		if err := encoder.Encode(response{Version: 1, Data: data, Error: failure}); err != nil {
			return err
		}
		if req.op == "exit" && failure == nil {
			return nil
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if scanner.Err() != nil {
		failure := invalid("could not read a complete request line within 128 KiB")
		if err := encoder.Encode(response{Version: 1, Error: failure}); err != nil {
			return err
		}
		return errors.New(failure.Message)
	}
	return nil
}

// Do not treat EOF as a newline: a truncated pipe must not dispatch a commit.
func completeLine(data []byte, eof bool) (int, []byte, error) {
	if end := bytes.IndexByte(data, '\n'); end >= 0 {
		return end + 1, data[:end], nil
	}
	if eof && len(data) != 0 {
		return len(data), nil, nil
	}
	return 0, nil, nil
}

func scanRequest(ctx context.Context, scanner *bufio.Scanner) bool {
	if ctx.Done() == nil {
		return scanner.Scan()
	}
	done := make(chan bool, 1)
	go func() { done <- scanner.Scan() }()
	select {
	case <-ctx.Done():
		return false
	case scanned := <-done:
		return scanned && ctx.Err() == nil
	}
}

func decodeRequest(line []byte) (request, *Failure) {
	if !utf8.Valid(line) || !ValidUnicodeEscapes(line) {
		return request{}, invalid("request must be a UTF-8 JSON object")
	}
	decoder := json.NewDecoder(bytes.NewReader(line))
	if start, err := decoder.Token(); err != nil || start != json.Delim('{') {
		return request{}, invalid("request must be a JSON object")
	}
	fields := make(map[string]json.RawMessage)
	for decoder.More() {
		key, err := decoder.Token()
		name, ok := key.(string)
		if err != nil || !ok || fields[name] != nil {
			return request{}, invalid("invalid or duplicate request field")
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil || bytes.Equal(value, []byte("null")) {
			return request{}, invalid("request fields must be valid non-null JSON")
		}
		fields[name] = value
	}
	if end, err := decoder.Token(); err != nil || end != json.Delim('}') {
		return request{}, invalid("incomplete request object")
	}
	if _, err := decoder.Token(); err != io.EOF {
		return request{}, invalid("expected one request object per line")
	}
	req := request{size: len(line)}
	if json.Unmarshal(fields["op"], &req.op) != nil {
		return request{}, invalid("request requires an op")
	}
	var allowed []string
	switch req.op {
	case "stage":
		allowed = []string{"method", "path", "body", "force"}
		req.body = fields["body"]
		if json.Unmarshal(fields["method"], &req.method) != nil || json.Unmarshal(fields["path"], &req.path) != nil ||
			req.method == "" || req.path == "" || len(req.body) > maxBody {
			return request{}, invalid("stage requires a method, path and any body within 64 KiB")
		}
		if fields["force"] != nil && json.Unmarshal(fields["force"], &req.force) != nil {
			return request{}, invalid("force must be a boolean")
		}
	case "unstage":
		allowed = []string{"step"}
		if json.Unmarshal(fields["step"], &req.step) != nil || req.step < 1 {
			return request{}, invalid("unstage requires a positive step number")
		}
	case "commit":
		allowed = []string{"preview_id"}
		if fields["preview_id"] != nil && (json.Unmarshal(fields["preview_id"], &req.previewID) != nil || req.previewID < 1) {
			return request{}, invalid("preview_id must be a positive integer")
		}
	case "preview", "exit":
	default:
		return request{}, invalid("unknown session operation")
	}
	for name := range fields {
		if name != "op" && !slices.Contains(allowed, name) {
			return request{}, invalid("unknown field for session operation")
		}
	}
	return req, nil
}

func (d *draft[T]) handle(ctx context.Context, req request) (any, *Failure) {
	if req.op == "exit" {
		return map[string]bool{"exited": true}, nil
	}
	if d.blocked {
		return nil, &Failure{Code: "conflict", Message: "commit stopped after a write attempt; exit and reread the device"}
	}
	switch req.op {
	case "stage":
		if len(d.ops) >= maxSteps || d.bytes+req.size > maxDraft {
			return nil, invalid("draft exceeds its step or size limit")
		}
		mutation, err := d.adapter.Parse(req.method, req.path, req.body, req.force)
		if err != nil {
			failure := d.adapter.Failure(err)
			return nil, &failure
		}
		d.lastStep++
		d.ops = append(d.ops, changeset.Operation[T]{Step: d.lastStep, Mutation: mutation, Force: req.force})
		d.sizes = append(d.sizes, req.size)
		d.bytes += req.size
		d.preview = nil
		return map[string]int{"step": d.lastStep}, nil
	case "unstage":
		index := slices.IndexFunc(d.ops, func(op changeset.Operation[T]) bool { return op.Step == req.step })
		if index == -1 {
			return nil, &Failure{Code: "not_found", Message: "no such staged step"}
		}
		d.bytes -= d.sizes[index]
		d.ops = slices.Delete(d.ops, index, index+1)
		d.sizes = slices.Delete(d.sizes, index, index+1)
		d.preview = nil
		return map[string]int{"step": req.step}, nil
	case "preview":
		d.preview = nil
		preview, err := d.adapter.Service.PreviewChangeSet(ctx, d.ops)
		if err != nil {
			failure := d.adapter.Failure(err)
			return nil, &failure
		}
		d.preview = &preview
		d.lastID++
		return struct {
			ID int `json:"preview_id"`
			changeset.Preview
		}{d.lastID, preview}, nil
	default: // commit
		return d.commit(ctx, req.previewID)
	}
}

func (d *draft[T]) commit(ctx context.Context, id int) (any, *Failure) {
	var expected *changeset.Preview
	if id != 0 {
		if d.preview == nil || id != d.lastID {
			return nil, &Failure{Code: "conflict", Message: "preview is unknown or invalidated", Steps: notAttempted(d.ops)}
		}
		expected = d.preview
	}
	if len(d.ops) == 0 {
		d.preview = nil
		return changeset.Result{Steps: []changeset.Step{}}, nil
	}
	result, err := d.adapter.Service.CommitChangeSet(ctx, d.ops, expected)
	if err != nil {
		d.blocked = result.Attempted
		failure := d.adapter.Failure(err)
		failure.Steps = result.Steps
		if failure.Code == "apply_uncertain" && failure.Outcome == "" {
			failure.Outcome = "unknown"
		}
		if len(failure.Steps) == 0 && !result.Attempted {
			failure.Steps = notAttempted(d.ops)
		}
		return nil, &failure
	}
	d.ops, d.sizes, d.preview, d.bytes = nil, nil, nil, 0
	return result, nil
}

func notAttempted[T any](ops []changeset.Operation[T]) []changeset.Step {
	steps := make([]changeset.Step, len(ops))
	for i, op := range ops {
		steps[i] = changeset.Step{Step: op.Step, Status: "not_attempted"}
	}
	return steps
}

func invalid(message string) *Failure {
	return &Failure{Code: "invalid_request", Message: message}
}
