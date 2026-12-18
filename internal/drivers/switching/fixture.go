package switching

import (
	"context"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"

	"github.com/cavanaug/switchctl/internal/drivers/switching/tplinkjetstream"
	"github.com/cavanaug/switchctl/internal/switches"
)

const jetStreamFixtureScheme = "jetstream-fixture"

func isJetStreamFixture(target string) bool {
	scheme, _, ok := strings.Cut(target, "://")
	return ok && strings.EqualFold(scheme, jetStreamFixtureScheme)
}

func jetStreamFixtureDirectory(target string) (string, error) {
	location, err := url.Parse(target)
	if err != nil || !isJetStreamFixture(target) || location.Host != "" || location.User != nil ||
		strings.ContainsAny(target, "?#") || !filepath.IsAbs(location.Path) {
		return "", fmt.Errorf("%w: expected jetstream-fixture:///absolute/directory", switches.ErrInvalidRequest)
	}
	return location.Path, nil
}

func openJetStreamFixture(ctx context.Context, target string) (*switches.Connection, error) {
	directory, err := jetStreamFixtureDirectory(target)
	if err != nil {
		return nil, err
	}
	return tplinkjetstream.OpenFixture(ctx, directory)
}
