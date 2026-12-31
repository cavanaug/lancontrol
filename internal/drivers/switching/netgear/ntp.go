package netgear

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"slices"
	"strconv"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const ntpServersCommand = "time_sntp"
const verifiedNTPBootloader = "1.0.0.1"

func (d *device) verifiedNTPWriter() bool {
	id := d.Identity()
	return id.Model == "GS308T" && id.Firmware == "1.0.5.12" && id.Boot == verifiedNTPBootloader
}

type nativeNTPClockSettings struct {
	Source            *int    `json:"type"`
	Mode              *int    `json:"sntpMode"`
	ClientPort        *int    `json:"sntpPort"`
	BroadcastInterval *int    `json:"broadcastPollInterval"`
	UnicastInterval   *int    `json:"uniPollInterval"`
	UnicastTimeout    *int    `json:"uniPollTimeout"`
	UnicastRetry      *int    `json:"uniPollRetry"`
	TimezoneName      *string `json:"tzName"`
	TimezoneOffset    *int    `json:"tzDiff"`
}

type nativeNTPClock struct {
	nativeNTPClockSettings
	LastUpdate  string `json:"lastUpTime"`
	LastAttempt string `json:"lastAttmTime"`
	Outcome     string `json:"lastAttmSts"`
	Stratum     int    `json:"srvStratum"`
}

type nativeNTPServer struct {
	Host     string `json:"ip"`
	Type     *int   `json:"type"`
	Port     int    `json:"port"`
	Priority int    `json:"pri"`
	Version  int    `json:"ver"`
}

func (d *device) NTP(ctx context.Context) (switches.NTPConfig, error) {
	state, _, err := d.readNTP(ctx)
	return state, err
}

func (d *device) readNTP(ctx context.Context) (switches.NTPConfig, nativeNTPClockSettings, error) {
	var clock nativeNTPClock
	if err := d.get(ctx, "time_time", &clock); err != nil {
		return switches.NTPConfig{}, nativeNTPClockSettings{}, err
	}
	var table struct{ Servers []nativeNTPServer }
	if err := d.get(ctx, ntpServersCommand, &table); err != nil {
		return switches.NTPConfig{}, nativeNTPClockSettings{}, err
	}
	config, err := decodeNTP(clock, table.Servers)
	return config, clock.nativeNTPClockSettings, err
}

func (d *device) ntpDaylightSettings(ctx context.Context) (map[string]json.RawMessage, error) {
	var settings map[string]json.RawMessage
	if err := d.get(ctx, "time_dls", &settings); err != nil {
		return nil, err
	}
	var mode *int
	if json.Unmarshal(settings["type"], &mode) != nil || mode == nil || *mode < 0 || *mode > 4 ||
		settings["offset"] == nil || settings["name"] == nil {
		return nil, fmt.Errorf("incomplete NETGEAR daylight saving settings: %w", errBadJSON)
	}
	delete(settings, "status") // Whether DST is in effect is operational.
	return settings, nil
}

func decodeNTP(clock nativeNTPClock, rows []nativeNTPServer) (switches.NTPConfig, error) {
	if clock.Source == nil || *clock.Source < 0 || *clock.Source > 1 || rows == nil || len(rows) > 3 {
		return switches.NTPConfig{}, fmt.Errorf("incomplete NETGEAR SNTP configuration: %w", errBadJSON)
	}
	config := switches.NTPConfig{Mode: "local", Servers: make([]switches.NTPServer, 0, len(rows))}
	if *clock.Source == 1 {
		if clock.Mode == nil || *clock.Mode < 0 || *clock.Mode > 1 {
			return switches.NTPConfig{}, fmt.Errorf("unknown NETGEAR SNTP mode: %w", errBadJSON)
		}
		config.Mode = "unicast"
		if clock.UnicastInterval != nil && *clock.UnicastInterval >= 6 && *clock.UnicastInterval <= 10 {
			config.PollIntervalSeconds = 1 << *clock.UnicastInterval
		}
		if *clock.Mode == 1 {
			config.Mode = "broadcast"
			if clock.BroadcastInterval == nil || *clock.BroadcastInterval < 6 || *clock.BroadcastInterval > 10 {
				return switches.NTPConfig{}, fmt.Errorf("invalid NETGEAR poll interval: %w", errBadJSON)
			}
			config.PollIntervalSeconds = 1 << *clock.BroadcastInterval
		}
		status := &switches.NTPStatus{LastUpdate: clock.LastUpdate, LastAttempt: clock.LastAttempt, LastAttemptStatus: clock.Outcome}
		if clock.Stratum >= 1 && clock.Stratum <= 16 {
			status.Stratum = clock.Stratum
		}
		config.Status = status
	}
	seen := make(map[string]bool)
	var priorities [4]bool
	for _, row := range rows {
		key := switches.NTPHostKey(row.Host)
		if key == "" || seen[key] || row.Type == nil || *row.Type != syslogHostType(row.Host) ||
			row.Port < 1 || row.Port > 65535 || row.Priority < 1 || row.Priority > 3 ||
			priorities[row.Priority] || row.Version < 1 || row.Version > 4 {
			return switches.NTPConfig{}, fmt.Errorf("invalid NETGEAR SNTP server row: %w", errBadJSON)
		}
		seen[key], priorities[row.Priority] = true, true
		config.Servers = append(config.Servers, switches.NTPServer{
			Host: row.Host, Port: row.Port, Priority: row.Priority, Version: row.Version,
		})
	}
	slices.SortStableFunc(config.Servers, switches.CompareNTPPriority)
	return config, nil
}

func (d *device) MutateNTP(ctx context.Context, intent switches.NTPIntent, apply bool) (switches.Result, error) {
	verifiedOnly := d.verifiedOnly || webmgmt.VerifiedOnly(ctx)
	if verifiedOnly && !d.verifiedNTPWriter() {
		return switches.Result{}, switches.NTPUnqualified()
	}
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	return d.withConfigurationSession(ctx, apply, func(token string) (switches.Result, error) {
		if apply && verifiedOnly {
			id, err := d.readIdentity(ctx)
			if err != nil {
				return switches.Result{}, err
			}
			if id.Boot != verifiedNTPBootloader {
				return switches.Result{}, switches.NTPUnqualified()
			}
		}
		before, clock, err := d.readNTP(ctx)
		if err != nil {
			return switches.Result{}, err
		}
		result, desiredClock, command, form, err := planNETGEARNTP(before, clock, intent)
		if err != nil || !result.Changed {
			return result, err
		}
		if !validFormToken(token) {
			return switches.Result{}, switches.NTPPrerequisite("The NETGEAR interface did not provide an SNTP form token.")
		}
		if clock.Mode == nil || clock.ClientPort == nil || clock.BroadcastInterval == nil ||
			clock.TimezoneName == nil || clock.TimezoneOffset == nil {
			return switches.Result{}, switches.NTPPrerequisite("The NETGEAR interface did not report complete global time settings.")
		}
		daylight, err := d.ntpDaylightSettings(ctx)
		if errors.Is(err, errBadJSON) {
			return switches.Result{}, switches.NTPPrerequisite("The NETGEAR interface did not report complete daylight-saving settings.")
		}
		if err != nil {
			return switches.Result{}, err
		}
		if !apply {
			return result, nil
		}
		after := result.After.(switches.NTPConfig)
		if form == nil {
			return switches.Result{}, fmt.Errorf("%w: NETGEAR SNTP server disappeared", switches.ErrConflict)
		}
		if err := ctx.Err(); err != nil {
			return switches.Result{}, err
		}
		var ack struct{ Status string }
		writeErr := d.postForm(ctx, command, form.Encode(), token, &ack)
		actual, actualClock, readErr := d.readNTP(ctx)
		actualDaylight, daylightErr := d.ntpDaylightSettings(ctx)
		if writeErr != nil || ack.Status != "ok" || readErr != nil || daylightErr != nil ||
			!reflect.DeepEqual(daylight, actualDaylight) ||
			!reflect.DeepEqual(desiredClock, actualClock) || !actual.SameConfiguration(after) {
			return switches.Result{}, fmt.Errorf("%w: could not verify NETGEAR SNTP changes and preserved time settings", switches.ErrApplyUncertain)
		}
		return result, nil
	})
}

func planNETGEARNTP(before switches.NTPConfig, clock nativeNTPClockSettings, intent switches.NTPIntent) (switches.Result, nativeNTPClockSettings, string, url.Values, error) {
	if intent.Mode == "" {
		result, err := intent.PlanPrioritizedNTP(before)
		if err != nil || !result.Changed {
			return result, clock, "", nil, err
		}
		command, form := netgearNTPForm(intent, before, result.After.(switches.NTPConfig))
		return result, clock, command, form, nil
	}
	if len(intent.Servers) != 0 {
		return switches.Result{}, clock, "", nil, switches.NTPPrerequisite("Configure NETGEAR SNTP peers before activating SNTP.")
	}
	result, err := intent.PlanActivation(before, len(before.Servers) != 0 && before.Servers[0].Priority == 1)
	if err != nil || !result.Changed {
		return result, clock, "", nil, err
	}
	if before.Mode == "local" && clock.UnicastInterval == nil && clock.UnicastTimeout == nil && clock.UnicastRetry == nil {
		// GS308T omits all three unicast settings in Local Time. Its
		// stock SNTP form requires them; use the documented defaults.
		clock.UnicastInterval, clock.UnicastTimeout, clock.UnicastRetry = new(6), new(5), new(1)
	}
	form, err := clock.unicastForm()
	if err != nil {
		return switches.Result{}, clock, "", nil, err
	}
	clock.Source, clock.Mode = new(1), new(0)
	after := result.After.(switches.NTPConfig)
	after.PollIntervalSeconds = 1 << *clock.UnicastInterval
	result.After = after
	return result, clock, "time_time", form, nil
}

func (clock nativeNTPClockSettings) unicastForm() (url.Values, error) {
	if clock.ClientPort == nil || clock.BroadcastInterval == nil || clock.TimezoneName == nil ||
		clock.TimezoneOffset == nil || clock.UnicastInterval == nil || clock.UnicastTimeout == nil || clock.UnicastRetry == nil {
		return nil, switches.NTPPrerequisite("The NETGEAR clock form did not report the existing SNTP port, timezone, or polling settings; activate SNTP in the native UI.")
	}
	hours, minutes := *clock.TimezoneOffset/60, *clock.TimezoneOffset%60
	if *clock.UnicastInterval < 6 || *clock.UnicastInterval > 10 ||
		*clock.BroadcastInterval < 6 || *clock.BroadcastInterval > 10 ||
		*clock.UnicastTimeout < 1 || *clock.UnicastTimeout > 30 || *clock.UnicastRetry < 0 || *clock.UnicastRetry > 10 ||
		hours < -12 || hours > 13 || hours == 0 && minutes < 0 ||
		*clock.ClientPort < 0 || *clock.ClientPort > 65535 ||
		*clock.ClientPort != 0 && *clock.ClientPort != 123 && *clock.ClientPort < 1025 {
		return nil, switches.NTPPrerequisite("The NETGEAR clock settings cannot be preserved by the stock SNTP form.")
	}
	if minutes < 0 {
		minutes = -minutes
	}
	return url.Values{
		"type": {"1"}, "sntpMode": {"0"}, "sntpPort": {strconv.Itoa(*clock.ClientPort)},
		"tzName": {*clock.TimezoneName}, "tzHours": {strconv.Itoa(hours)}, "tzMin": {strconv.Itoa(minutes)},
		"uniPollInterval": {strconv.Itoa(*clock.UnicastInterval)}, "uniPollTimeout": {strconv.Itoa(*clock.UnicastTimeout)},
		"uniPollRetry": {strconv.Itoa(*clock.UnicastRetry)}, "broadcastPollInterval": {strconv.Itoa(*clock.BroadcastInterval)},
	}, nil
}

func netgearNTPForm(intent switches.NTPIntent, before, after switches.NTPConfig) (string, url.Values) {
	if intent.Add != nil {
		for _, server := range after.Servers {
			if switches.NTPHostKey(server.Host) == switches.NTPHostKey(intent.Add.Host) {
				return ntpServersCommand + "Add", url.Values{
					"type": {strconv.Itoa(syslogHostType(server.Host))}, "ip": {server.Host}, "port": {strconv.Itoa(server.Port)},
					"pri": {strconv.Itoa(server.Priority)}, "ver": {strconv.Itoa(server.Version)},
				}
			}
		}
	} else {
		for _, server := range before.Servers {
			if switches.NTPHostKey(server.Host) == switches.NTPHostKey(intent.Remove) {
				return ntpServersCommand + "Del", url.Values{"selEntry": {strconv.Itoa(server.Priority)}}
			}
		}
	}
	return "", nil
}
