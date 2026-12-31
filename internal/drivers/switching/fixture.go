package switching

import (
	"context"
	"fmt"
	"net/url"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/cavanaug/lancontrol/internal/drivers/switching/tplinkjetstream"
	"github.com/cavanaug/lancontrol/internal/switches"
)

const jetStreamFixtureScheme = "jetstream-fixture"

func isJetStreamFixture(target string) bool {
	scheme, _, ok := strings.Cut(target, "://")
	return ok && strings.EqualFold(scheme, jetStreamFixtureScheme)
}

func jetStreamFixtureDirectory(target string) (string, error) {
	location, err := url.Parse(target)
	invalid := fmt.Errorf("%w: expected jetstream-fixture:///absolute/directory", switches.ErrInvalidRequest)
	if err != nil || !isJetStreamFixture(target) || location.Host != "" || location.User != nil ||
		strings.ContainsAny(target, "?#") {
		return "", invalid
	}
	directory := location.Path
	if runtime.GOOS == "windows" {
		// A drive-qualified URL starts with /C:/. Only local drive paths are
		// allowed; a UNC path can specify a server even with an empty URL host.
		directory = filepath.FromSlash(strings.TrimPrefix(directory, "/"))
		volume := filepath.VolumeName(directory)
		if len(volume) != 2 || volume[1] != ':' {
			return "", invalid
		}
	}
	if !filepath.IsAbs(directory) {
		return "", invalid
	}
	return directory, nil
}

func openJetStreamFixture(ctx context.Context, target string) (*switches.Connection, error) {
	directory, err := jetStreamFixtureDirectory(target)
	if err != nil {
		return nil, err
	}
	return tplinkjetstream.OpenFixture(ctx, directory)
}
