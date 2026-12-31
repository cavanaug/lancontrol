package switchcli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/cavanaug/lancontrol/internal/firmware"
	"github.com/cavanaug/lancontrol/internal/switchclient"
	"github.com/cavanaug/lancontrol/internal/switches"
)

type lanAPIResolverKey struct{}

// LANAPIConnectionResolver supplies a qualified connection and its owner
// before standalone switch discovery. Nil results mean no match.
type LANAPIConnectionResolver func(context.Context, switchclient.Config) (*switches.Connection, func(), error)

func LANAPIWithConnectionResolver(ctx context.Context, args []string, in io.Reader, out, stderr io.Writer, resolver LANAPIConnectionResolver) int {
	return LANAPI(context.WithValue(ctx, lanAPIResolverKey{}, resolver), args, in, out, stderr)
}

func resolveLANAPIConnection(ctx context.Context, config switchclient.Config) (*switches.Connection, func(), error) {
	if resolver, ok := ctx.Value(lanAPIResolverKey{}).(LANAPIConnectionResolver); ok {
		return resolver(ctx, config)
	}
	return nil, nil, nil
}

// LANAPIRoute reports which method and path are registered, not which
// operations a particular connected device supports. ID validation stays
// with the request parser.
func LANAPIRoute(method, path string) (hasPath, hasMethod bool) {
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	best := -1
	for _, route := range apiRoutes {
		_, specificity := matchAPIPath(route.Path, parts, parts)
		if specificity < 0 || specificity < best {
			continue
		}
		if specificity > best {
			best, hasMethod = specificity, false
		}
		hasMethod = hasMethod || strings.EqualFold(method, route.Method)
	}
	return best >= 0, hasMethod
}

// LANAPI serves the existing switching API in-process, preserving its
// response envelopes, exit status and target-specific checks.
func LANAPI(ctx context.Context, args []string, in io.Reader, out, stderr io.Writer) int {
	ctx = firmware.WithWarningOutput(ctx, stderr)
	if err := runAPI(ctx, args, in, out); err != nil {
		if !errors.Is(err, errAPIReported) {
			fmt.Fprintln(stderr, "lanctl:", err)
		}
		return 1
	}
	return 0
}

// LANOpenAPI returns the generated switching contract; lanctl supplies its
// own process invocation metadata without changing operation schemas.
func LANOpenAPI() ([]byte, error) {
	return apiOpenAPI(apiOperations())
}
