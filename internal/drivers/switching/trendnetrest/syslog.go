package trendnetrest

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"reflect"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const syslogPath = "/api/system/settings/log"

var syslogSeverity = map[string]int{
	"EMERG": 0, "ALERT": 1, "CRIT": 2, "CRITICAL": 2, "ERROR": 3,
	"WARNING": 4, "NOTICE": 5, "INFO": 6, "DEBUG": 7,
}

type syslogRemoteKey struct {
	Host     string `json:"serverIP"`
	Facility string `json:"logFacility"`
}

type nativeSyslogRemote struct {
	syslogRemoteKey
	Port     int    `json:"serverPort"`
	Severity string `json:"remotelogSeverity"`
}

type nativeSyslog struct {
	Enabled *bool                `json:"enable"`
	RAM     string               `json:"ramLogParas"`
	Flash   string               `json:"flashLogParas"`
	Remote  []nativeSyslogRemote `json:"remoteParas"`
}

func (p profile) hasStockSyslog() bool {
	return p.is3102Stock() || p.is3524Stock() || p.is7124Stock()
}

func (d *device) Syslog(ctx context.Context) (switches.SyslogConfig, error) {
	native, err := d.readSyslog(ctx)
	if err != nil {
		return switches.SyslogConfig{}, err
	}
	return native.config()
}

func (d *device) readSyslog(ctx context.Context) (nativeSyslog, error) {
	var reply struct {
		Settings nativeSyslog `json:"LogSettings"`
	}
	err := d.get(ctx, syslogPath, &reply)
	return reply.Settings, err
}

func (s nativeSyslog) config() (switches.SyslogConfig, error) {
	if s.Enabled == nil {
		return switches.SyslogConfig{}, errors.New("missing TRENDnet log service state")
	}
	config := switches.SyslogConfig{Enabled: s.Enabled, Destinations: make([]switches.SyslogDestination, 0, len(s.Remote))}
	seen := make(map[syslogRemoteKey]bool, len(s.Remote))
	for _, row := range s.Remote {
		key := syslogRemoteKey{Host: switches.SyslogHostKey(row.Host), Facility: row.Facility}
		level, known := syslogSeverity[row.Severity]
		if key.Host == "" || row.Port < 1 || row.Port > 65535 || !known || seen[key] || !validSyslogFacility(row.Facility) {
			return switches.SyslogConfig{}, errors.New("invalid TRENDnet remote syslog destination")
		}
		seen[key] = true
		config.Destinations = append(config.Destinations, switches.SyslogDestination{
			Host: row.Host, Port: row.Port, Transport: "udp", Severity: &level,
		})
	}
	return config, nil
}

func validSyslogFacility(facility string) bool {
	return len(facility) == len("local0") && facility[:5] == "local" && facility[5] >= '0' && facility[5] <= '7'
}

func (d *device) mutateSyslog(ctx context.Context, request switches.Mutation, apply bool) (switches.Result, error) {
	if !d.profile.hasStockSyslog() || webmgmt.VerifiedOnly(ctx) {
		return switches.Result{}, switches.ErrUnsupported
	}
	intent := request.Syslog
	if err := intent.Validate(request.Action); err != nil {
		return switches.Result{}, err
	}
	if apply {
		lock, err := lockApply(d.mac)
		if err != nil {
			return switches.Result{}, err
		}
		defer lock.Close()
	}
	if err := d.checkWriteIdentityWithSerial(ctx, d.serial); err != nil {
		return switches.Result{}, err
	}
	native, err := d.readSyslog(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	before, err := native.config()
	if err != nil {
		return switches.Result{}, err
	}
	if request.Action == "create" && !*before.Enabled {
		return switches.Result{}, fmt.Errorf("%w: enable the TRENDnet log service before adding a destination", switches.ErrConflict)
	}
	defaults := switches.SyslogDestination{Port: 514, Transport: "udp", Severity: new(0)}
	if intent.Port != nil {
		defaults.Port = *intent.Port
	}
	result, err := intent.Plan(request.Action, before, defaults)
	if err != nil || !result.Changed {
		return result, err
	}
	if _, ok := syslogSeverity[native.RAM]; !ok {
		return switches.Result{}, errors.New("could not verify TRENDnet RAM logging settings")
	}
	if _, ok := syslogSeverity[native.Flash]; !ok {
		return switches.Result{}, errors.New("could not verify TRENDnet flash logging settings")
	}
	if request.Action == "create" {
		if addr, err := netip.ParseAddr(intent.Host); err == nil && !addr.Is4() {
			return switches.Result{}, fmt.Errorf("%w: TRENDnet remote syslog creation is qualified for IPv4 and DNS", switches.ErrUnsupported)
		}
	}
	if !apply {
		return result, nil
	}
	expectedFacility := "local0"
	if request.Action == "delete" {
		err = d.writeConfig(ctx, http.MethodPost, syslogPath+"/delete_remote", []syslogRemoteKey{native.Remote[0].syslogRemoteKey})
	} else {
		remote := nativeSyslogRemote{
			syslogRemoteKey: syslogRemoteKey{Host: intent.Host, Facility: expectedFacility},
			Port:            defaults.Port, Severity: "EMERG",
		}
		err = d.writeConfig(ctx, http.MethodPost, syslogPath+"/remote", []nativeSyslogRemote{remote})
	}
	if err != nil {
		return switches.Result{}, err
	}
	actual, err := d.readSyslog(ctx)
	if err != nil {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet syslog readback failed: %v", switches.ErrApplyUncertain, err)
	}
	actualConfig, err := actual.config()
	if err != nil || !reflect.DeepEqual(actualConfig, result.After) || actual.RAM != native.RAM || actual.Flash != native.Flash ||
		(request.Action == "create" && actual.Remote[0].Facility != expectedFacility) {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet syslog readback differs", switches.ErrApplyUncertain)
	}
	return result, nil
}
