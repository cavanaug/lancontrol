package openwrtssh

import "strings"

// debugCommandName recognizes fixed shell syntax. It never copies an
// unrecognized token, an argument, or an inline program into the trace.
func debugCommandName(native string) string {
	native = strings.TrimSpace(native)
	switch native {
	case ":", "cat", "cat /proc/sys/kernel/random/boot_id",
		"ubus list", "ubus call system board", "ubus call system info",
		"ubus call network.interface dump", "ubus call luci-rpc getHostHints",
		"LC_ALL=C iw dev", "LC_ALL=C iw reg get",
		`printf '%s\n' "$SSH_CONNECTION"; ubus call system board`:
		return native
	}

	for _, prefix := range [...]string{"ucode -e", "sh -c"} {
		if strings.HasPrefix(native, prefix+" ") {
			return prefix + " <script>"
		}
	}
	for _, prefix := range [...]string{
		"ubus call iwinfo assoclist", "ubus call iwinfo countrylist", "ubus call service list",
		"ubus call", "ubus -v list", "LC_ALL=C iw dev", "LC_ALL=C iw phy",
		"uci -q", "uci", "cat",
	} {
		if strings.HasPrefix(native, prefix+" ") {
			return prefix + " <args>"
		}
	}
	return "<shell script>"
}
