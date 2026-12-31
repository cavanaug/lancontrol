package grandstream

import (
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestRenewSessionRecoversExpiredTokenAndVerifiesIdentity(t *testing.T) {
	f := newFixture()
	srv := httptest.NewServer(f)
	defer srv.Close()

	creds := func(bool) (string, string, error) { return f.user, f.pass, nil }
	conn, err := Connect(t.Context(), srv.URL, true, creds)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	renewal, ok := conn.Session.(switches.SessionRenewal)
	if !ok {
		t.Fatal("grandstream device must implement switches.SessionRenewal")
	}

	// Simulate switch-side idle timeout expiring the current session token.
	f.mu.Lock()
	f.loggedIn = false
	f.token = "renewed-token-0002"
	f.mu.Unlock()

	if _, err := conn.SystemInfoRead.SystemInfo(t.Context()); !errors.Is(err, switches.ErrSessionExpired) {
		t.Fatalf("read after expiry: got %v, want ErrSessionExpired", err)
	}

	// RenewSession must re-authenticate cleanly and restore read access.
	if err := renewal.RenewSession(t.Context(), creds); err != nil {
		t.Fatalf("RenewSession failed: %v", err)
	}
	if _, err := conn.SystemInfoRead.SystemInfo(t.Context()); err != nil {
		t.Fatalf("read after RenewSession failed: %v", err)
	}

	// Identity mismatch on renew must fail closed with ErrConflict.
	f.mu.Lock()
	f.loggedIn = false
	f.token = "renewed-token-0003"
	f.mac = "02:00:00:ff:ff:ff"
	f.mu.Unlock()
	if err := renewal.RenewSession(t.Context(), creds); !errors.Is(err, switches.ErrConflict) {
		t.Fatalf("RenewSession with changed MAC: got %v, want ErrConflict", err)
	}
}
