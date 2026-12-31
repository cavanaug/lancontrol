package switching

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const preferredNETGEARLogin = `<title>NETGEAR GS324T</title>
<form id="login-form" method="post" action="/base/cheetah_login.html">
<input type="password" name="pwd"><input type="hidden" name="CSRFToken" value="fixture">
</form>`

const fallbackHRUILogin = `<title>SL-SWTGW218AS</title>
<form method="post" name="login" action="login.cgi">
<input name="username"><input type="password" name="password"><input type="hidden" name="Response">
</form>`

func TestConfiguredWebFamilyProbePrecedesNormalDispatch(t *testing.T) {
	stop := errors.New("withhold fixture credentials")
	for _, tc := range []struct {
		name, vendor, model string
		netgearMiss         bool
		bare                bool
		expected            []string
		wantUsername        bool
		credentialError     error
	}{
		{name: "known pair", vendor: " netgear ", model: "gs324t", expected: []string{"/"}},
		{name: "bare HTTP fallback", vendor: "NETGEAR", model: "GS324T", bare: true, expected: []string{"/"}},
		{name: "confirmed family miss", vendor: "NETGEAR", model: "GS324T", netgearMiss: true,
			expected: []string{"/", "/login.cgi"}, wantUsername: true},
		{name: "vendor only", vendor: "NETGEAR", expected: []string{"/login.cgi"}, wantUsername: true},
		{name: "wrong vendor", vendor: "TRENDnet", model: "GS324T", expected: []string{"/login.cgi"}, wantUsername: true},
		{name: "unknown revision label", vendor: "NETGEAR", model: "GS324T-extra", expected: []string{"/login.cgi"}, wantUsername: true},
		{name: "credential error does not become a family miss", vendor: "NETGEAR", model: "GS324T",
			expected: []string{"/"}, credentialError: switches.ErrNoMatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var visited []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Error("credential sentinel should prevent native login")
				}
				mu.Lock()
				visited = append(visited, r.URL.Path)
				mu.Unlock()
				switch {
				case r.URL.Path == "/" && !tc.netgearMiss:
					_, _ = io.WriteString(w, preferredNETGEARLogin)
				case r.URL.Path == "/login.cgi":
					_, _ = io.WriteString(w, fallbackHRUILogin)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			target := server.URL
			if tc.bare {
				target = strings.TrimPrefix(target, "http://")
			}
			wantError := stop
			if tc.credentialError != nil {
				wantError = tc.credentialError
			}
			calls := 0
			conn, err := Open(t.Context(), target, Options{Vendor: tc.vendor, Model: tc.model, VerifiedOnly: true},
				func(usernameRequired bool) (string, string, error) {
					calls++
					if usernameRequired != tc.wantUsername {
						t.Error("the wrong family requested credentials")
					}
					return "", "", wantError
				})
			if conn != nil || !errors.Is(err, wantError) || calls != 1 {
				t.Fatalf("expected one credential request and its terminal error, calls=%d", calls)
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(visited, tc.expected) {
				t.Errorf("public paths = %v, want %v", visited, tc.expected)
			}
		})
	}
}

func TestConfiguredWebFamilyFallsBackAfterPublicProbeCloses(t *testing.T) {
	stop := errors.New("withhold fixture credentials")
	for _, tc := range []struct {
		name      string
		match     bool
		wantError error
	}{
		{name: "another family matches", match: true, wantError: stop},
		{name: "no other family matches", wantError: webmgmt.ErrProbeClosed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			registry := familyRegistry{
				func(_ context.Context, _ string, _ bool, credentials switches.Credentials) (*switches.Connection, error) {
					if !tc.match {
						return nil, switches.ErrNoMatch
					}
					_, _, err := credentials(false)
					return nil, err
				},
				func(context.Context, string, bool, switches.Credentials) (*switches.Connection, error) {
					return nil, webmgmt.ErrProbeClosed
				},
			}
			_, err := registry.openPreferred(t.Context(), "http://switch.example", true, 1, func(bool) (string, string, error) {
				return "", "", stop
			})
			if !errors.Is(err, tc.wantError) {
				t.Fatalf("preferred probe closed: got %v, want %v", err, tc.wantError)
			}
		})
	}
}

func TestConfiguredWebFamilyOnlyFallsBackOnPublicMiss(t *testing.T) {
	for _, tc := range []struct {
		name, phase string
		want        error
		wantLogins  int
	}{
		{name: "unrecognized everywhere", phase: "miss", want: switches.ErrNoMatch},
		{name: "public transport response error", phase: "probe failed"},
		{name: "native login rejected", phase: "login rejected", wantLogins: 1},
		{name: "unsupported authenticated firmware", phase: "identity unsupported", want: switches.ErrUnsupported, wantLogins: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/" && tc.phase == "probe failed" {
					http.Error(w, "fixture unavailable", http.StatusServiceUnavailable)
					return
				}
				if tc.phase == "miss" {
					http.NotFound(w, r)
					return
				}
				switch r.URL.Path {
				case "/":
					_, _ = io.WriteString(w, preferredNETGEARLogin)
				case "/base/cheetah_login.html":
					if r.Method != http.MethodPost || tc.wantLogins == 0 {
						t.Error("unexpected native login request")
					}
					if tc.phase == "login rejected" {
						_, _ = io.WriteString(w, preferredNETGEARLogin)
					} else {
						_, _ = io.WriteString(w, `<iframe name="maincontent"></iframe>`)
					}
				case "/base/system/management/sysInfo.html":
					_, _ = io.WriteString(w, `<table><tr><th>Model Name</th><th>Software Version</th></tr><tr><td>GS324T</td><td>unqualified firmware</td></tr></table>`)
				case "/base/status.html":
					http.NotFound(w, r)
				default:
					t.Error("dispatcher tried another family after a terminal result")
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			calls := 0
			conn, err := Open(t.Context(), server.URL, Options{Vendor: "NETGEAR", Model: "GS324T", CacheDiscovery: true},
				func(usernameRequired bool) (string, string, error) {
					if usernameRequired {
						t.Error("unexpected username prompt")
					}
					calls++
					return "", "fixture-password", nil
				})
			if conn != nil || err == nil || calls != tc.wantLogins ||
				(tc.want != nil && !errors.Is(err, tc.want)) || (tc.want == nil && errors.Is(err, switches.ErrNoMatch)) {
				t.Fatalf("unexpected outcome: err=%v credential calls=%d", err, calls)
			}
		})
	}
}

func TestConfiguredWebFamilyAppliesVerifiedOnlyBeforeCredentials(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, `<script>var logonInfo=[];</script>
<form id="form0" method="post" name="submitForm" action="logon.cgi">
<input name="username"><input name="password"></form>
<script src="js/index.88854d62.js"></script><a href="https://www.tp-link.com/"></a>`)
	}))
	defer server.Close()
	conn, err := Open(t.Context(), server.URL, Options{Vendor: "TP-Link", Model: "TL-SG208E", VerifiedOnly: true},
		func(bool) (string, string, error) {
			t.Error("a draft-only web family must not request credentials under verified-only")
			return "", "", nil
		})
	if conn != nil || !errors.Is(err, switches.ErrNoMatch) {
		t.Fatalf("expected discovery to exclude the draft: %v", err)
	}
}

func TestConfiguredWebFamilyPreservesTLSCertificateFailure(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("untrusted certificate must not reach an HTTP handler")
	}))
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.StartTLS()
	defer server.Close()
	target := strings.TrimPrefix(server.URL, "https://")
	conn, err := Open(t.Context(), target, Options{Vendor: "NETGEAR", Model: "GS324T"},
		func(bool) (string, string, error) {
			t.Error("untrusted certificate must not request credentials")
			return "", "", nil
		})
	if conn != nil || !errors.Is(err, webmgmt.ErrHTTPSCertificate) {
		t.Fatalf("certificate failure was not terminal: %v", err)
	}
}
