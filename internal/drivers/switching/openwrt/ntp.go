package openwrt

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/cavanaug/switchctl/internal/switches"
	"github.com/cavanaug/switchctl/internal/transport/webmgmt"
)

const ntpReadCommand = `test -x /etc/init.d/sysntpd && test -x /usr/sbin/ntpd &&
sha256sum /etc/init.d/sysntpd &&
cat /proc/sys/kernel/random/boot_id &&
{ if ` + syslogCheckClean + `; then echo clean; else echo pending; fi; } &&
` + syslogUCI

const ntpRuntimeCommand = `ubus call service list '{"name":"sysntpd"}'`

const ntpInitDigest = "f4ae98536711bbaf5cd1e8de5154d1e654ebf88af6cc07d003119b0571745c0d"

type openWrtNTPState struct {
	config         switches.NTPConfig
	serve, useDHCP bool
	boot           string
	digest         [sha256.Size]byte
	clean          bool
}

func matchesNTPProfile(id switches.Identity) bool {
	return matchesGLMT6000Stock(id) || matchesGLMT6000(id) && id.Firmware == "25.12.7 r33553-be3d18fc70"
}

func (d *device) supportsNTP(ctx context.Context) bool {
	if !matchesNTPProfile(d.identity) {
		return false
	}
	_, err := d.readNTP(ctx)
	return err == nil
}

func (d *device) NTP(ctx context.Context) (switches.NTPConfig, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	state, err := d.readNTP(ctx)
	return state.config, err
}

func (d *device) readNTP(ctx context.Context) (openWrtNTPState, error) {
	text, err := d.session.Read(ctx, "NTP configuration", ntpReadCommand)
	if err != nil {
		return openWrtNTPState{}, err
	}
	fingerprint, rest, _ := strings.Cut(text, "\n")
	if hash, _, ok := strings.Cut(fingerprint, " "); !ok || hash != ntpInitDigest {
		return openWrtNTPState{}, fmt.Errorf("%w: unknown OpenWrt sysntpd init script", switches.ErrUnsupported)
	}
	boot, rest, _ := strings.Cut(rest, "\n")
	pending, configuration, ok := strings.Cut(rest, "\n")
	if !ok || !kernelBootID.MatchString(boot) || pending != "clean" && pending != "pending" {
		return openWrtNTPState{}, errors.New("incomplete OpenWrt NTP configuration")
	}
	configuration = strings.TrimRight(configuration, "\n")
	state, err := decodeOpenWrtNTP(configuration)
	state.boot, state.digest, state.clean = boot, sha256.Sum256([]byte(configuration)), pending == "clean"
	return state, err
}

func decodeOpenWrtNTP(text string) (openWrtNTPState, error) {
	state := openWrtNTPState{config: switches.NTPConfig{Mode: "unicast", Servers: []switches.NTPServer{}}, useDHCP: true}
	var found bool
	seen := make(map[string]bool)
	for line := range strings.SplitSeq(text, "\n") {
		key, value, ok := strings.Cut(line, "=")
		if !ok || !strings.HasPrefix(key, "system.ntp") {
			continue
		}
		switch key {
		case "system.ntp":
			found = value == "timeserver"
		case "system.ntp.server":
			hosts, err := uciFields(value)
			if err != nil {
				return openWrtNTPState{}, err
			}
			for _, host := range hosts {
				key := switches.NTPHostKey(host)
				if key == "" || seen[key] {
					return openWrtNTPState{}, errors.New("invalid OpenWrt NTP server list")
				}
				seen[key] = true
				state.config.Servers = append(state.config.Servers, switches.NTPServer{Host: host})
			}
		case "system.ntp.enabled", "system.ntp.enable_server", "system.ntp.use_dhcp":
			value, err := uciFields(value)
			if err != nil || len(value) != 1 {
				return openWrtNTPState{}, errors.New("invalid OpenWrt NTP option")
			}
			enabled, valid := ntpUCIBool(value[0])
			if !valid {
				return openWrtNTPState{}, errors.New("invalid OpenWrt NTP option")
			}
			switch key {
			case "system.ntp.enabled":
				if !enabled {
					state.config.Mode = "disabled"
				}
			case "system.ntp.enable_server":
				state.serve = enabled
			case "system.ntp.use_dhcp":
				state.useDHCP = enabled
			}
		}
	}
	if !found {
		return openWrtNTPState{}, fmt.Errorf("%w: OpenWrt stock timeserver section is absent", switches.ErrUnsupported)
	}
	return state, nil
}

func ntpUCIBool(value string) (bool, bool) {
	switch value {
	case "1", "true", "yes", "on":
		return true, true
	case "0", "false", "no", "off":
		return false, true
	default:
		return false, false
	}
}

func (d *device) MutateNTP(ctx context.Context, intent switches.NTPIntent, apply bool) (switches.Result, error) {
	if !matchesNTPProfile(d.identity) || webmgmt.VerifiedOnly(ctx) {
		return switches.Result{}, switches.NTPUnqualified()
	}
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	if server := intent.Add; server != nil && (server.Role != "" || server.Port != 0 || server.Priority != 0 || server.Version != 0) {
		return switches.Result{}, switches.ErrUnsupported
	}
	if len(intent.Servers) != 0 {
		return switches.Result{}, switches.NTPPrerequisite("Configure the OpenWrt NTP peers before enabling the UCI timeserver section.")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	before, err := d.readNTP(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if !before.clean {
		return switches.Result{}, fmt.Errorf("%w: OpenWrt has uncommitted system settings", switches.ErrConflict)
	}
	var result switches.Result
	if intent.Mode != "" {
		result, err = intent.PlanActivation(before.config, len(before.config.Servers) != 0)
	} else {
		result, err = intent.Plan(before.config, switches.NTPServer{}, 0)
	}
	if err != nil || !result.Changed {
		return result, err
	}
	after := result.After.(switches.NTPConfig)
	if after.Mode == "unicast" && len(after.Servers) == 0 && !before.serve {
		return switches.Result{}, fmt.Errorf("%w: cannot remove the final configured server while SNTP is enabled", switches.ErrConflict)
	}
	if !apply {
		return result, nil
	}
	verified := false
	status, txErr := d.session.RunTransaction(ctx, "NTP apply", before.boot, before.writeScript(intent), func(ctx context.Context, status string) {
		if status != "committed" {
			return
		}
		actual, err := d.readNTP(ctx)
		if err != nil || !actual.clean || actual.boot != before.boot || !actual.config.SameConfiguration(after) ||
			actual.serve != before.serve || actual.useDHCP != before.useDHCP {
			return
		}
		runtime, err := d.session.Read(ctx, "NTP service state", ntpRuntimeCommand)
		verified = err == nil && ntpRuntimeMatches(runtime, actual)
	})
	switch status {
	case "not_started":
		return switches.Result{}, txErr
	case "busy", "stale":
		return switches.Result{}, fmt.Errorf("%w: OpenWrt system settings are locked or changed", switches.ErrConflict)
	}
	if txErr != nil || !verified {
		return switches.Result{}, fmt.Errorf("%w: could not verify OpenWrt NTP configuration and running service", switches.ErrApplyUncertain)
	}
	return result, nil
}

func (state openWrtNTPState) writeScript(intent switches.NTPIntent) string {
	const reload = "/etc/init.d/sysntpd reload"
	if intent.Mode != "" {
		return systemConfigWriteScript(state.digest, "stage set \"$work/system.ntp.enabled=1\" || exit 1\n", reload)
	}
	operation, host := "add_list", ""
	if intent.Add != nil {
		host = intent.Add.Host
	} else {
		operation = "del_list"
		for _, server := range state.config.Servers {
			if switches.NTPHostKey(server.Host) == switches.NTPHostKey(intent.Remove) {
				host = server.Host
				break
			}
		}
	}
	// NTPHostKey admits only DNS names and unscoped numeric addresses.
	delta := fmt.Sprintf("stage %s \"$work/system.ntp.server=%s\" || exit 1\n", operation, host)
	return systemConfigWriteScript(state.digest, delta, reload)
}

func ntpRuntimeMatches(text string, state openWrtNTPState) bool {
	var services map[string]struct {
		Instances map[string]struct {
			Running bool
			Command []string
		}
	}
	if err := json.Unmarshal([]byte(text), &services); err != nil || services == nil {
		return false
	}
	var running int
	for _, instance := range services["sysntpd"].Instances {
		if !instance.Running {
			continue
		}
		running++
		if len(instance.Command) < 3 || instance.Command[0] != "/usr/sbin/ntpd" ||
			slices.Contains(instance.Command, "-l") != state.serve {
			return false
		}
		var peers []string
		for i := 1; i+1 < len(instance.Command); i++ {
			if instance.Command[i] == "-p" {
				peers = append(peers, instance.Command[i+1])
			}
		}
		if len(peers) < len(state.config.Servers) || !state.useDHCP && len(peers) != len(state.config.Servers) {
			return false
		}
		for i, server := range state.config.Servers {
			if switches.NTPHostKey(server.Host) != switches.NTPHostKey(peers[i]) {
				return false
			}
		}
	}
	if state.config.Mode == "disabled" {
		return running == 0
	}
	return running == 1
}
