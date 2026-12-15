package drivers

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cavanaug/switchctl/internal/switches"
	"github.com/cavanaug/switchctl/internal/webmgmt"
)

func TestRegistryFallsThroughOnlyOnUnauthenticatedFamilyMiss(t *testing.T) {
	ctx := context.Background()
	authFailure := errors.New("authentication failed")
	for _, first := range []error{switches.ErrNoMatch, authFailure} {
		t.Run(first.Error(), func(t *testing.T) {
			fallback := &switches.Connection{Family: "second family"}
			fallbackCalled := false
			registry := familyRegistry{
				func(context.Context, string, bool, switches.Credentials) (*switches.Connection, error) {
					return nil, first
				},
				func(context.Context, string, bool, switches.Credentials) (*switches.Connection, error) {
					fallbackCalled = true
					return fallback, nil
				},
			}
			connection, err := registry.open(ctx, "switch", true, nil)
			if first == switches.ErrNoMatch {
				if !fallbackCalled || connection != fallback || err != nil {
					t.Fatalf("expected fallback; got %v, %v", connection, err)
				}
				return
			}
			if fallbackCalled || connection != nil || err != authFailure {
				t.Fatalf("authentication error was not terminal: %v, %v", connection, err)
			}
		})
	}
}

type draftSession struct{ closed bool }

func (*draftSession) Identity() switches.Identity { return switches.Identity{Model: "Fixture"} }
func (s *draftSession) Close()                    { s.closed = true }

type draftVLANWrite struct{}

func (draftVLANWrite) Mutate(context.Context, switches.Mutation, bool) (switches.Result, error) {
	return switches.Result{Changed: true}, nil
}

func TestRegistryEnforcesDraftQualification(t *testing.T) {
	for _, tc := range []struct {
		name                string
		verifiedOnly, draft bool
	}{
		{"default draft", false, true},
		{"verified-only excludes draft", true, true},
		{"verified-only accepts established profile", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			if tc.verifiedOnly {
				ctx = webmgmt.WithVerifiedOnly(ctx)
			}
			native := &draftSession{}
			registry := familyRegistry{func(context.Context, string, bool, switches.Credentials) (*switches.Connection, error) {
				return &switches.Connection{
					Session: native, Draft: tc.draft,
					Services: switches.Services{VLANWrite: draftVLANWrite{}, InterfaceWrite: draftVLANWrite{}},
				}, nil
			}}
			conn, err := registry.open(ctx, "switch", true, nil)
			if tc.verifiedOnly && tc.draft {
				if !errors.Is(err, switches.ErrUnsupported) || conn != nil || !native.closed {
					t.Fatalf("unauthorized draft remained open: %v, %v, closed=%t", conn, err, native.closed)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if conn.VLANWrite == nil || conn.InterfaceWrite == nil {
				t.Fatalf("available write services were stripped: %+v", conn.Services)
			}
		})
	}
}

func TestRegistryRecognizesDraftWebFamiliesBeforeRequestingCredentials(t *testing.T) {
	for _, tc := range []struct {
		name  string
		pages map[string]string
	}{
		{"Easy Managed", map[string]string{
			"/": `<script>var logonInfo=[];</script>
<form id="form0" method="post" name="submitForm" action="logon.cgi">
<input name="username"><input name="password"></form>
<script src="js/index.88854d62.js"></script><a href="https://www.tp-link.com/"></a>`,
		}},
		{"EdgeSmart", map[string]string{
			"/login.html": `<script src="/DS/Const.js"></script><script src="/DS/ConfigBlink.js"></script>
<script>var form="method='post' action='/cgi/'+sCGI"; CryptoJS.MD5("fixture"); submitForm(document.fmLog,"login.cgi");</script>`,
			"/DS/ConfigBlink.js": `var g_SwitchInfo = ["TEG-S50ES", "1.01.020", "1.00.003"];`,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Errorf("unexpected request before credentials: %s %s", r.Method, r.URL.Path)
				}
				if page, ok := tc.pages[r.URL.Path]; ok {
					_, _ = io.WriteString(w, page)
					return
				}
				http.NotFound(w, r)
			}))
			defer server.Close()

			stopped := errors.New("fixture credentials withheld")
			calls := 0
			credentials := func(usernameRequired bool) (string, string, error) {
				calls++
				if !usernameRequired {
					t.Error("draft driver did not request the username")
				}
				return "", "", stopped
			}
			conn, err := Open(t.Context(), server.URL, Options{VerifiedOnly: true}, credentials)
			if conn != nil || !errors.Is(err, switches.ErrNoMatch) || calls != 0 {
				t.Fatalf("disabled draft: conn=%v, err=%v, credentials=%d", conn, err, calls)
			}

			conn, err = Open(t.Context(), server.URL, Options{}, credentials)
			if conn != nil || !errors.Is(err, stopped) || calls != 1 {
				t.Fatalf("enabled draft: conn=%v, err=%v, credentials=%d", conn, err, calls)
			}
		})
	}
}

func TestJetStreamFixtureTargetIsLocalAndExplicit(t *testing.T) {
	for _, tc := range []struct {
		target, want string
	}{
		{"jetstream-fixture:///tmp/capture%20one", "/tmp/capture one"},
		{"jetstream-fixture://remote.example/tmp/demo", ""},
		{"jetstream-fixture:relative", ""},
		{"jetstream-fixture:///tmp/demo?", ""},
		{"jetstream-fixture:///tmp/demo#switch", ""},
		{"jetstream-fixture://user@localhost/tmp/demo", ""},
		{"https://emulator.tp-link.com/demo", ""},
	} {
		got, err := jetStreamFixtureDirectory(tc.target)
		if tc.want == "" {
			if !errors.Is(err, switches.ErrInvalidRequest) {
				t.Errorf("expected invalid target for %q, got %q / %v", tc.target, got, err)
			}
		} else if err != nil || got != tc.want {
			t.Errorf("expected directory %q for %q, got %q / %v", tc.want, tc.target, got, err)
		}
	}
}
