//go:build !windows

package netgear

import (
	"context"
	"testing"
)

func checkCLIModes(t *testing.T, ctx context.Context, session *nativeCLI) {
	t.Helper()
	for _, mode := range []string{"configuration", "privileged_exec"} {
		if res, err := session.EnterMode(ctx, mode); err != nil || res.Failed() {
			t.Fatalf("could not enter %s through the platform definition: %v", mode, err)
		}
	}
}
