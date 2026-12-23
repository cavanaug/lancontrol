package firmware

import (
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
)

type catalogTransport func(*http.Request) (*http.Response, error)

func (f catalogTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func TestFirmwareCatalogSeparatesCompatibleReleasesBySeries(t *testing.T) {
	const target = "mediatek/filogic"
	const pathPrefix = "/releases/"
	const profilesPath = "/targets/" + target + "/profiles.json"
	const board = "glinet,gl-mt6000"
	profiles := func(version, supported string) string {
		return `{"version_number":"` + version + `","version_code":"r33553-be3d18fc70","target":"` + target +
			`","linux_kernel":{"version":"6.12.122"},"profiles":{"native-profile":{"supported_devices":["` + supported + `"]}}}`
	}
	responses := map[string]string{
		"/.versions.json":                      `{"versions_list":["25.12.7","25.12.10","25.12.6","26.06.1","26.06.2","27.02.0-rc1","24.10.8"]}`,
		pathPrefix + "25.12.10" + profilesPath: profiles("25.12.10", "another-board"),
		pathPrefix + "25.12.7" + profilesPath:  profiles("25.12.7", board),
		pathPrefix + "26.06.1" + profilesPath:  profiles("26.06.1", board),
	}
	var requested []string
	catalog := firmwareCatalog{client: &http.Client{Transport: catalogTransport(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet || req.URL.Scheme != "https" || req.URL.Host != "downloads.openwrt.org" || req.URL.RawQuery != "" {
			t.Errorf("unexpected catalog request: %s %s", req.Method, req.URL)
		}
		requested = append(requested, req.URL.Path)
		body, found := responses[req.URL.Path]
		status := http.StatusOK
		if !found {
			status = http.StatusNotFound
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}}
	latest, newer, err := catalog.available(t.Context(), "25.12.6", target, board)
	wantLatest := ImageBuild{Version: "25.12.7", Revision: "r33553-be3d18fc70", Kernel: "6.12.122"}
	wantNewer := ImageBuild{Version: "26.06.1", Revision: "r33553-be3d18fc70", Kernel: "6.12.122"}
	if err != nil || latest != wantLatest || newer != wantNewer {
		t.Fatalf("release candidates = %+v and %+v, %v", latest, newer, err)
	}
	want := []string{"/.versions.json", pathPrefix + "25.12.10" + profilesPath, pathPrefix + "25.12.7" + profilesPath,
		pathPrefix + "26.06.2" + profilesPath, pathPrefix + "26.06.1" + profilesPath}
	if !slices.Equal(requested, want) {
		t.Fatalf("catalog requests = %q, want %q", requested, want)
	}
}

func TestFirmwareCatalogRejectsInvalidMetadata(t *testing.T) {
	catalog := firmwareCatalog{client: &http.Client{Transport: catalogTransport(func(req *http.Request) (*http.Response, error) {
		body := `{"versions_list":["25.12.7"]}`
		if req.URL.Path != "/.versions.json" {
			body = `{"version_number":"25.12.8","target":"mediatek/filogic","profiles":{}}`
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}}
	if _, _, err := catalog.available(t.Context(), "25.12.6", "mediatek/filogic", "glinet,gl-mt6000"); err == nil {
		t.Fatal("catalog accepted board profiles for the wrong release")
	}
}
