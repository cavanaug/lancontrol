package trendnetrpc

import (
	"errors"
	"net/netip"
	"testing"
)

func TestWriteLockKeepsDeviceExclusiveUntilClose(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	for _, address := range []string{"192.0.2.1", "2001:db8::1"} {
		t.Run(address, func(t *testing.T) {
			ip := netip.MustParseAddr(address)
			first, err := writeLock(ip)
			if err != nil {
				t.Fatalf("first lock: %v", err)
			}
			t.Cleanup(func() { _ = first.Close() })

			second, err := writeLock(ip)
			if err == nil {
				second.Close()
			}
			if !errors.Is(err, ErrConflict) {
				t.Fatalf("second lock = %v; want conflict while the first is held", err)
			}
			if err := first.Close(); err != nil {
				t.Fatal(err)
			}
			next, err := writeLock(ip)
			if err != nil {
				t.Fatalf("lock after close: %v", err)
			}
			next.Close()
		})
	}
}
