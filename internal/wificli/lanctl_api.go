package wificli

import (
	"bytes"
	"context"
	"io"
	"strings"

	"github.com/cavanaug/lancontrol/internal/firmware"
)

// LANAPIRoute identifies canonical wireless routes without interpreting a
// target. In particular, scan is a POST even though it uses the read dispatcher.
func LANAPIRoute(method, path string) (hasPath, hasMethod bool) {
	operation := strings.TrimPrefix(path, "/")
	if validRead(operation) {
		if operation == "scan" {
			hasMethod = strings.EqualFold(method, "POST")
		} else {
			hasMethod = strings.EqualFold(method, "GET")
		}
		hasPath = true
	}
	parts := strings.Split(operation, "/")
	for _, route := range wirelessMutationRoutes {
		if _, match := route.match(route.method, parts, parts); match {
			hasPath = true
			hasMethod = hasMethod || strings.EqualFold(method, route.method)
		}
	}
	return hasPath, hasMethod
}

// LANAPI serves the existing wireless API in-process. Only lanctl-validated
// canonical requests and schema-selected sessions reach this adapter.
func (c CLI) LANAPI(ctx context.Context, args []string, in io.Reader, out, stderr io.Writer) int {
	ctx = firmware.WithWarningOutput(ctx, stderr)
	if len(args) > 0 && args[0] == "session" {
		return c.runAPISession(ctx, args[1:], in, out)
	}
	return c.runAPIOneShot(ctx, args, in, out)
}

// LANOpenAPI returns the generated wireless contract before lanctl adjusts
// the process invocation metadata.
func LANOpenAPI() ([]byte, error) {
	var out bytes.Buffer
	if err := writeOpenAPI(&out); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
