package openwrt

import (
	"github.com/cavanaug/lancontrol/internal/firmware"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func matchesGLMT6000(id switches.Identity) bool {
	return id.Brand == "OpenWrt" && id.Model == firmware.GLMT6000Model && id.Hardware == firmware.GLMT6000Board
}

func (d *device) supportsGLMT6000() bool {
	return matchesGLMT6000(d.identity) && firmware.SupportsGLMT6000Build(d.identity.Firmware, d.verifiedOnly)
}

// The isolation attribute and IFF_UP come from the Linux bridge and netdevice,
// respectively. Neither verifies the ASIC's forwarding state. In particular,
// mt7530's isolation callback does not propagate register-write errors.
const stockTopologyCommand = dsaPortLinkScan + `    isolated=-; flags=-
    if [ "$b" != - ]; then
      case "${n##*/}" in
        lan[1-5])
          isolated=$(cat "$n/brport/isolated" 2>/dev/null) || isolated=-
          flags=$(cat "$n/flags" 2>/dev/null) || flags=- ;;
      esac
    fi
    case "$isolated" in 0|1) ;; *) isolated=- ;; esac
    printf '%s %s %s %s %s %s %s\n' "${n##*/}" "$b" "$link" "$speed" "$duplex" "$isolated" "$flags"
` + dsaPortScanEnd
