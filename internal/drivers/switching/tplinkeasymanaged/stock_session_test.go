package tplinkeasymanaged

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestStockOmadaSessionRejectsEasyManagedIdentity(t *testing.T) {
	// ADR 0003 records distinct stock login surfaces for the ES208G v2
	// and TL-SG208E v1. Pair the Agile surface with the exact TL-SG208E
	// identity to exercise a mismatch after a successful login.
	fixture := newLoopback(t)
	fixture.login = omadaLogin
	server := httptest.NewTLSServer(fixture)
	defer server.Close()
	previousTransport := http.DefaultTransport
	http.DefaultTransport = server.Client().Transport
	defer func() { http.DefaultTransport = previousTransport }()

	conn, err := Connect(t.Context(), server.URL, false, credentials)
	if conn != nil {
		conn.Close()
	}
	if conn != nil || !errors.Is(err, switches.ErrUnsupported) {
		t.Fatalf("mismatched stock login and identity: connection = %v, error = %v", conn, err)
	}

	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	// Only the probe, login, authenticated identity read, and logout are expected.
	if fixture.requests != 4 || fixture.logouts != 1 {
		t.Errorf("requests = %d, logouts = %d; want 4, 1", fixture.requests, fixture.logouts)
	}
}
