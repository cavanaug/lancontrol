//go:build (linux && !android) || (darwin && !ios)

package engine

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestDirectoryReplacementBeforeLeaseDoesNotWriteState(t *testing.T) {
	root, moved, replacement := replaceStateDirectory(t)
	lease, err := acquire(root, "core", enginePrefix{0x80, 0, 0x7e, 0xd9, 5})
	if lease != nil || err == nil {
		t.Fatalf("acquire on replaced directory: got %v, %v; want no lease and an error", lease, err)
	}
	for _, dir := range []string{moved, replacement} {
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
			t.Fatalf("acquire touched %s: %v, %v", dir, entries, err)
		}
	}
}

func TestFileOperationsStayInOpenedDirectory(t *testing.T) {
	root, moved, replacement := replaceStateDirectory(t)
	lock, err := lockFile(root, "core.lock")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	writeForTest(t, filepath.Join(moved, "temporary"), "new state")
	writeForTest(t, filepath.Join(replacement, "temporary"), "unrelated file")
	if err := replaceFile(root, "temporary", "state"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(moved, "core.lock")); err != nil {
		t.Fatal(err)
	}
	state, err := os.ReadFile(filepath.Join(moved, "state"))
	if err != nil || string(state) != "new state" {
		t.Fatalf("opened directory did not receive its new state: %q, %v", state, err)
	}
	for _, name := range []string{"core.lock", "state"} {
		if _, err := os.Stat(filepath.Join(replacement, name)); !os.IsNotExist(err) {
			t.Fatalf("operation reached the replacement directory: %s: %v", name, err)
		}
	}
}

func TestOpenDoesNotLeaseWhenReservationCannotPersist(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write to a read-only directory")
	}
	dir := t.TempDir()
	first := openForTest(t, dir, "core")
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Error(err)
		}
	})

	lease, err := OpenWithEnterprise(dir, "core", testEnterprise)
	if lease != nil {
		_ = lease.Close()
		t.Fatal("received a lease without persisting a reservation")
	}
	if !errors.Is(err, os.ErrPermission) {
		t.Fatalf("OpenWithEnterprise error = %v, want permission failure", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if boots := openForTest(t, dir, "core").Boots(); boots != 2 {
		t.Fatalf("boots = %d, want 2 after a failure before reservation", boots)
	}
}

func replaceStateDirectory(t *testing.T) (*os.Root, string, string) {
	t.Helper()
	parent := t.TempDir()
	path := filepath.Join(parent, "state")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := root.Close(); err != nil {
			t.Error(err)
		}
	})
	moved := filepath.Join(parent, "moved")
	if err := os.Rename(path, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	return root, moved, path
}
