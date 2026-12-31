package engine

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestOpenWithEnterpriseRejectsInvalidNumbers(t *testing.T) {
	dir := t.TempDir()
	for _, enterprise := range []uint32{0, 0x80000000, 0xffffffff} {
		lease, err := OpenWithEnterprise(dir, "core", enterprise)
		if lease != nil || err == nil {
			t.Fatalf("enterprise %d: got %v, %v; want no lease and an error", enterprise, lease, err)
		}
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("invalid enterprise accessed state: %v, %v", entries, err)
	}
}

func TestOpenWithEnterpriseRejectsMismatchedState(t *testing.T) {
	t.Run("changed configuration", func(t *testing.T) {
		dir := t.TempDir()
		first := openForTest(t, dir, "core")
		id := first.ID()
		if err := first.Close(); err != nil {
			t.Fatal(err)
		}
		lease, err := OpenWithEnterprise(dir, "core", testEnterprise+1)
		if lease != nil || err == nil {
			t.Fatalf("changed enterprise: got %v, %v; want no lease and an error", lease, err)
		}
		second := openForTest(t, dir, "core")
		if !bytes.Equal(second.ID(), id) || second.Boots() != 2 {
			t.Fatalf("mismatched enterprise consumed state: ID %x, boots %d", second.ID(), second.Boots())
		}
	})
	for _, path := range []func(string) string{committedPath, pendingPath} {
		t.Run(filepath.Ext(path("")), func(t *testing.T) {
			dir := t.TempDir()
			writeForTest(t, committedPath(dir), stateFixture("core", fixtureID, "1"))
			writeForTest(t, pendingPath(dir), stateFixture("core", fixtureID, "1"))
			wrong := stateFixture("core", "8000000005"+fixtureID[10:], "1")
			writeForTest(t, path(dir), wrong)
			requireOpenError(t, dir, "core")
			data, err := os.ReadFile(path(dir))
			if err != nil || string(data) != wrong {
				t.Fatalf("unexpected state rewrite: %q, %v", data, err)
			}
		})
	}
}

func TestOpenSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	first := openForTest(t, dir, "core")
	id := first.ID()
	if len(id) != 21 || !bytes.Equal(id[:5], []byte{0x80, 0, 0x7e, 0xd9, 5}) {
		t.Fatalf("invalid binary engine ID: %x", id)
	}
	first.ID()[0] = 0xff
	if !bytes.Equal(first.ID(), id) {
		t.Fatal("ID returned mutable lease state")
	}
	if first.Boots() != 1 {
		t.Fatalf("first boots = %d, want 1", first.Boots())
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	second := openForTest(t, dir, "core")
	if !bytes.Equal(second.ID(), id) || second.Boots() != 2 {
		t.Fatalf("restart got ID %x, boots %d; want ID %x, boots 2", second.ID(), second.Boots(), id)
	}
}

func TestOpenUpgradesPreviousEngineMarker(t *testing.T) {
	for _, tc := range []struct {
		name           string
		state, pending string
		want           string
	}{
		{"retained state", "4", "4", "5"},
		{"interrupted reservation", "4", "5", "6"},
		{"interrupted marker migration", "4", "5", "6"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			previous := func(boots string) string {
				return fmt.Sprintf("switchctl-snmp-engine-v1\n636f7265\n%s\n%s\n", fixtureID, boots)
			}
			writeForTest(t, committedPath(dir), previous(tc.state))
			pending := previous(tc.pending)
			if tc.name == "interrupted marker migration" {
				pending = stateFixture("core", fixtureID, tc.pending)
			}
			writeForTest(t, pendingPath(dir), pending)
			lease := openForTest(t, dir, "core")
			if hex.EncodeToString(lease.ID()) != fixtureID || strconv.FormatUint(uint64(lease.Boots()), 10) != tc.want {
				t.Fatalf("upgrade changed engine identity or counter: ID %x, boots %d", lease.ID(), lease.Boots())
			}
			for _, path := range []string{committedPath(dir), pendingPath(dir)} {
				data, err := os.ReadFile(path)
				if err != nil || string(data) != stateFixture("core", fixtureID, tc.want) {
					t.Fatalf("state was not upgraded in %s: %v", filepath.Base(path), err)
				}
			}
		})
	}
}

func TestTargetsHaveSeparateStateAndLocks(t *testing.T) {
	dir := t.TempDir()
	first := openForTest(t, dir, "core")
	second := openForTest(t, dir, "Core")
	if bytes.Equal(first.ID(), second.ID()) || first.Boots() != 1 || second.Boots() != 1 {
		t.Fatal("distinct targets share engine state")
	}
}

func TestOpenRejectsContendedLeaseWithoutConsumingBoots(t *testing.T) {
	dir := t.TempDir()
	lease := openForTest(t, dir, "core")
	requireOpenError(t, dir, "core")
	if err := lease.Close(); err != nil {
		t.Fatal(err)
	}
	if boots := openForTest(t, dir, "core").Boots(); boots != 2 {
		t.Fatalf("boots after contention = %d, want 2", boots)
	}
}

func TestOpenRejectsMissingStateDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "missing")
	requireOpenError(t, dir, "core")
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("Open created the state directory or returned an unexpected error: %v", err)
	}
}

func TestOpenRejectsPathAliases(t *testing.T) {
	dir := t.TempDir()
	for _, target := range []string{"", ".", "..", "rack/core", `rack\core`, "core\x00"} {
		t.Run(fmt.Sprintf("%q", target), func(t *testing.T) {
			requireOpenError(t, dir, target)
		})
	}
}

func TestOpenRejectsDamagedState(t *testing.T) {
	valid := stateFixture("core", fixtureID, "1")
	tests := map[string]string{
		"partial":           "lanctl-snmp-engine-v1\n636f7265\n",
		"wrong target":      stateFixture("other", fixtureID, "1"),
		"wrong version":     strings.Replace(valid, "-v1", "-v2", 1),
		"short engine ID":   stateFixture("core", "80007ed905", "1"),
		"unexpected format": stateFixture("core", "80007ed904"+fixtureID[10:], "1"),
		"zero boots":        stateFixture("core", fixtureID, "0"),
		"out of range":      stateFixture("core", fixtureID, "2147483648"),
		"trailing data":     valid + "extra\n",
		"too large":         valid + strings.Repeat("x", 4096),
	}
	for name, content := range tests {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeForTest(t, committedPath(dir), content)
			writeForTest(t, pendingPath(dir), valid)
			requireOpenError(t, dir, "core")
			data, err := os.ReadFile(committedPath(dir))
			if err != nil || string(data) != content {
				t.Fatal("Open overwrote the damaged state")
			}
		})
	}
}

func TestOpenRejectsExhaustion(t *testing.T) {
	dir := t.TempDir()
	for _, path := range []string{committedPath(dir), pendingPath(dir)} {
		writeForTest(t, path, stateFixture("core", fixtureID, "2147483645"))
	}
	lease := openForTest(t, dir, "core")
	if lease.Boots() != 2147483646 {
		t.Fatalf("boots = %d, want last usable count", lease.Boots())
	}
	if err := lease.Close(); err != nil {
		t.Fatal(err)
	}
	requireOpenError(t, dir, "core")
}

func TestOpenRejectsAliasedFiles(t *testing.T) {
	for _, link := range []struct {
		name string
		make func(string, string) error
	}{
		{"symlink", os.Symlink},
		{"hardlink", os.Link},
	} {
		for _, path := range []func(string) string{committedPath, pendingPath, lockPath} {
			t.Run(link.name+"/"+filepath.Ext(path("")), func(t *testing.T) {
				dir := t.TempDir()
				external := filepath.Join(t.TempDir(), "outside")
				writeForTest(t, external, stateFixture("core", fixtureID, "1"))
				if err := link.make(external, path(dir)); err != nil {
					t.Skipf("cannot create %s: %v", link.name, err)
				}
				if path(dir) != lockPath(dir) {
					other := committedPath(dir)
					if path(dir) == other {
						other = pendingPath(dir)
					}
					writeForTest(t, other, stateFixture("core", fixtureID, "1"))
				}
				requireOpenError(t, dir, "core")
			})
		}
	}
}

func TestOpenBurnsUnpublishedReservations(t *testing.T) {
	for _, tc := range []struct {
		name      string
		committed string
		pending   string
		boots     uint32
	}{
		{"initial publication", "", "1", 2},
		{"failed replacement", "4", "5", 6},
		{"failed final sync", "5", "5", 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.committed != "" {
				writeForTest(t, committedPath(dir), stateFixture("core", fixtureID, tc.committed))
			}
			writeForTest(t, pendingPath(dir), stateFixture("core", fixtureID, tc.pending))
			lease := openForTest(t, dir, "core")
			if lease.Boots() != tc.boots || hex.EncodeToString(lease.ID()) != fixtureID {
				t.Fatalf("got ID %x, boots %d; want existing ID, boots %d", lease.ID(), lease.Boots(), tc.boots)
			}
		})
	}
}

func TestOpenRejectsInconsistentReservations(t *testing.T) {
	for _, tc := range []struct {
		name      string
		committed string
		pending   string
	}{
		{"corrupt pending", stateFixture("core", fixtureID, "1"), "partial"},
		{"missing pending", stateFixture("core", fixtureID, "1"), ""},
		{"missing previously committed", "", stateFixture("core", fixtureID, "2")},
		{"pending older than committed", stateFixture("core", fixtureID, "2"), stateFixture("core", fixtureID, "1")},
		{"counter gap", stateFixture("core", fixtureID, "2"), stateFixture("core", fixtureID, "4")},
		{"engine ID changed", stateFixture("core", fixtureID, "1"), stateFixture("core", "80007ed905023456789abcdef00123456789abcdef", "1")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.committed != "" {
				writeForTest(t, committedPath(dir), tc.committed)
			}
			if tc.pending != "" {
				writeForTest(t, pendingPath(dir), tc.pending)
			}
			requireOpenError(t, dir, "core")
		})
	}
}

func TestLeaseTimeReportsElapsedSecondsAndSaturates(t *testing.T) {
	for _, tc := range []struct {
		name    string
		elapsed time.Duration
		want    uint32
	}{
		{"new", 250 * time.Millisecond, 0},
		{"elapsed", 3*time.Second + 250*time.Millisecond, 3},
		{"standard maximum", 2147483648 * time.Second, 2147483647},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lease := Lease{started: time.Now().Add(-tc.elapsed)}
			if got := lease.Time(); got != tc.want {
				t.Fatalf("Time() = %d, want %d", got, tc.want)
			}
		})
	}
}

const (
	testEnterprise = 32473 // IANA documentation example, never a production default.
	fixtureID      = "80007ed9050123456789abcdef0123456789abcdef"
)

func stateFixture(target, id, boots string) string {
	return fmt.Sprintf("lanctl-snmp-engine-v1\n%x\n%s\n%s\n", target, id, boots)
}

func committedPath(dir string) string { return filepath.Join(dir, "snmp-engine-636f7265.state") }
func pendingPath(dir string) string   { return filepath.Join(dir, "snmp-engine-636f7265.pending") }
func lockPath(dir string) string      { return filepath.Join(dir, "snmp-engine-636f7265.lock") }

func writeForTest(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func openForTest(t *testing.T, dir, target string) *Lease {
	t.Helper()
	lease, err := OpenWithEnterprise(dir, target, testEnterprise)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := lease.Close(); err != nil {
			t.Error(err)
		}
	})
	return lease
}

func requireOpenError(t *testing.T, dir, target string) {
	t.Helper()
	lease, err := OpenWithEnterprise(dir, target, testEnterprise)
	if err == nil || lease != nil {
		if lease != nil {
			_ = lease.Close()
		}
		t.Fatalf("OpenWithEnterprise(%q, %q, %d) = %v, %v; want no lease and an error", dir, target, testEnterprise, lease, err)
	}
}
