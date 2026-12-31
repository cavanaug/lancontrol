package netgear

import (
	"context"
	"fmt"
	"net/netip"
	"net/url"
	"reflect"
	"strconv"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const syslogCommand = "log_remote"

type syslogPortRange struct {
	Min int `json:"udp_min"`
	Max int `json:"udp_max"`
}

func (d *device) Syslog(ctx context.Context) (switches.SyslogConfig, error) {
	config, _, err := d.readSyslog(ctx)
	return config, err
}

func (d *device) readSyslog(ctx context.Context) (switches.SyslogConfig, syslogPortRange, error) {
	var native struct {
		syslogPortRange
		State *int
		Hosts []struct {
			Host string
			Type *int
			Port int
			Sev  *int
		}
	}
	if err := d.get(ctx, syslogCommand, &native); err != nil {
		return switches.SyslogConfig{}, syslogPortRange{}, err
	}
	if native.State == nil || *native.State < 0 || *native.State > 1 || native.Hosts == nil {
		return switches.SyslogConfig{}, syslogPortRange{}, fmt.Errorf("incomplete NETGEAR remote syslog state: %w", errBadJSON)
	}
	config := switches.SyslogConfig{
		Enabled: new(*native.State == 1), Destinations: make([]switches.SyslogDestination, 0, len(native.Hosts)),
	}
	for _, row := range native.Hosts {
		if row.Type == nil || *row.Type != syslogHostType(row.Host) || switches.SyslogHostKey(row.Host) == "" ||
			row.Port < 1 || row.Port > 65535 || row.Sev == nil || *row.Sev < 0 || *row.Sev > 7 {
			return switches.SyslogConfig{}, syslogPortRange{}, fmt.Errorf("invalid NETGEAR remote syslog destination: %w", errBadJSON)
		}
		config.Destinations = append(config.Destinations, switches.SyslogDestination{
			Host: row.Host, Port: row.Port, Transport: "udp", Severity: row.Sev,
		})
	}
	return config, native.syslogPortRange, nil
}

func syslogHostType(host string) int {
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return 2 // DNS
	}
	if addr.Is4() {
		return 0
	}
	return 1
}

func (d *device) mutateSyslog(ctx context.Context, request switches.Mutation, apply bool) (switches.Result, error) {
	if d.verifiedOnly || webmgmt.VerifiedOnly(ctx) {
		return switches.Result{}, switches.ErrUnsupported
	}
	intent := request.Syslog
	if err := intent.Validate(request.Action); err != nil {
		return switches.Result{}, err
	}
	return d.withConfigurationSession(ctx, apply, func(token string) (switches.Result, error) {
		before, ports, err := d.readSyslog(ctx)
		if err != nil {
			return switches.Result{}, err
		}
		if request.Action == "create" && !*before.Enabled {
			return switches.Result{}, fmt.Errorf("%w: enable NETGEAR remote syslog forwarding in the web UI before adding a destination", switches.ErrConflict)
		}
		// Omit fields not requested; the stock handler defaults to UDP 514 and Critical.
		defaults := switches.SyslogDestination{Port: 514, Transport: "udp", Severity: new(2)}
		if intent.Port != nil && len(before.Destinations) == 0 {
			if ports.Min < 1 || ports.Max > 65535 || ports.Min > ports.Max ||
				*intent.Port < ports.Min || *intent.Port > ports.Max {
				return switches.Result{}, fmt.Errorf("%w: NETGEAR did not report support for the requested syslog port", switches.ErrUnsupported)
			}
			defaults.Port = *intent.Port
		}
		result, err := intent.Plan(request.Action, before, defaults)
		if err != nil || !result.Changed {
			return result, err
		}
		after := result.After.(switches.SyslogConfig)
		adding := len(before.Destinations) == 0
		if adding && syslogHostType(intent.Host) == 1 {
			return switches.Result{}, fmt.Errorf("%w: NETGEAR remote syslog addition is qualified for IPv4 and DNS", switches.ErrUnsupported)
		}
		if !validFormToken(token) {
			return switches.Result{}, fmt.Errorf("%w: NETGEAR did not issue a syslog form token", switches.ErrConflict)
		}
		if !apply {
			return result, nil
		}
		if err := ctx.Err(); err != nil {
			return switches.Result{}, err
		}
		if request.Action == "delete" {
			form := url.Values{"selEntry": {before.Destinations[0].Host}}
			err = d.writeSyslog(ctx, syslogCommand+"Del", token, form, after)
		} else {
			typeValue := "2"
			if syslogHostType(intent.Host) == 0 {
				typeValue = "0"
			}
			form := url.Values{"host": {intent.Host}, "type": {typeValue}}
			if intent.Port != nil {
				form.Set("port", strconv.Itoa(*intent.Port))
			}
			err = d.writeSyslog(ctx, syslogCommand+"Add", token, form, after)
		}
		if err != nil {
			return switches.Result{}, err
		}
		return result, nil
	})
}

func (d *device) writeSyslog(ctx context.Context, command, token string, form url.Values, expected switches.SyslogConfig) error {
	var ack struct{ Status string }
	writeErr := d.postForm(ctx, command, form.Encode(), token, &ack)
	actual, readErr := d.Syslog(ctx)
	if writeErr != nil || ack.Status != "ok" || readErr != nil || !reflect.DeepEqual(actual, expected) {
		return fmt.Errorf("%w: could not verify NETGEAR remote syslog after %s", switches.ErrApplyUncertain, command)
	}
	return nil
}
