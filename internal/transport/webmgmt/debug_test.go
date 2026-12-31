package webmgmt

import (
	"bytes"
	"crypto/tls"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/debuglog"
)

func TestRequestLogURLKeepsOnlyValidLAGSlot(t *testing.T) {
	const route = "/switching/lag/trunk_cfg.html"
	for _, tc := range []struct{ query, want string }{
		{"p=1", "?p=1"},
		{"p=8&token=private-token", "?p=8"},
		{"p=1&p=2", ""},
		{"p=1&p=%ZZ", ""},
		{"p=0", ""},
		{"p=9", ""},
		{"p=01", ""},
		{"p=secret-value", ""},
		{"token=private-token", ""},
	} {
		if got := requestLogURL(&url.URL{Path: route, RawQuery: tc.query}); got != route+tc.want {
			t.Errorf("query %q: got %q, want %q", tc.query, got, route+tc.want)
		}
	}
	if got := requestLogURL(&url.URL{Path: "/other", RawQuery: "p=1"}); got != "/other" {
		t.Errorf("unexpected query outside the LAG route: %q", got)
	}
}

func TestHTTPConnectionLogsRequireDebugLevelFour(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	for _, level := range []string{"3", "4"} {
		t.Run(level, func(t *testing.T) {
			var stderr bytes.Buffer
			ctx, _, finish, err := debuglog.Start(t.Context(), []string{"--debug", level, "--debug-output", "stderr"}, "fixture", &stderr)
			if err != nil {
				t.Fatal(err)
			}
			client, err := Client(ctx, false)
			if err != nil {
				t.Fatal(err)
			}
			defer client.CloseIdleConnections()
			for range 2 {
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/fixture", nil)
				if err != nil {
					t.Fatal(err)
				}
				res, err := Do(client, req, "Read fixture")
				if err != nil {
					t.Fatal(err)
				}
				res.Body.Close()
			}
			finish(true)
			text := stderr.String()
			if strings.Count(text, "http/get") != 2 {
				t.Fatalf("regular request logs missing:\n%s", text)
			}
			if strings.Contains(text, "http/tcp") != (level == "4") {
				t.Fatalf("wrong TCP timing detail at level %s:\n%s", level, text)
			}
			want := 0
			if level == "4" {
				want = 2
			}
			if count := strings.Count(text, "http/connection"); count != want {
				t.Fatalf("got %d connection logs, want %d:\n%s", count, want, text)
			}
			if level == "4" && (!strings.Contains(text, "connection_reused=false") || !strings.Contains(text, "connection_reused=true")) {
				t.Fatalf("missing new or reused connection log:\n%s", text)
			}
		})
	}
}

func TestHTTPNetworkPhasesRequireDebugLevelFour(t *testing.T) {
	for _, level := range []string{"3", "4"} {
		t.Run(level, func(t *testing.T) {
			var stderr bytes.Buffer
			ctx, _, finish, err := debuglog.Start(t.Context(), []string{"--debug", level, "--debug-output", "stderr"}, "fixture", &stderr)
			if err != nil {
				t.Fatal(err)
			}
			client, err := Client(ctx, false)
			if err != nil {
				t.Fatal(err)
			}
			trace := client.Transport.(*loggedTransport).trace("https")
			trace.DNSStart(httptrace.DNSStartInfo{})
			trace.DNSDone(httptrace.DNSDoneInfo{})
			trace.ConnectStart("tcp", "127.0.0.1:443")
			trace.ConnectDone("tcp", "127.0.0.1:443", nil)
			trace.TLSHandshakeStart()
			trace.TLSHandshakeDone(tls.ConnectionState{}, nil)
			finish(true)
			for _, phase := range []string{"dns", "tcp", "tls"} {
				if strings.Contains(stderr.String(), "https/"+phase) != (level == "4") {
					t.Errorf("wrong %s timing detail at level %s:\n%s", phase, level, &stderr)
				}
			}
		})
	}
}

func TestDebugHTTPRecordsRoutingAndRedactsSecrets(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		location := "/fixture-private-location?session=fixture-private-session"
		if r.URL.Path != "/cgi/set.cgi" {
			location = "https://fixture-private-host.example/redirect"
		}
		w.Header().Set("Location", location)
		w.Header().Set("Set-Cookie", "session=fixture-private-cookie")
		w.WriteHeader(http.StatusFound)
		_, _ = io.WriteString(w, "fixture-private-response")
	}))
	defer server.Close()
	var stderr bytes.Buffer
	ctx, _, finish, err := debuglog.Start(t.Context(), []string{"--debug", "3"}, "fixture", &stderr)
	if err != nil {
		t.Fatal(err)
	}
	client, err := Client(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	endpoint := strings.TrimPrefix(server.URL, "http://")
	PinPeer(client, endpoint)
	authURL := "http://fixture-user:fixture-private-password@fixture.test/cgi/set.cgi?cmd=time_sntp&token=fixture-private-query"
	req, err := http.NewRequestWithContext(ctx, "POST", authURL, strings.NewReader("fixture-private-payload"))
	if err != nil {
		t.Fatal(err)
	}
	res, err := Do(client, req, "Apply NTP")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	req, err = http.NewRequestWithContext(ctx, "GET", server.URL+"/cgi/get.cgi?cmd=fixture_private_selector", nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err = Do(client, req, "Read device data")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	req, err = http.NewRequestWithContext(ctx, "GET", server.URL+"/backup/fixture-private-filename.cfg", nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err = Do(client, req, "Download configuration")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	req, err = http.NewRequestWithContext(ctx, "GET", server.URL+"/switching/lag/trunk_cfg.html?p=2&token=fixture-private-lag-query", nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err = Do(client, req, "Read LAG 2 members")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	req, err = http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/tmp_result/fixture-private-cable-filename.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err = Do(client, req, "Read cable result")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	finish(res.StatusCode == http.StatusFound)
	path := strings.TrimSpace(strings.TrimPrefix(stderr.String(), "Debug log: "))
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(content)
	for _, expected := range []string{
		"http/post", "Apply NTP", "url=/cgi/set.cgi?cmd=time_sntp status=302",
		"http/get", "Download configuration", "url=/backup/%5Bfilename%5D",
		"Read cable result", "url=/tmp_result/%5Bfilename%5D status=302",
		"Read LAG 2 members", "url=/switching/lag/trunk_cfg.html?p=2 status=302",
		"http/redirect", "off_origin=false", "off_origin=true",
	} {
		if !strings.Contains(text, expected) {
			t.Errorf("missing %q in %s", expected, text)
		}
	}
	if strings.Contains(text, "fixture-private") || strings.Contains(text, "fixture-user") || strings.Contains(text, "fixture_private_selector") {
		t.Fatalf("private data in debug log: %s", text)
	}
	if strings.Contains(text, "fixture.test") || strings.Contains(text, endpoint) || strings.Contains(text, "peer=") {
		t.Fatalf("debug log repeated the request host or peer:\n%s", text)
	}
	if strings.Contains(text, "method=") {
		t.Fatalf("HTTP method was repeated outside the transport column:\n%s", text)
	}
	t.Logf("Fixture HTTP trace:\n%s", text)
}
