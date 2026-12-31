package netgearhtml

import (
	"context"
	"errors"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const (
	ntpGlobalPath  = "/sntpGlobalConfiguration.html"
	ntpServersPath = "/sntpServerConfiguration.html"
)

var ntpServerField = regexp.MustCompile(`^(1\.[0-9]+\.[0-9]+\.v_1_3_)2$`)

func (d *device) NTP(ctx context.Context) (switches.NTPConfig, error) {
	global, err := d.page(ctx, "Read NTP", ntpGlobalPath, loginPath, nil)
	if err != nil {
		return switches.NTPConfig{}, err
	}
	servers, err := d.page(ctx, "List NTP servers", ntpServersPath, loginPath, nil)
	if err != nil {
		return switches.NTPConfig{}, err
	}
	return decodeNTP(global, servers)
}

func decodeNTP(globalPage, serversPage *goquery.Document) (switches.NTPConfig, error) {
	global := globalPage.Find(`form[action="` + ntpGlobalPath + `/a1"]`)
	servers := serversPage.Find(`form[action="` + ntpServersPath + `/a1"]`)
	if !isPostForm(global) || !isPostForm(servers) {
		return switches.NTPConfig{}, errors.New("missing NETGEAR SNTP configuration form")
	}
	state := switches.NTPConfig{Servers: []switches.NTPServer{}}
	source, _ := xuiInput(global, "v_5_1_1")
	switch source {
	case "Local":
		state.Mode = "local"
	case "Sntp":
		mode, _ := xuiInput(global, "v_1_1_1")
		switch mode {
		case "Disabled", "Broadcast", "Unicast":
			state.Mode = strings.ToLower(mode)
		default:
			return switches.NTPConfig{}, errors.New("unknown NETGEAR SNTP client mode")
		}
		if mode != "Disabled" {
			field := "v_1_3_1"
			if mode == "Broadcast" {
				field = "v_1_4_1"
			}
			exponent, ok := ntpFormNumber(global, field, 6, 10)
			if !ok {
				return switches.NTPConfig{}, errors.New("invalid NETGEAR SNTP polling interval")
			}
			state.PollIntervalSeconds = 1 << exponent
			state.Status = netgearNTPStatus(global)
		}
	default:
		return switches.NTPConfig{}, errors.New("unknown NETGEAR clock source")
	}

	seen := make(map[string]bool)
	for _, field := range servers.Find(`input[type=hidden]`).EachIter() {
		name, _ := field.Attr("name")
		match := ntpServerField.FindStringSubmatch(name)
		if match == nil {
			continue
		}
		prefix := match[1]
		host, unique := xuiInput(servers, name)
		kind, _ := xuiInput(servers, prefix+"1")
		address, ipErr := netip.ParseAddr(host)
		validType := kind == "IPv4" && ipErr == nil && address.Is4() ||
			kind == "IPv6" && ipErr == nil && address.Is6() ||
			kind == "DNS" && ipErr != nil
		key := switches.NTPHostKey(host)
		port, portOK := ntpFormNumber(servers, prefix+"3", 1, 65535)
		priority, priorityOK := ntpFormNumber(servers, prefix+"4", 1, 3)
		version, versionOK := ntpFormNumber(servers, prefix+"5", 1, 4)
		if !unique || !validType || key == "" || seen[key] || !portOK || !priorityOK || !versionOK {
			return switches.NTPConfig{}, errors.New("invalid NETGEAR SNTP server row")
		}
		seen[key] = true
		state.Servers = append(state.Servers, switches.NTPServer{Host: host, Port: port, Priority: priority, Version: version})
	}
	if len(state.Servers) > 3 {
		return switches.NTPConfig{}, errors.New("invalid NETGEAR SNTP server count")
	}
	if count, ok := ntpFormNumber(global, "v_4_12_1", 0, 3); !ok || count != len(state.Servers) {
		return switches.NTPConfig{}, errors.New("NETGEAR SNTP server count does not match its table")
	}
	slices.SortStableFunc(state.Servers, switches.CompareNTPPriority)
	return state, nil
}

func ntpFormNumber(form *goquery.Selection, name string, minValue, maxValue int) (int, bool) {
	value, ok := xuiInput(form, name)
	number, err := strconv.Atoi(value)
	return number, ok && err == nil && number >= minValue && number <= maxValue
}

func netgearNTPStatus(form *goquery.Selection) *switches.NTPStatus {
	lastUpdate, _ := xuiInput(form, "v_4_3_1")
	lastAttempt, _ := xuiInput(form, "v_4_4_1")
	outcome, _ := xuiInput(form, "v_4_5_1")
	if lastUpdate == "" && lastAttempt == "" && outcome == "" {
		return nil
	}
	status := &switches.NTPStatus{LastUpdate: lastUpdate, LastAttempt: lastAttempt, LastAttemptStatus: outcome}
	if host, _ := xuiInput(form, "v_4_6_1"); switches.NTPHostKey(host) != "" && host != "0.0.0.0" {
		status.Server = host
	}
	if stratum, ok := ntpFormNumber(form, "v_4_8_1", 1, 16); ok {
		status.Stratum = stratum
	}
	return status
}
