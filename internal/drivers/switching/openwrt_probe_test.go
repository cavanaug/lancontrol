package switching

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

func TestOpenWrtSSHDiscoveryUsesPublicLuCILanding(t *testing.T) {
	for _, test := range []struct {
		name     string
		status   int
		location string
		body     string
		want     string
	}{
		{"LuCI landing", 200, "", `<meta http-equiv="refresh" content="0; URL=cgi-bin/luci/" />
<a href="cgi-bin/luci/">LuCI - Lua Configuration Interface</a>`, "ssh://127.0.0.1"},
		{"LuCI redirect", 302, "/cgi-bin/luci/", "", "ssh://127.0.0.1"},
		{"external redirect", 302, "http://other.example/cgi-bin/luci/", "", ""},
		{"unrelated link", 200, "", `<a href="cgi-bin/luci/">Documentation</a>`, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/" || r.Header.Get("Authorization") != "" {
					t.Errorf("unexpected discovery request: %s %s", r.Method, r.URL.Path)
				}
				w.Header().Set("Location", test.location)
				w.WriteHeader(test.status)
				fmt.Fprint(w, test.body)
			}))
			defer server.Close()
			target := strings.TrimPrefix(server.URL, "http://")
			if got := openWrtSSHTarget(t.Context(), target); got != test.want {
				t.Errorf("SSH target = %q, want %q", got, test.want)
			}
		})
	}
}

func TestExplicitHTTPSRejectsUntrustedCertificateWithoutCredentials(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("untrusted TLS should fail before an HTTP request")
	}))
	defer server.Close()
	credentials := func(bool) (string, string, error) {
		t.Error("explicit untrusted HTTPS must not request credentials")
		return "", "", errors.New("unexpected credentials request")
	}
	conn, err := Open(t.Context(), server.URL, Options{OpenWrtSSH: credentials}, credentials)
	if conn != nil || !errors.Is(err, webmgmt.ErrHTTPSCertificate) {
		t.Fatalf("explicit HTTPS: got (%v, %v), want certificate verification failure", conn, err)
	}
}
