package lancli

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/drivers/wireless/arubainstant"
	"github.com/cavanaug/lancontrol/internal/inventory"
	"github.com/cavanaug/lancontrol/internal/switchclient"
	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

var arubaUsername = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,63}$`)

func arubaHint(t inventory.Target) bool {
	return strings.EqualFold(t.Vendor, "Aruba") && strings.EqualFold(t.Model, "AP-515")
}

func openAruba(ctx context.Context, target inventory.Target, override string, verifiedOnly bool) (*arubainstant.AP, error) {
	return openArubaWithReconnect(ctx, target, override, verifiedOnly, false)
}

func openArubaWithReconnect(ctx context.Context, target inventory.Target, override string, verifiedOnly, reconnect bool) (*arubainstant.AP, error) {
	host, username := target.Endpoint(override)
	endpoint, err := url.Parse(host)
	if err != nil || endpoint.Scheme != "ssh" || endpoint.Hostname() == "" || endpoint.Opaque != "" || endpoint.Path != "" || endpoint.RawQuery != "" || endpoint.ForceQuery || endpoint.Fragment != "" || strings.ContainsAny(host, "?#") {
		return nil, arubaURIError()
	}
	if endpoint.User != nil {
		if _, hasPassword := endpoint.User.Password(); hasPassword {
			return nil, arubaURIError()
		}
		if username == "" {
			username = endpoint.User.Username()
		}
	}
	if username == "" {
		username = "admin"
	}
	if !arubaUsername.MatchString(username) {
		return nil, arubaURIError()
	}
	port := uint64(22)
	if endpoint.Port() != "" {
		port, err = strconv.ParseUint(endpoint.Port(), 10, 16)
		if err != nil || port == 0 {
			return nil, arubaURIError()
		}
	}
	if reconnect {
		return arubainstant.OpenReconnectable(ctx, endpoint.Hostname(), username, uint16(port), target.Password, verifiedOnly)
	}
	return arubainstant.Open(ctx, endpoint.Hostname(), username, uint16(port), func() (string, error) {
		return target.Password(ctx)
	}, verifiedOnly)
}

func arubaURIError() error {
	return &wireless.Failure{Code: "invalid_request", Message: "Aruba Instant requires a plain SSH URI: ssh://[USER@]HOST[:PORT] without a password"}
}

func arubaWiredAPI(ctx context.Context, config switchclient.Config) (*switches.Connection, func(), error) {
	target, err := inventory.Resolve(config.Host)
	if err != nil {
		return nil, nil, &switches.InvalidRequestError{Message: err.Error()}
	}
	if !arubaHint(target) {
		return nil, nil, nil
	}
	ap, err := openAruba(ctx, target, config.Username, config.VerifiedOnly)
	if err != nil {
		var failure *wireless.Failure
		if errors.As(err, &failure) {
			switch failure.Code {
			case "invalid_request":
				return nil, nil, &switches.InvalidRequestError{Message: failure.Message}
			case "unsupported":
				return nil, nil, &switches.WriteUnavailableError{Message: failure.Message}
			}
		}
		return nil, nil, err
	}
	if connection := ap.WiredConnection(); connection != nil {
		return connection, ap.Close, nil
	}
	ap.Close()
	return nil, nil, &switches.WriteUnavailableError{Message: ap.OperatingModeRestriction()}
}
