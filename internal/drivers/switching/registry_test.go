package switching

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/debuglog"
	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

func TestSSHDiscoveryLogsRejectedConnectionWithoutCredentials(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	var stderr bytes.Buffer
	ctx, _, finish, err := debuglog.Start(t.Context(), []string{"--debug", "1"}, "lanctl", &stderr)
	if err != nil {
		t.Fatal(err)
	}
	conn, connectErr := Open(ctx, "ssh://fixture-user:fixture-password@switch.example:2222/fixture-bridge", Options{}, func(bool) (string, string, error) {
		t.Fatal("invalid target must not request credentials")
		return "", "", nil
	})
	finish(connectErr == nil)
	if conn != nil || !errors.Is(connectErr, switches.ErrInvalidRequest) {
		t.Fatalf("rejected target returned %v, %v", conn, connectErr)
	}
	path := strings.TrimSpace(strings.TrimPrefix(stderr.String(), "Debug log: "))
	log, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(log), `driver="OpenWrt DSA" outcome=failed`) ||
		strings.Contains(string(log), "fixture-") || strings.Contains(string(log), "switch.example") {
		t.Fatalf("unexpected discovery log: %s, %v", log, err)
	}
}

func TestRejectsTelnetTargetWithoutRequestingCredentials(t *testing.T) {
	called := false
	conn, err := Open(t.Context(), "telnet://192.0.2.10", Options{}, func(bool) (string, string, error) {
		called = true
		return "", "", errors.New("unexpected credential request")
	})
	if conn != nil || !errors.Is(err, switches.ErrInvalidRequest) || called {
		t.Fatalf("Telnet target: conn=%v, err=%v, credentials requested=%t", conn, err, called)
	}
}

func TestHTTPDiscoveryDescribesQualifiedDevice(t *testing.T) {
	var trace bytes.Buffer
	ctx, _, finish, err := debuglog.Start(t.Context(), []string{"--debug", "1", "--debug-output", "stderr"}, "fixture", &trace)
	if err != nil {
		t.Fatal(err)
	}
	defer finish(!t.Failed())
	registry := familyRegistry{func(context.Context, string, bool, switches.Credentials) (*switches.Connection, error) {
		return &switches.Connection{Family: "fixture", Session: &draftSession{}}, nil
	}}
	if _, err := registry.openWeb(ctx, "http://switch.example", Options{}, nil); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"                 Discover device\n",
		`                 Qualify device            driver="fixture"`,
		"outcome=ok elapsed=",
	} {
		if !strings.Contains(trace.String(), want) {
			t.Errorf("missing %q in trace:\n%s", want, trace.String())
		}
	}
	t.Logf("Discovery trace:\n%s", trace.String())
}

func TestDiscoveryCacheOnlyRemembersSuccessfulHTTPFallback(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", dir)
	target := "192.0.2.20"
	authFailure := errors.New("authentication failed")
	result := authFailure
	schemes := []bool{}
	registry := familyRegistry{func(_ context.Context, _ string, allowHTTP bool, _ switches.Credentials) (*switches.Connection, error) {
		schemes = append(schemes, allowHTTP)
		if !allowHTTP {
			return nil, webmgmt.ErrHTTPSUnavailable
		}
		if result != nil {
			return nil, result
		}
		return &switches.Connection{Session: &draftSession{}}, nil
	}}
	options := Options{CacheDiscovery: true}
	if _, err := registry.openWeb(t.Context(), target, options, nil); !errors.Is(err, authFailure) {
		t.Fatalf("failed login: got %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "lanctl")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed login should not create a cache: %v", err)
	}
	result = nil
	for range 2 {
		if _, err := registry.openWeb(t.Context(), target, options, nil); err != nil {
			t.Fatal(err)
		}
	}
	path := fallbackCachePath(target)
	stat, err := os.Stat(path)
	if err != nil || stat.Size() != 0 || stat.Mode().Perm() != 0600 {
		t.Fatalf("expected a private timestamp-only cache entry, got %v (%v)", stat, err)
	}
	if !slices.Equal(schemes, []bool{false, true, false, true, false, true}) {
		t.Fatalf("expected HTTPS first, even with a warm cache: %v", schemes)
	}
}

func TestWarmHTTPHintDoesNotOverrideHTTPS(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	const target = "192.0.2.20"
	cache := fallbackCachePath(target)
	rememberHTTPFallback(cache)

	options := Options{CacheDiscovery: true}
	tlsFailure := errors.New("fixture certificate failed verification")
	registry := familyRegistry{func(_ context.Context, _ string, allowHTTP bool, _ switches.Credentials) (*switches.Connection, error) {
		if allowHTTP {
			t.Fatal("HTTPS failure retried over HTTP despite the warm hint")
		}
		return nil, tlsFailure
	}}
	if _, err := registry.openWeb(t.Context(), target, options, nil); !errors.Is(err, tlsFailure) {
		t.Fatalf("got %v, want HTTPS error", err)
	}

	var attempts []bool
	secure := &switches.Connection{Session: &draftSession{}}
	registry[0] = func(_ context.Context, _ string, allowHTTP bool, _ switches.Credentials) (*switches.Connection, error) {
		attempts = append(attempts, allowHTTP)
		switch {
		case len(attempts) == 1:
			return nil, webmgmt.ErrHTTPSUnavailable
		case allowHTTP:
			return nil, switches.ErrNoMatch
		}
		return secure, nil
	}
	got, err := registry.openWeb(t.Context(), target, options, nil)
	if err != nil || got != secure || !slices.Equal(attempts, []bool{false, true, false}) {
		t.Fatalf("stale HTTP hint did not give HTTPS a full retry: got (%v, %v), attempts %v", got, err, attempts)
	}
	if cachedHTTPFallback(cache) {
		t.Fatal("successful HTTPS should clear the HTTP hint")
	}
}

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

func TestRegistryTreatsTransportClosureAfterCredentialsAsTerminal(t *testing.T) {
	registry := familyRegistry{
		func(_ context.Context, _ string, _ bool, credentials switches.Credentials) (*switches.Connection, error) {
			_, _, _ = credentials(true)
			return nil, webmgmt.ErrProbeClosed
		},
		func(context.Context, string, bool, switches.Credentials) (*switches.Connection, error) {
			t.Error("a second web family was consulted after credentials were requested")
			return nil, switches.ErrNoMatch
		},
	}
	got, err := registry.open(t.Context(), "switch.example", true, func(bool) (string, string, error) {
		return "fixture", "fixture-password", nil
	})
	if got != nil || !errors.Is(err, webmgmt.ErrProbeClosed) {
		t.Fatalf("expected terminal transport failure; got %v, %v", got, err)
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
	type testCase struct{ target, want string }
	cases := []testCase{
		{"jetstream-fixture://remote.example/tmp/demo", ""},
		{"jetstream-fixture:relative", ""},
		{"jetstream-fixture:///tmp/demo?", ""},
		{"jetstream-fixture:///tmp/demo#switch", ""},
		{"jetstream-fixture://user@localhost/tmp/demo", ""},
		{"https://emulator.tp-link.com/demo", ""},
	}
	if runtime.GOOS == "windows" {
		cases = append(cases,
			testCase{"jetstream-fixture:///C:/capture%20one", `C:\capture one`},
			testCase{"jetstream-fixture:////server/share/demo", ""},
			testCase{"jetstream-fixture:///capture", ""},
		)
	} else {
		cases = append(cases, testCase{"jetstream-fixture:///tmp/capture%20one", "/tmp/capture one"})
	}
	for _, tc := range cases {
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
