package openwrt

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/cavanaug/switchctl/internal/switches"
)

const (
	luciSessionTimeRead  = `uci -q get luci.sauth.sessiontime`
	minOpenWrtTimeoutMin = 1
	maxOpenWrtTimeoutMin = 86400
)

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

func (d *device) ManagementWeb(ctx context.Context) (switches.ManagementWeb, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	text, err := d.session.Read(ctx, "LuCI session timeout", luciSessionTimeRead)
	if err != nil {
		return switches.ManagementWeb{}, err
	}
	return decodeLuCISessionTimeout(text)
}
