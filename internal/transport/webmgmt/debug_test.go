package webmgmt

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/cavanaug/switchctl/internal/debuglog"
)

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
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	res, err = client.Get(server.URL + "/backup/fixture-private-filename.cfg")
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
		"POST http://fixture.test/cgi/set.cgi?cmd=time_sntp status=302", "GET  " + server.URL + "/backup/%5Bfilename%5D",
		"phase=tcp", "redirect", "off_origin=false", "off_origin=true",
	} {
		if !strings.Contains(text, expected) {
			t.Errorf("missing %q in %s", expected, text)
		}
	}
	if strings.Contains(text, "fixture-private") || strings.Contains(text, "fixture-user") {
		t.Fatalf("private data in debug log: %s", text)
	}
}
