package grandstream

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
)

type nativeSysInfo struct {
	DevName     string  `json:"devName"`
	SysLocation string  `json:"sysLocation"`
	SysContact  string  `json:"sysContact"`
	MAC         string  `json:"macAddr"`
	IP          string  `json:"ipAddr"`
	NetMask     string  `json:"netMask"`
	Gateway     string  `json:"gateway"`
	Firmware    string  `json:"sysVer"`
	Uptime      *uint64 `json:"upTime"`
	Boot        string  `json:"bootVer"`
	PartNumber  string  `json:"devPN"`
	Hardware    string  `json:"hwVer"`
	Serial      string  `json:"devSN"`
	ObjectID    string  `json:"sysObjID"`
}

func (d *device) readSysInfo(ctx context.Context) (nativeSysInfo, error) {
	var info nativeSysInfo
	if err := d.getJSON(ctx, "get_sysinfo", nil, &info); err != nil {
		return nativeSysInfo{}, err
	}
	info.Hardware = strings.TrimSpace(info.Hardware)
	info.Firmware = strings.TrimSpace(info.Firmware)
	info.Boot = strings.TrimSpace(info.Boot)
	if info.Hardware == "" || info.Firmware == "" {
		return nativeSysInfo{}, errors.New("Grandstream system info is missing hardware or firmware version")
	}
	return info, nil
}

func (d *device) verifyPortLayout(ctx context.Context) error {
	var reply struct {
		List []struct {
			PID  int `json:"pid"`
			Type int `json:"type"`
		} `json:"list"`
	}
	if err := d.getJSON(ctx, "get_port_basic", nil, &reply); err != nil {
		return err
	}
	if len(reply.List) != d.profile.portCount {
		return fmt.Errorf("%w: Grandstream port count %d does not match %s layout (%d)",
			switches.ErrUnsupported, len(reply.List), d.profile.model, d.profile.portCount)
	}
	seen := make([]bool, d.profile.portCount+1)
	for _, row := range reply.List {
		if !d.profile.validPortNumber(row.PID) || seen[row.PID] || row.Type != d.profile.expectedPortType(row.PID) {
			return fmt.Errorf("%w: Grandstream port %d type %d does not match %s layout",
				switches.ErrUnsupported, row.PID, row.Type, d.profile.model)
		}
		seen[row.PID] = true
	}
	return nil
}

func (d *device) SystemInfo(ctx context.Context) (switches.SystemInfo, error) {
	info, err := d.readSysInfo(ctx)
	if err != nil {
		return switches.SystemInfo{}, err
	}
	if info.Hardware != d.profile.hardware || info.Firmware != d.profile.firmware {
		return switches.SystemInfo{}, errors.New("Grandstream system identity no longer matches connected profile")
	}
	name, location, contact := info.DevName, info.SysLocation, info.SysContact
	out := switches.SystemInfo{
		ProductName:  d.profile.model,
		ObjectID:     strings.TrimSpace(info.ObjectID),
		BaseMAC:      normalizeMAC(info.MAC),
		SerialNumber: strings.TrimSpace(info.Serial),
		Settings: &switches.SystemSettings{
			Name:     &name,
			Location: &location,
			Contact:  &contact,
		},
	}
	if info.Uptime != nil {
		uptime := *info.Uptime
		out.UptimeSeconds = &uptime
	}
	return out, nil
}

type nativeVLANRow struct {
	ID       int    `json:"id"`
	VID      int    `json:"vid"`
	Descr    string `json:"descr"`
	TagMap   string `json:"tagMap"`
	UntagMap string `json:"untagMap"`
}

type vlanTable struct {
	dot1QEnabled bool
	rows         []nativeVLANRow
}

func (d *device) readVLANTable(ctx context.Context) (vlanTable, error) {
	var state struct {
		Enable *int `json:"enable"`
	}
	if err := d.getJSON(ctx, "get_vlan_state", nil, &state); err != nil {
		return vlanTable{}, err
	}
	if state.Enable == nil || (*state.Enable != 0 && *state.Enable != 1) {
		return vlanTable{}, errors.New("Grandstream VLAN mode state is missing or invalid")
	}
	// Stock firmware reports enable=0 when 802.1Q VLAN mode is active and
	// enable=1 when port-based VLAN mode is active.
	if *state.Enable != 0 {
		return vlanTable{dot1QEnabled: false}, nil
	}

	var rows []nativeVLANRow
	seenVID := make(map[int]bool)
	index := 0
	for range maxPages {
		var page struct {
			List   []nativeVLANRow `json:"list"`
			Remain int             `json:"remain"`
		}
		if err := d.getJSON(ctx, "get_8021q_vlan", url.Values{"index": {strconv.Itoa(index)}}, &page); err != nil {
			return vlanTable{}, err
		}
		for _, row := range page.List {
			if !validVLAN(row.VID) || row.ID < 1 || seenVID[row.VID] {
				return vlanTable{}, errors.New("Grandstream 802.1Q VLAN table contains an invalid or duplicate VLAN")
			}
			tagged, err := d.profile.decodePortMap(row.TagMap)
			if err != nil {
				return vlanTable{}, err
			}
			untagged, err := d.profile.decodePortMap(row.UntagMap)
			if err != nil {
				return vlanTable{}, err
			}
			for _, port := range tagged {
				if slices.Contains(untagged, port) {
					return vlanTable{}, fmt.Errorf("Grandstream VLAN %d lists port %s as both tagged and untagged", row.VID, port)
				}
			}
			seenVID[row.VID] = true
			rows = append(rows, row)
		}
		if page.Remain <= 0 {
			break
		}
		if len(page.List) == 0 || page.List[len(page.List)-1].ID <= index {
			return vlanTable{}, errors.New("Grandstream 802.1Q VLAN pagination did not advance")
		}
		index = page.List[len(page.List)-1].ID
	}
	slices.SortFunc(rows, func(a, b nativeVLANRow) int { return a.VID - b.VID })
	return vlanTable{dot1QEnabled: true, rows: rows}, nil
}

func (d *device) VLANs(ctx context.Context) ([]switches.VLAN, error) {
	table, err := d.readVLANTable(ctx)
	if err != nil {
		return nil, err
	}
	vlans := make([]switches.VLAN, 0, len(table.rows))
	if !table.dot1QEnabled {
		return vlans, nil
	}
	for _, row := range table.rows {
		tagged, err := d.profile.decodePortMap(row.TagMap)
		if err != nil {
			return nil, err
		}
		untagged, err := d.profile.decodePortMap(row.UntagMap)
		if err != nil {
			return nil, err
		}
		vlans = append(vlans, switches.VLAN{
			ID:       row.VID,
			Name:     row.Descr,
			Tagged:   tagged,
			Untagged: untagged,
		})
	}
	return vlans, nil
}

type nativePVIDRow struct {
	ID           int `json:"id"`
	PVID         int `json:"pvid"`
	IngressCheck int `json:"ingressCheck"`
}

func (d *device) readPVIDs(ctx context.Context) ([]nativePVIDRow, error) {
	var reply struct {
		List []nativePVIDRow `json:"list"`
	}
	if err := d.getJSON(ctx, "get_8021q_pvid", nil, &reply); err != nil {
		return nil, err
	}
	if len(reply.List) != d.profile.portCount {
		return nil, errors.New("Grandstream PVID table does not match port layout")
	}
	rows := make([]nativePVIDRow, d.profile.portCount)
	seen := make([]bool, d.profile.portCount+1)
	for _, row := range reply.List {
		if !d.profile.validPortNumber(row.ID) || seen[row.ID] || !validVLAN(row.PVID) {
			return nil, errors.New("Grandstream PVID table contains an invalid or duplicate port")
		}
		seen[row.ID] = true
		rows[row.ID-1] = row
	}
	return rows, nil
}

func (d *device) PortVLANs(ctx context.Context) ([]switches.PortVLAN, error) {
	rows, err := d.readPVIDs(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]switches.PortVLAN, len(rows))
	for i, row := range rows {
		out[i] = switches.PortVLAN{
			Port: strconv.Itoa(row.ID),
			PVID: row.PVID,
		}
	}
	return out, nil
}

type nativePortRow struct {
	PID     int    `json:"pid"`
	Type    int    `json:"type"`
	TID     int    `json:"tid"`
	Descr   string `json:"descr"`
	Enable  *int   `json:"enable"`
	Link    *int   `json:"link"`
	ANEn    *int   `json:"ANEn"`
	Speed   int    `json:"speed"`
	Duplex  int    `json:"duplex"`
	FlowCtl int    `json:"flowCtl"`
	ActSpd  int    `json:"actSpd"`
	ActDpx  int    `json:"actDpx"`
	ActFctl int    `json:"actFctl"`
}

func (d *device) readPorts(ctx context.Context) ([]nativePortRow, error) {
	rows := make([]nativePortRow, d.profile.portCount)
	seen := make([]bool, d.profile.portCount+1)
	count := 0
	index := 0
	for range maxPages {
		var page struct {
			List   []nativePortRow `json:"list"`
			Remain int             `json:"remain"`
		}
		if err := d.getJSON(ctx, "get_port", url.Values{"index": {strconv.Itoa(index)}}, &page); err != nil {
			return nil, err
		}
		for _, row := range page.List {
			if !d.profile.validPortNumber(row.PID) || seen[row.PID] || row.Type != d.profile.expectedPortType(row.PID) ||
				row.Enable == nil || row.Link == nil || row.ANEn == nil {
				return nil, errors.New("Grandstream port table is incomplete or invalid")
			}
			seen[row.PID] = true
			rows[row.PID-1] = row
			count++
		}
		if page.Remain <= 0 {
			break
		}
		if len(page.List) == 0 || page.List[len(page.List)-1].PID <= index {
			return nil, errors.New("Grandstream port pagination did not advance")
		}
		index = page.List[len(page.List)-1].PID
	}
	if count != d.profile.portCount {
		return nil, errors.New("Grandstream port table does not match port layout")
	}
	return rows, nil
}

var speedNames = [...]string{"10M", "100M", "1G", "2.5G", "10G"}

func formatSpeedDuplex(speed, duplex int) string {
	if speed < 0 || speed >= len(speedNames) {
		return ""
	}
	dpx := "full"
	if duplex == 0 {
		dpx = "half"
	}
	return speedNames[speed] + " " + dpx
}

func (d *device) readSFPModule(ctx context.Context, pid int) switches.SFPModule {
	var mod struct {
		Plugged       *int   `json:"plugged"`
		ConnectorType string `json:"ConnectorType"`
	}
	if err := d.getJSON(ctx, "sfp_port_mod_info", url.Values{"pid": {strconv.Itoa(pid)}}, &mod); err != nil || mod.Plugged == nil {
		return switches.SFPModuleUnknown
	}
	if *mod.Plugged == 0 {
		return switches.SFPModuleEmpty
	}
	conn := strings.ToLower(strings.TrimSpace(mod.ConnectorType))
	switch {
	case strings.Contains(conn, "copper") || strings.Contains(conn, "pigtail") || strings.Contains(conn, "dac"):
		return switches.SFPModuleDAC
	case strings.Contains(conn, "rj45"):
		return switches.SFPModuleRJ45
	case conn != "":
		return switches.SFPModuleFiber
	default:
		return switches.SFPModuleUnknown
	}
}

var portTableSnapshot = readsnapshot.NewKey[[]nativePortRow]("port-table", "topology")

func (d *device) PortStatus(ctx context.Context) ([]switches.PortStatus, error) {
	rows, err := readsnapshot.Get(ctx, &d.snapshots, portTableSnapshot, 0, d.readPorts)
	if err != nil {
		return nil, err
	}
	out := make([]switches.PortStatus, len(rows))
	for i, row := range rows {
		enabled := *row.Enable == 1
		linkUp := enabled && *row.Link == 1
		admin := "down"
		if enabled {
			admin = "up"
		}
		speed := "auto"
		if *row.ANEn == 0 {
			speed = formatSpeedDuplex(row.Speed, row.Duplex)
		}
		negotiated := "down"
		if !enabled && *row.Link != 0 {
			negotiated = "errdisable"
		} else if linkUp {
			negotiated = formatSpeedDuplex(row.ActSpd, row.ActDpx)
		}
		flow := "off"
		if row.FlowCtl == 1 {
			flow = "on"
		} else if row.FlowCtl == 2 {
			flow = "auto"
		}
		activeFlow := "off"
		if linkUp && row.ActFctl != 0 {
			activeFlow = "on"
		}
		descr := row.Descr
		ps := switches.PortStatus{
			Port:        strconv.Itoa(row.PID),
			Admin:       admin,
			Speed:       speed,
			Negotiated:  negotiated,
			FlowControl: flow,
			ActiveFlow:  activeFlow,
			Enabled:     &enabled,
			LinkUp:      &linkUp,
			Description: &descr,
		}
		if row.PID > d.profile.copperPorts {
			ps.SFPModule = d.readSFPModule(ctx, row.PID)
		}
		out[i] = ps
	}
	return out, nil
}

func (d *device) InterfaceDescriptions(ctx context.Context) ([]switches.PortStatus, error) {
	return d.PortStatus(ctx)
}

func (d *device) Inventory(ctx context.Context) (switches.Inventory, error) {
	vlans, err := d.VLANs(ctx)
	if err != nil {
		return switches.Inventory{}, err
	}
	pvids, err := d.PortVLANs(ctx)
	if err != nil {
		return switches.Inventory{}, err
	}
	status, err := d.PortStatus(ctx)
	if err != nil {
		return switches.Inventory{}, err
	}
	lags, err := d.LinkAggregation(ctx)
	if err != nil {
		return switches.Inventory{}, err
	}
	ifaces := make([]switches.Interface, len(pvids))
	for i := range pvids {
		ifaces[i] = switches.InterfaceFromPort(pvids[i], status[i])
	}
	aggregates := make([]switches.Aggregate, 0, len(lags))
	for _, g := range lags {
		aggregates = append(aggregates, switches.AggregateFromLAG(g))
	}
	return switches.Inventory{
		VLANs:      vlans,
		Interfaces: ifaces,
		LAGs:       aggregates,
	}, nil
}

func (d *device) PortCounters(ctx context.Context) ([]switches.PortCounters, error) {
	type mibRow struct {
		ID        int    `json:"id"`
		Enable    *int   `json:"enable"`
		Link      *int   `json:"link"`
		RxGoodPkt uint64 `json:"RxGoodPkt"`
		RxBadPkt  uint64 `json:"RxBadPkt"`
		TxGoodPkt uint64 `json:"TxGoodPkt"`
		TxBadPkt  uint64 `json:"TxBadPkt"`
	}
	out := make([]switches.PortCounters, d.profile.portCount)
	seen := make([]bool, d.profile.portCount+1)
	count := 0
	index := 0
	for range maxPages {
		var page struct {
			List   []mibRow `json:"list"`
			Remain int      `json:"remain"`
		}
		if err := d.getJSON(ctx, "get_mib_state", url.Values{"index": {strconv.Itoa(index)}}, &page); err != nil {
			return nil, err
		}
		for _, row := range page.List {
			if !d.profile.validPortNumber(row.ID) || seen[row.ID] || row.Enable == nil || row.Link == nil {
				return nil, errors.New("Grandstream port counters table is invalid or duplicate")
			}
			link := "down"
			if *row.Enable == 1 && *row.Link == 1 {
				link = "up"
			}
			seen[row.ID] = true
			out[row.ID-1] = switches.PortCounters{
				Port:   strconv.Itoa(row.ID),
				Link:   link,
				TXGood: row.TxGoodPkt,
				TXBad:  row.TxBadPkt,
				RXGood: row.RxGoodPkt,
				RXBad:  row.RxBadPkt,
			}
			count++
		}
		if page.Remain <= 0 {
			break
		}
		if len(page.List) == 0 || page.List[len(page.List)-1].ID <= index {
			return nil, errors.New("Grandstream port counters pagination did not advance")
		}
		index = page.List[len(page.List)-1].ID
	}
	if count != d.profile.portCount {
		return nil, errors.New("Grandstream port counters table is incomplete")
	}
	return out, nil
}

func (d *device) ManagementIPv4(ctx context.Context) (switches.ManagementIPv4, error) {
	var ipCfg struct {
		DHCPStatus *int   `json:"dhcpStatus"`
		IPAddr     string `json:"ipAddr"`
		NetMask    string `json:"netMask"`
		Gateway    string `json:"gateway"`
		DNSEn      *int   `json:"dnsEn"`
		DNSServer1 string `json:"dnsServer1"`
		DNSServer2 string `json:"dnsServer2"`
	}
	if err := d.getJSON(ctx, "get_ip", nil, &ipCfg); err != nil {
		return switches.ManagementIPv4{}, err
	}
	if ipCfg.DHCPStatus == nil || (*ipCfg.DHCPStatus != 0 && *ipCfg.DHCPStatus != 1) || ipCfg.DNSEn == nil {
		return switches.ManagementIPv4{}, errors.New("Grandstream IP configuration is incomplete")
	}
	var adminVLAN struct {
		AdminVid int `json:"adminVid"`
	}
	if err := d.getJSON(ctx, "get_admin_vlan", nil, &adminVLAN); err != nil {
		return switches.ManagementIPv4{}, err
	}
	if !validVLAN(adminVLAN.AdminVid) {
		return switches.ManagementIPv4{}, errors.New("Grandstream management VLAN is invalid")
	}
	cidr, err := ipv4CIDR(ipCfg.IPAddr, ipCfg.NetMask)
	if err != nil {
		return switches.ManagementIPv4{}, err
	}
	gw := cleanIPv4(ipCfg.Gateway)
	network := &switches.IPv4Network{Address: cidr, Gateway: gw}
	ns := make([]string, 0, 2)
	for _, candidate := range []string{ipCfg.DNSServer1, ipCfg.DNSServer2} {
		if addr := cleanIPv4(candidate); addr != "" {
			ns = append(ns, addr)
		}
	}
	mode := switches.IPv4Static
	var configured *switches.IPv4Network
	if *ipCfg.DHCPStatus == 1 {
		mode = switches.IPv4DHCP
	} else {
		configured = network
	}
	return switches.ManagementIPv4{
		Interface:   "vlan" + strconv.Itoa(adminVLAN.AdminVid),
		Mode:        mode,
		Configured:  configured,
		Effective:   network,
		NameServers: ns,
		DNSEnabled:  len(ns) > 0 || *ipCfg.DNSEn == 1,
		VLAN:        adminVLAN.AdminVid,
	}, nil
}

func ipv4CIDR(ipText, maskText string) (string, error) {
	addr, err := netip.ParseAddr(strings.TrimSpace(ipText))
	if err != nil || !addr.Is4() {
		return "", errors.New("Grandstream IPv4 address is invalid")
	}
	maskAddr, err := netip.ParseAddr(strings.TrimSpace(maskText))
	if err != nil || !maskAddr.Is4() {
		return "", errors.New("Grandstream IPv4 netmask is invalid")
	}
	m4 := maskAddr.As4()
	ones, bits := net.IPv4Mask(m4[0], m4[1], m4[2], m4[3]).Size()
	if bits != 32 || ones < 1 || ones > 32 {
		return "", errors.New("Grandstream IPv4 netmask is non-contiguous")
	}
	return fmt.Sprintf("%s/%d", addr.String(), ones), nil
}

func cleanIPv4(text string) string {
	addr, err := netip.ParseAddr(strings.TrimSpace(text))
	if err != nil || !addr.Is4() || addr.IsUnspecified() {
		return ""
	}
	return addr.String()
}

var jumboSizeMap = [...]int{1518, 2048, 3072, 4096, 5120, 6144, 7168, 8192, 9216, 12288, 15360}

func (d *device) JumboFrames(ctx context.Context) (switches.JumboFrameConfig, error) {
	var reply struct {
		JumboSize *int `json:"jumboSize"`
	}
	if err := d.getJSON(ctx, "get_jumbo_cfg", nil, &reply); err != nil {
		return switches.JumboFrameConfig{}, err
	}
	if reply.JumboSize == nil || *reply.JumboSize < 0 || *reply.JumboSize >= len(jumboSizeMap) {
		return switches.JumboFrameConfig{}, errors.New("Grandstream jumbo frame size index is invalid")
	}
	return switches.JumboFrameConfig{FrameSizeBytes: jumboSizeMap[*reply.JumboSize]}, nil
}

func (d *device) SNMPConfig(ctx context.Context) (switches.SNMPConfig, error) {
	var global struct {
		Status    *int   `json:"snmpStatus"`
		ReadComm  string `json:"readCommStr"`
		WriteComm string `json:"writeCommStr"`
		TrapComm  string `json:"trapCommStr"`
	}
	if err := d.getJSON(ctx, "snmp_global", nil, &global); err != nil {
		return switches.SNMPConfig{}, err
	}
	if global.Status == nil || (*global.Status != 0 && *global.Status != 1) {
		return switches.SNMPConfig{}, errors.New("Grandstream SNMP status is invalid")
	}
	var notify struct {
		Host string `json:"srvHost"`
		Port int    `json:"udpPort"`
	}
	if err := d.getJSON(ctx, "snmp_notify_edit", nil, &notify); err != nil {
		return switches.SNMPConfig{}, err
	}
	communities := 0
	for _, c := range []string{global.ReadComm, global.WriteComm} {
		if strings.TrimSpace(c) != "" {
			communities++
		}
	}
	targets := 0
	if strings.TrimSpace(notify.Host) != "" {
		targets = 1
	}
	// Hash secret/community fields without ever exposing them in SNMPConfig.
	rev := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%s\x00%s\x00%d",
		global.ReadComm, global.WriteComm, global.TrapComm, notify.Host, notify.Port)))
	return switches.SNMPConfig{
		Enabled:             *global.Status == 1,
		Users:               []switches.SNMPUser{},
		Groups:              []switches.SNMPGroup{},
		Access:              []switches.SNMPAccess{},
		Views:               []switches.SNMPView{},
		CommunityCount:      communities,
		NotificationTargets: targets,
		OtherTablesRevision: rev,
	}, nil
}

func (d *device) NativeBackup(ctx context.Context) ([]byte, error) {
	raw, err := d.do(ctx, http.MethodGet, getCGIPath, url.Values{"cmd": {"get_cfgfile"}}, nil, true)
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return nil, errors.New("Grandstream configuration backup was empty")
	}
	return raw, nil
}
