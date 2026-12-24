package openwrt

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	"github.com/cavanaug/switchctl/internal/switches"
	"github.com/cavanaug/switchctl/internal/transport/webmgmt"
)

const (
	syslogUCI         = `uci -q -C "" -X show /etc/config/system`
	syslogService     = `ubus call service list '{"name":"log"}'`
	syslogNoDeltas    = `[ ! -s /tmp/.uci/system ] && [ ! -s /var/run/uci/system ]`
	syslogCheckClean  = `pending=$(uci -q changes system) && [ -z "$pending" ] && ` + syslogNoDeltas
	syslogReadCommand = `test -x /etc/init.d/log && test -x /sbin/logread &&
cat /proc/sys/kernel/random/boot_id &&
{ if ` + syslogCheckClean + `; then echo clean; else echo pending; fi; } &&
` + syslogUCI
)

type syslogState struct {
	config   switches.SyslogConfig
	section  string
	defaults switches.SyslogDestination
	boot     string
	digest   [sha256.Size]byte
	clean    bool
}

func (d *device) Syslog(ctx context.Context) (switches.SyslogConfig, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	state, err := d.readSyslog(ctx)
	return state.config, err
}

func (d *device) readSyslog(ctx context.Context) (syslogState, error) {
	text, err := d.session.Read(ctx, "remote syslog configuration", syslogReadCommand)
	if err != nil {
		return syslogState{}, err
	}
	boot, rest, _ := strings.Cut(text, "\n")
	pending, config, ok := strings.Cut(rest, "\n")
	if !ok || boot == "" || pending != "clean" && pending != "pending" {
		return syslogState{}, errors.New("incomplete OpenWrt remote syslog state")
	}
	// Shell command substitution strips trailing newlines in the apply guard.
	config = strings.TrimRight(config, "\n")
	state, err := decodeSyslogUCI(config)
	state.boot, state.digest, state.clean = boot, sha256.Sum256([]byte(config)), pending == "clean"
	return state, err
}

var syslogSectionName = regexp.MustCompile(`^[A-Za-z0-9_]+$`)

func decodeSyslogUCI(text string) (syslogState, error) {
	state := syslogState{config: switches.SyslogConfig{Destinations: []switches.SyslogDestination{}}}
	var names []string
	sections := make(map[string]map[string]string)
	for line := range strings.SplitSeq(text, "\n") {
		key, value, found := strings.Cut(line, "=")
		key, system := strings.CutPrefix(key, "system.")
		if !found || !system {
			continue
		}
		section, option, hasOption := strings.Cut(key, ".")
		if !hasOption && value == "system" {
			if !syslogSectionName.MatchString(section) || sections[section] != nil {
				return syslogState{}, errors.New("invalid OpenWrt system section")
			}
			names = append(names, section)
			sections[section] = make(map[string]string)
			continue
		}
		if sections[section] == nil {
			continue
		}
		switch option {
		case "log_ip", "log_remote", "log_port", "log_proto":
			fields, err := uciFields(value)
			if _, exists := sections[section][option]; exists || err != nil || len(fields) != 1 {
				return syslogState{}, errors.New("invalid OpenWrt remote syslog option")
			}
			sections[section][option] = fields[0]
		}
	}
	if len(names) == 0 {
		return syslogState{}, errors.New("OpenWrt did not report a system configuration")
	}
	for _, name := range names {
		dest, err := openWrtSyslogDestination(sections[name])
		if err != nil {
			return syslogState{}, err
		}
		if dest.Host != "" {
			state.config.Destinations = append(state.config.Destinations, dest)
		}
		if len(names) == 1 {
			state.section, state.defaults, state.config.Enabled = name, dest, dest.Enabled
			state.defaults.Enabled = new(true)
		}
	}
	return state, nil
}

func openWrtSyslogDestination(opts map[string]string) (switches.SyslogDestination, error) {
	// Defaults from the stock /etc/init.d/log validator.
	dest := switches.SyslogDestination{Host: opts["log_ip"], Port: 514, Transport: "udp", Enabled: new(true)}
	if dest.Host != "" && switches.SyslogHostKey(dest.Host) == "" {
		return switches.SyslogDestination{}, errors.New("invalid OpenWrt syslog host")
	}
	if raw := opts["log_port"]; raw != "" {
		port, err := strconv.ParseUint(raw, 10, 16)
		if err != nil || port == 0 {
			return switches.SyslogDestination{}, errors.New("invalid OpenWrt syslog port")
		}
		dest.Port = int(port)
	}
	if proto := opts["log_proto"]; proto != "" {
		if proto != "udp" && proto != "tcp" {
			return switches.SyslogDestination{}, errors.New("invalid OpenWrt syslog transport")
		}
		dest.Transport = proto
	}
	switch opts["log_remote"] {
	case "0", "false", "no", "off", "disabled":
		dest.Enabled = new(false)
	case "", "1", "true", "yes", "on", "enabled":
	default:
		return switches.SyslogDestination{}, errors.New("invalid OpenWrt log_remote setting")
	}
	return dest, nil
}

func (s syslogState) plan(action string, intent switches.SyslogIntent) (switches.Result, error) {
	return intent.Plan(action, s.config, s.defaults)
}

func (d *device) supportsSyslog(ctx context.Context) bool {
	return d.supportsGLMT6000() && !d.verifiedOnly && !webmgmt.VerifiedOnly(ctx)
}

func (d *device) readCleanSyslog(ctx context.Context) (syslogState, error) {
	state, err := d.readSyslog(ctx)
	if err == nil && !state.clean {
		err = fmt.Errorf("%w: OpenWrt has uncommitted system settings", switches.ErrConflict)
	}
	return state, err
}

func (d *device) Mutate(ctx context.Context, request switches.Mutation, apply bool) (switches.Result, error) {
	if request.Resource != "syslog" || !d.supportsSyslog(ctx) {
		return switches.Result{}, switches.ErrUnsupported
	}
	if err := request.Syslog.Validate(request.Action); err != nil {
		return switches.Result{}, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	state, err := d.readCleanSyslog(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	result, err := state.plan(request.Action, *request.Syslog)
	if err != nil || !result.Changed || !apply {
		return result, err
	}
	if err := d.applySyslog(ctx, state, result.After.(switches.SyslogConfig)); err != nil {
		return switches.Result{}, err
	}
	return result, nil
}

// applySyslog runs one native transaction. The caller holds d.mu.
// The saved file and running service are both read while the remote lock is held.
func (d *device) applySyslog(ctx context.Context, state syslogState, after switches.SyslogConfig) error {
	verified := false
	status, err := d.session.RunTransaction(ctx, "syslog apply", state.boot, state.writeScript(after), func(ctx context.Context, status string) {
		if status != "committed" {
			return
		}
		actual, err := d.readSyslog(ctx)
		if err != nil || !actual.clean || actual.boot != state.boot || !reflect.DeepEqual(actual.config, after) {
			return
		}
		// readSyslog reads the exact /etc/config/system used at startup,
		// bypassing UCI overlays. The native transaction also compared the
		// entire committed package to the staged package before reloading.
		runtime, err := d.session.Read(ctx, "syslog service state", syslogService)
		verified = err == nil && syslogServiceMatches(runtime, after)
	})
	switch status {
	case "not_started":
		return err
	case "busy":
		return &switches.ConflictError{Reason: switches.ConflictApplyInProgress, Message: "OpenWrt syslog configuration is locked"}
	case "stale":
		return &switches.ConflictError{Reason: switches.ConflictStateChanged, Message: "OpenWrt system settings changed before apply"}
	}
	if err != nil || !verified {
		return fmt.Errorf("%w: could not verify OpenWrt remote syslog configuration and log service", switches.ErrApplyUncertain)
	}
	return nil
}

func (s syslogState) writeScript(after switches.SyslogConfig) string {
	// Section and host have been validated, and are safe in single quotes.
	var change strings.Builder
	switch {
	case len(after.Destinations) == 0:
		fmt.Fprintf(&change, "stage delete \"$work/system.%s.log_ip\" || exit 1\n", s.section)
	case len(s.config.Destinations) == 0 || s.config.Destinations[0].Host != after.Destinations[0].Host:
		fmt.Fprintf(&change, "stage set \"$work/system.%s.log_ip=%s\" || exit 1\n", s.section, after.Destinations[0].Host)
	}
	if *s.config.Enabled != *after.Enabled {
		fmt.Fprintf(&change, "stage set \"$work/system.%s.log_remote=1\" || exit 1\n", s.section)
	}
	return systemConfigWriteScript(s.digest, change.String(), "/etc/init.d/log reload")
}

// System settings writers share a lock because UCI commits the entire package.
func systemConfigWriteScript(baseline [sha256.Size]byte, delta, reload string) string {
	// Absolute package paths bypass UCI's shared deltas. Stage in the same
	// filesystem as the committed file so installing the result is atomic.
	return fmt.Sprintf(`set +x
umask 077
lock=/var/lock/switchctl-syslog
config=/etc/config/system
mkdir "$lock" 2>/dev/null || { report busy; exit 0; }
work=
trap '[ -z "$work" ] || { rm -f "$work/system" "$work/original"; rmdir "$work"; }; rmdir "$lock"' EXIT
trap 'exit 1' HUP INT TERM
stale() { report stale; exit 0; }
[ -f "$config" ] && [ ! -L "$config" ] && %s || stale
work=$(mktemp -d /etc/config/switchctl-syslog-XXXXXX) || exit 1
cp -p "$config" "$work/original" &&
cp -p "$work/original" "$work/system" || exit 1
stage() { uci -q -C "" "$@"; }
current=$(stage -X show "$work/system") || exit 1
digest=$(printf '%%s' "$current" | sha256sum) || exit 1
[ "${digest%%%% *}" = "%x" ] || stale
%sexpected=$(stage -X show "$work/system") || exit 1
(
  flock -xn 9 || exit 2
  %s && [ ! -L "$config" ] && cmp -s "$work/original" "$config" || exit 2
  mv -f "$work/system" "$config" || exit 1
) 9< "$config"
case "$?" in
  0) ;;
  2) stale;;
  *) exit 1;;
esac
persisted=$(%s) || exit 1
[ "$persisted" = "$expected" ] && %s || exit 1
%s >/dev/null 2>&1 || exit 1
report committed
# Hold the lock until readback finishes.
IFS= read -r result || :
`, syslogCheckClean, baseline, delta, syslogNoDeltas, syslogUCI, syslogNoDeltas, reload)
}

func syslogServiceMatches(text string, expected switches.SyslogConfig) bool {
	var services map[string]struct {
		Instances map[string]struct {
			Running bool
			Command []string
		}
	}
	if json.Unmarshal([]byte(text), &services) != nil {
		return false
	}
	log, ok := services["log"]
	if !ok || !log.Instances["logd"].Running {
		return false
	}
	remote, exists := log.Instances["logremote"]
	if len(expected.Destinations) == 0 {
		return !exists
	}
	dest := expected.Destinations[0]
	args := remote.Command
	// The stock init script supplies -f -h HOSTNAME -r HOST PORT -p PIDFILE
	// in that order, followed by the transport flag and optional -P PREFIX.
	if !remote.Running || len(args) < 9 || args[0] != "/sbin/logread" ||
		args[1] != "-f" || args[2] != "-h" || args[4] != "-r" || args[7] != "-p" {
		return false
	}
	port, err := strconv.ParseUint(args[6], 10, 16)
	udp := len(args) > 9 && args[9] == "-u"
	return err == nil && int(port) == dest.Port && args[5] == dest.Host && udp == (dest.Transport == "udp")
}
