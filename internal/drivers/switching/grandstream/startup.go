package grandstream

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cavanaug/lancontrol/internal/switches"
)

var (
	cfgFileHeader     = []byte{0x23, 0xce, 0x8a, 0xf4, 0x01}
	flashPollInterval = 500 * time.Millisecond
	flashPollTimeout  = 15 * time.Second
)

type decodedStartupConfig struct {
	dot1Q       bool
	adminVID    int
	vlans       []switches.VLAN
	pvids       []int
	dhcp        bool
	ipAddr      string
	netMask     string
	gateway     string
	dnsServer1  string
	dnsServer2  string
	devName     string
	sysLocation string
	sysContact  string
}

func decodeCfgFile(raw []byte, p profile) (decodedStartupConfig, error) {
	if len(raw) < len(cfgFileHeader)+1 || !bytes.Equal(raw[:len(cfgFileHeader)], cfgFileHeader) {
		return decodedStartupConfig{}, errors.New("Grandstream startup configuration header is invalid")
	}
	records := make(map[string][]byte, 32)
	pos := len(cfgFileHeader)
	for pos < len(raw) {
		eq := bytes.IndexByte(raw[pos:], '=')
		if eq <= 0 || eq > 80 {
			return decodedStartupConfig{}, errors.New("Grandstream startup configuration contains a malformed key")
		}
		key := string(raw[pos : pos+eq])
		if !validCfgKey(key) {
			return decodedStartupConfig{}, fmt.Errorf("Grandstream startup configuration has unexpected key %q", key)
		}
		lenStart := pos + eq + 1
		if lenStart+4 > len(raw) {
			return decodedStartupConfig{}, errors.New("Grandstream startup configuration is truncated at record length")
		}
		vlen := int(binary.LittleEndian.Uint32(raw[lenStart : lenStart+4]))
		valStart := lenStart + 4
		// Each record is followed by a 1-byte record trailer.
		if vlen < 0 || valStart+vlen+1 > len(raw) {
			return decodedStartupConfig{}, errors.New("Grandstream startup configuration is truncated at record payload")
		}
		records[key] = raw[valStart : valStart+vlen]
		pos = valStart + vlen + 1
	}

	vlanCfg, ok := records["gs/vlan_cfg"]
	if !ok || len(vlanCfg) != 4 {
		return decodedStartupConfig{}, errors.New("Grandstream startup configuration is missing gs/vlan_cfg")
	}
	dot1Q := vlanCfg[1] == 1
	adminVID := int(binary.LittleEndian.Uint16(vlanCfg[2:4]))
	if !validVLAN(adminVID) {
		return decodedStartupConfig{}, errors.New("Grandstream startup configuration has an invalid admin VLAN")
	}

	qvlan, ok := records["gs/qvlan_set"]
	if !ok || len(qvlan) != maxVLANs*24 {
		return decodedStartupConfig{}, errors.New("Grandstream startup configuration is missing gs/qvlan_set")
	}
	vlans := make([]switches.VLAN, 0, maxVLANs)
	if dot1Q {
		seen := make(map[int]bool)
		for slot := range maxVLANs {
			entry := qvlan[slot*24 : (slot+1)*24]
			vid := int(binary.LittleEndian.Uint16(entry[0:2]))
			name := cString(entry[2:16])
			tagMask := binary.LittleEndian.Uint32(entry[16:20])
			untagMask := binary.LittleEndian.Uint32(entry[20:24])
			if tagMask == 0 && untagMask == 0 && name == "" {
				continue
			}
			if !validVLAN(vid) || seen[vid] {
				return decodedStartupConfig{}, errors.New("Grandstream startup configuration contains an invalid or duplicate VLAN")
			}
			tagged, err := p.decodePortMap(strconv.FormatUint(uint64(tagMask), 16))
			if err != nil {
				return decodedStartupConfig{}, err
			}
			untagged, err := p.decodePortMap(strconv.FormatUint(uint64(untagMask), 16))
			if err != nil {
				return decodedStartupConfig{}, err
			}
			seen[vid] = true
			vlans = append(vlans, switches.VLAN{ID: vid, Name: name, Tagged: tagged, Untagged: untagged})
		}
		slices.SortFunc(vlans, func(a, b switches.VLAN) int { return a.ID - b.ID })
	}

	pvidRaw, ok := records["gs/pvid"]
	if !ok || len(pvidRaw) < p.portCount*2 {
		return decodedStartupConfig{}, errors.New("Grandstream startup configuration is missing gs/pvid")
	}
	pvids := make([]int, p.portCount)
	for i := range p.portCount {
		vid := int(binary.LittleEndian.Uint16(pvidRaw[i*2 : i*2+2]))
		if !validVLAN(vid) {
			return decodedStartupConfig{}, errors.New("Grandstream startup configuration contains an invalid PVID")
		}
		pvids[i] = vid
	}

	ipRaw, ok := records["gs/ip_info"]
	if !ok || len(ipRaw) != 82 {
		return decodedStartupConfig{}, errors.New("Grandstream startup configuration is missing gs/ip_info")
	}

	sysRaw, ok := records["gs/sys_info"]
	if !ok || len(sysRaw) != 99 {
		return decodedStartupConfig{}, errors.New("Grandstream startup configuration is missing gs/sys_info")
	}

	return decodedStartupConfig{
		dot1Q:       dot1Q,
		adminVID:    adminVID,
		vlans:       vlans,
		pvids:       pvids,
		dhcp:        ipRaw[0] == 1,
		ipAddr:      cString(ipRaw[1:17]),
		netMask:     cString(ipRaw[17:33]),
		gateway:     cleanIPv4(cString(ipRaw[33:49])),
		dnsServer1:  cleanIPv4(cString(ipRaw[50:66])),
		dnsServer2:  cleanIPv4(cString(ipRaw[66:82])),
		devName:     cString(sysRaw[0:33]),
		sysLocation: cString(sysRaw[33:66]),
		sysContact:  cString(sysRaw[66:99]),
	}, nil
}

func validCfgKey(key string) bool {
	if !strings.Contains(key, "/") {
		return false
	}
	for i := range len(key) {
		c := key[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '/' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func cString(b []byte) string {
	if idx := bytes.IndexByte(b, 0); idx >= 0 {
		b = b[:idx]
	}
	return string(b)
}

func (d *device) waitFlashReady(ctx context.Context) error {
	deadline, cancel := context.WithTimeout(ctx, flashPollTimeout)
	defer cancel()
	for {
		var reply struct {
			State *int `json:"state"`
		}
		if err := d.getJSON(deadline, "flah_addr_ready", nil, &reply); err != nil {
			return err
		}
		if reply.State != nil && *reply.State == 0 {
			return nil
		}
		select {
		case <-deadline.Done():
			return fmt.Errorf("%w: Grandstream flash storage remained busy", switches.ErrConflict)
		case <-time.After(flashPollInterval):
		}
	}
}

func (d *device) readStartupDecoded(ctx context.Context) (decodedStartupConfig, error) {
	if err := d.waitFlashReady(ctx); err != nil {
		return decodedStartupConfig{}, err
	}
	raw, err := d.do(ctx, http.MethodGet, getCGIPath, url.Values{"cmd": {"get_cfgfile"}}, nil, true)
	if err != nil {
		return decodedStartupConfig{}, err
	}
	return decodeCfgFile(raw, d.profile)
}

func (d *device) StartupConfig(ctx context.Context) (switches.StartupConfiguration, error) {
	decoded, err := d.readStartupDecoded(ctx)
	if err != nil {
		return switches.StartupConfiguration{}, err
	}
	return switches.StartupConfiguration{VLANs: decoded.vlans}, nil
}

func (d *device) SaveStartup(ctx context.Context) (switches.StartupSaveResult, error) {
	if d.mac == "" {
		return switches.StartupSaveResult{}, switches.ErrUnsupported
	}
	lock, err := lockDevice("apply", d.mac)
	if err != nil {
		return switches.StartupSaveResult{}, err
	}
	defer lock.Close()
	if err := d.checkWriteIdentity(ctx); err != nil {
		return switches.StartupSaveResult{}, err
	}

	// Capture running configuration before saving so we verify exact startup parity.
	runningVLANs, err := d.VLANs(ctx)
	if err != nil {
		return switches.StartupSaveResult{}, err
	}
	runningTable, err := d.readVLANTable(ctx)
	if err != nil {
		return switches.StartupSaveResult{}, err
	}
	runningPVIDs, err := d.readPVIDs(ctx)
	if err != nil {
		return switches.StartupSaveResult{}, err
	}
	runningIP, err := d.ManagementIPv4(ctx)
	if err != nil {
		return switches.StartupSaveResult{}, err
	}
	runningSys, err := d.readSysInfo(ctx)
	if err != nil {
		return switches.StartupSaveResult{}, err
	}

	if err := d.waitFlashReady(ctx); err != nil {
		return switches.StartupSaveResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return switches.StartupSaveResult{}, err
	}
	if err := d.postJSON(ctx, "save_configure", map[string]any{}, nil, true); err != nil {
		return switches.StartupSaveResult{}, fmt.Errorf("%w: Grandstream save_configure failed", switches.ErrApplyUncertain)
	}

	saved, err := d.readStartupDecoded(ctx)
	if err != nil {
		return switches.StartupSaveResult{}, fmt.Errorf("%w: Grandstream startup config readback failed: %v", switches.ErrApplyUncertain, err)
	}
	if !startupMatchesRunning(saved, runningTable.dot1QEnabled, runningVLANs, runningPVIDs, runningIP, runningSys) {
		return switches.StartupSaveResult{}, fmt.Errorf("%w: Grandstream startup config readback did not match running state", switches.ErrApplyUncertain)
	}
	return switches.StartupSaveResult{
		VerifiedResources: []string{"vlans", "interfaces", "management_ipv4", "system"},
	}, nil
}

func startupMatchesRunning(
	saved decodedStartupConfig,
	dot1Q bool,
	vlans []switches.VLAN,
	pvids []nativePVIDRow,
	ip switches.ManagementIPv4,
	sys nativeSysInfo,
) bool {
	if saved.dot1Q != dot1Q || saved.adminVID != ip.VLAN || len(saved.vlans) != len(vlans) {
		return false
	}
	for i := range vlans {
		if saved.vlans[i].ID != vlans[i].ID ||
			saved.vlans[i].Name != vlans[i].Name ||
			!slices.Equal(saved.vlans[i].Tagged, vlans[i].Tagged) ||
			!slices.Equal(saved.vlans[i].Untagged, vlans[i].Untagged) {
			return false
		}
	}
	if len(saved.pvids) != len(pvids) {
		return false
	}
	for i, row := range pvids {
		if saved.pvids[i] != row.PVID {
			return false
		}
	}
	if saved.dhcp != (ip.Mode == switches.IPv4DHCP) {
		return false
	}
	if !saved.dhcp && ip.Configured != nil {
		cidr, err := ipv4CIDR(saved.ipAddr, saved.netMask)
		if err != nil || cidr != ip.Configured.Address || saved.gateway != ip.Configured.Gateway {
			return false
		}
	}
	if saved.devName != sys.DevName || saved.sysLocation != sys.SysLocation || saved.sysContact != sys.SysContact {
		return false
	}
	return true
}
