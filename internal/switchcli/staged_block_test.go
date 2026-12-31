package switchcli

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cavanaug/lancontrol/internal/shellio"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestLegacyStagedBlockRejectsInvalidStructureBeforeConnecting(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.NotFound(w, r)
	}))
	defer server.Close()

	for _, tc := range []struct{ name, block string }{
		{"unknown command", "configure session lab\nunknown command\ncommit"},
		{"invalid navigation", "configure session lab\nexit unexpected\ncommit"},
		{"extra session arguments", "configure session lab extra\nshow version\ncommit"},
		{"standalone diagnostic", "configure session lab\ntest cable interface 7\ncommit"},
		{"standalone boot selection", "configure session lab\nboot system image2:\ncommit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, preview := range []bool{true, false} {
				args := []string{"--host", server.URL}
				if preview {
					args = append(args, "--dry-run")
				}
				before := requests.Load()
				err := runCommand(t.Context(), append(args, tc.block), nil, io.Discard, io.Discard)
				if err == nil || !strings.Contains(err.Error(), "configuration block") || requests.Load() != before {
					t.Errorf("preview=%t: expected structural rejection before connecting, got %v (%d requests)", preview, err, requests.Load()-before)
				}
			}
		})
	}
}

func TestLegacyStagedBlockAcceptsIPv6Snooping(t *testing.T) {
	for _, line := range []string{"ipv6 mld snooping", "no ipv6 mld snooping", "mld snooping"} {
		if _, err := parseSessionBlock([]string{"configure session\n" + line + "\ncommit"}); err != nil {
			t.Errorf("%s: %v", line, err)
		}
	}
}

func TestLegacyStagedBlockPreviewAfterLeavingSubmode(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("LANCONTROL_PASSWORD", "fixture-password")
	fixture := newAPITRENDnet(t)
	server := httptest.NewServer(fixture)
	defer server.Close()

	const block = "Configure Session lab\r\nvlan 42\r\nname Staging fixture\r\nexit\r\nshow session-config diffs\r\nCommit"
	var out bytes.Buffer
	err := runCommand(t.Context(), []string{"--host", server.URL, "--username", "admin", "--dry-run", block}, nil, &out, io.Discard)
	if err != nil || !strings.Contains(out.String(), "+ name Staging fixture") || !strings.Contains(out.String(), "Commit check passed.") || fixture.writeCount() != 0 {
		t.Fatalf("expected a successful preview with zero writes, got %v (%d writes): %s", err, fixture.writeCount(), &out)
	}
}

func TestLegacyStagedBlockRejectsEditOutsideConfiguration(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("LANCONTROL_PASSWORD", "fixture-password")
	fixture := newAPITRENDnet(t)
	server := httptest.NewServer(fixture)
	defer server.Close()

	const block = "configure session lab\nend\nvlan 42\ncommit"
	err := runCommand(t.Context(), []string{"--host", server.URL, "--username", "admin", "--dry-run", block}, nil, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "staged configuration mode") || fixture.writeCount() != 0 {
		t.Fatalf("expected staged-mode rejection with zero writes, got %v (%d writes)", err, fixture.writeCount())
	}
}

func TestPreviewOnlyRejectsImmediateSwitchActions(t *testing.T) {
	// A read-only connection makes these boundary checks independent of
	// an actual device, firmware, or local input file.
	c := console{out: io.Discard, device: &switches.Connection{Session: testReadOnlySwitch{}}}
	ctx := shellio.WithPreviewOnly(t.Context())
	for _, command := range []string{
		"write memory --apply", "reload --apply", "boot system image2:",
		"copy client:fixture.cfg running-config --apply", "install source client:fixture.img reload",
		"export config fixture.cfg",
	} {
		if err := c.execute(ctx, strings.Fields(command)); err == nil || !strings.Contains(err.Error(), "preview-only") {
			t.Errorf("%s: expected preview-only rejection, got %v", command, err)
		}
	}
}
