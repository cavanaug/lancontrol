package openwrt

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/cavanaug/switchctl/internal/switches"
)

const (
	luciSessionTimeRead  = `uci -q get luci.sauth.sessiontime`
	luciStateReadCommand = `if [ -f /etc/config/luci ] && [ ! -L /etc/config/luci ]; then
  sha256sum /etc/config/luci | awk '{print $1}'
else
  printf 'missing\n'
fi
printf -- '---BOOT---\n'
cat /proc/sys/kernel/random/boot_id 2>/dev/null || true
printf -- '---CHANGES---\n'
uci changes luci 2>/dev/null || true
printf -- '---TIMEOUT---\n'
uci -q get luci.sauth.sessiontime 2>/dev/null || true`
	minOpenWrtTimeoutMin = 1
	maxOpenWrtTimeoutMin = 86400
)

type luciTimeoutState struct {
	config switches.ManagementWeb
	digest [sha256.Size]byte
	boot   string
	clean  bool
}

func decodeLuCISessionTimeout(text string) (switches.ManagementWeb, error) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return switches.ManagementWeb{}, switches.ErrUnsupported
	}
	secs, err := strconv.Atoi(trimmed)
	if err != nil || secs <= 0 || secs%60 != 0 {
		return switches.ManagementWeb{}, errors.New("OpenWrt LuCI sessiontime is not a positive whole number of minutes")
	}
	mins := secs / 60
	if mins < minOpenWrtTimeoutMin || mins > maxOpenWrtTimeoutMin {
		return switches.ManagementWeb{}, errors.New("OpenWrt LuCI sessiontime is out of range")
	}
	return switches.ManagementWeb{
		IdleTimeoutMinutes:    mins,
		MinIdleTimeoutMinutes: minOpenWrtTimeoutMin,
		MaxIdleTimeoutMinutes: maxOpenWrtTimeoutMin,
		DisableSupported:      false,
	}, nil
}

func parseLuCIState(output string) (luciTimeoutState, error) {
	head, rest, ok := strings.Cut(output, "---BOOT---\n")
	if !ok {
		return luciTimeoutState{}, errors.New("OpenWrt did not return LuCI state header")
	}
	bootPart, rest, ok := strings.Cut(rest, "---CHANGES---\n")
	if !ok {
		return luciTimeoutState{}, errors.New("OpenWrt did not return LuCI boot ID")
	}
	changesPart, timeoutPart, ok := strings.Cut(rest, "---TIMEOUT---\n")
	if !ok {
		return luciTimeoutState{}, errors.New("OpenWrt did not return LuCI timeout")
	}
	sumHex := strings.TrimSpace(head)
	rawSum, err := hex.DecodeString(sumHex)
	if err != nil || len(rawSum) != sha256.Size {
		return luciTimeoutState{}, switches.ErrUnsupported
	}
	cfg, err := decodeLuCISessionTimeout(timeoutPart)
	if err != nil {
		return luciTimeoutState{}, err
	}
	var digest [sha256.Size]byte
	copy(digest[:], rawSum)
	return luciTimeoutState{
		config: cfg,
		digest: digest,
		boot:   strings.TrimSpace(bootPart),
		clean:  strings.TrimSpace(changesPart) == "",
	}, nil
}

func (d *device) ManagementWeb(ctx context.Context) (switches.ManagementWeb, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	text, err := d.session.Read(ctx, "LuCI session timeout", luciSessionTimeRead)
	if err != nil {
		return switches.ManagementWeb{}, err
	}
	return decodeLuCISessionTimeout(text)
}

func (d *device) supportsManagementWebWrite(_ context.Context) bool {
	return d.supportsGLMT6000()
}

func (d *device) readLuCIState(ctx context.Context) (luciTimeoutState, error) {
	text, err := d.session.Read(ctx, "LuCI session timeout state", luciStateReadCommand)
	if err != nil {
		return luciTimeoutState{}, err
	}
	return parseLuCIState(text)
}

func (d *device) readCleanLuCIState(ctx context.Context) (luciTimeoutState, error) {
	state, err := d.readLuCIState(ctx)
	if err == nil && !state.clean {
		err = fmt.Errorf("%w: OpenWrt has uncommitted LuCI settings", switches.ErrConflict)
	}
	return state, err
}

func validateManagementWebIntent(intent switches.ManagementWebIntent) error {
	if err := intent.Validate(); err != nil {
		return err
	}
	want := *intent.IdleTimeoutMinutes
	if want == 0 {
		return fmt.Errorf("%w: OpenWrt LuCI session timeout cannot be disabled (range %d-%d minutes)",
			switches.ErrUnsupported, minOpenWrtTimeoutMin, maxOpenWrtTimeoutMin)
	}
	if want < minOpenWrtTimeoutMin || want > maxOpenWrtTimeoutMin {
		return fmt.Errorf("%w: OpenWrt LuCI session timeout must be %d-%d minutes",
			switches.ErrInvalidRequest, minOpenWrtTimeoutMin, maxOpenWrtTimeoutMin)
	}
	return nil
}

func (s luciTimeoutState) plan(intent switches.ManagementWebIntent) (switches.Result, error) {
	if err := validateManagementWebIntent(intent); err != nil {
		return switches.Result{}, err
	}
	if intent.Expected != nil && s.config != *intent.Expected {
		return switches.Result{}, fmt.Errorf("%w: OpenWrt LuCI session timeout changed", switches.ErrConflict)
	}
	after := intent.Overlay(s.config)
	return switches.Result{Changed: s.config != after, Before: s.config, After: after}, nil
}

func luciConfigWriteScript(baseline [sha256.Size]byte, seconds int) string {
	return fmt.Sprintf(`set +x
umask 077
lock=/var/lock/switchctl-luci
config=/etc/config/luci
mkdir "$lock" 2>/dev/null || { report busy; exit 0; }
work=
trap '[ -z "$work" ] || { rm -f "$work/luci" "$work/original"; rmdir "$work"; }; rmdir "$lock"' EXIT
trap 'exit 1' HUP INT TERM
stale() { report stale; exit 0; }
[ -f "$config" ] && [ ! -L "$config" ] && [ "$(sha256sum "$config" | awk '{print $1}')" = "%x" ] || stale
[ -z "$(uci changes luci 2>/dev/null)" ] || stale
work=$(mktemp -d /etc/config/switchctl-luci-XXXXXX) || exit 1
cp -p "$config" "$work/original" &&
cp -p "$config" "$work/luci" || exit 1
uci -c "$work" set luci.sauth.sessiontime=%d &&
uci -c "$work" commit luci || exit 1
[ "$(sha256sum "$config" | awk '{print $1}')" = "%x" ] || stale
mv -f "$work/luci" "$config" || exit 1
report committed`, baseline, seconds, baseline)
}

func (d *device) MutateManagementWeb(ctx context.Context, intent switches.ManagementWebIntent, apply bool) (switches.Result, error) {
	if !d.supportsManagementWebWrite(ctx) {
		return switches.Result{}, switches.ErrUnsupported
	}
	if err := validateManagementWebIntent(intent); err != nil {
		return switches.Result{}, err
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	state, err := d.readCleanLuCIState(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	result, err := state.plan(intent)
	if err != nil || !result.Changed || !apply {
		return result, err
	}
	if err := d.applyManagementWeb(ctx, state, result.After.(switches.ManagementWeb)); err != nil {
		return switches.Result{}, err
	}
	return result, nil
}

// applyManagementWeb runs one native LuCI transaction. The caller holds d.mu.
func (d *device) applyManagementWeb(ctx context.Context, state luciTimeoutState, after switches.ManagementWeb) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	verified := false
	status, err := d.session.RunTransaction(ctx, "LuCI session timeout apply", state.boot,
		luciConfigWriteScript(state.digest, after.IdleTimeoutMinutes*60),
		func(ctx context.Context, status string) {
			if status != "committed" {
				return
			}
			actual, readErr := d.readLuCIState(ctx)
			verified = readErr == nil && actual.clean && actual.boot == state.boot && actual.config == after
		})
	switch status {
	case "not_started":
		return err
	case "busy":
		return &switches.ConflictError{Reason: switches.ConflictApplyInProgress, Message: "OpenWrt LuCI configuration is locked"}
	case "stale":
		return &switches.ConflictError{Reason: switches.ConflictStateChanged, Message: "OpenWrt LuCI settings changed before apply"}
	}
	if err != nil || !verified {
		return fmt.Errorf("%w: could not verify OpenWrt LuCI session timeout", switches.ErrApplyUncertain)
	}
	return nil
}
