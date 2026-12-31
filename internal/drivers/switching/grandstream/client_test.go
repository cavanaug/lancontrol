package grandstream

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

type gwnFixture struct {
	mu sync.Mutex

	productName string
	hwVer       string
	sysVer      string
	bootVer     string
	mac         string
	serial      string
	devName     string
	sysLocation string
	sysContact  string
	nonce       string
	user        string
	pass        string
	token       string
	loggedIn    bool
	logouts     int
	writes      int

	dot1Q          bool
	adminVID       int
	vlans          []nativeVLANRow
	pvids          []nativePVIDRow
	ports          []nativePortRow
	sfpPlugged     map[int]string
	lags           []nativeLAGRow
	poe            []nativePoEPort
	stpEnable      int
	stpMode        int
	bpduFwd        int
	lldpStatus     int
	loopEn         int
	mirrorOb       int
	mirrorIn       string
	mirrorE        string
	igmpEn         int
	dhcpEn         int
	dhcpMode       int
	dhcpIP         string
	dhcpMask       string
	dhcpGW         string
	dns1           string
	jumboSize      int
	snmpStatus     int
	pageSize       int
	cablePollsLeft int
	cableState     int
	cableLength    int
	cableErrCode   int
	uptime         uint64
	rebootUptime   uint64
	savedCfg       []byte

	fwState        int
	fwVerifyStatus int
	fwUploadedLen  int
	fwInstalled    bool
	fwCanceled     bool

	// Fault injection
	loginErrorCode int
	badPortLayout  bool
	failNextWrite  bool
	dropNextWrite  bool
	stallPaging    bool
}

func newFixture() *gwnFixture {
	f := &gwnFixture{
		productName:    "GWN7721P",
		hwVer:          "V1.1A",
		sysVer:         "1.0.7.129",
		bootVer:        "1.0.23",
		mac:            "02:00:00:77:21:01",
		serial:         "FIXTURE001",
		devName:        "GWN7721P",
		nonce:          "1234567890",
		user:           "admin",
		pass:           "fixture-pass",
		token:          "fixture-session-token",
		dot1Q:          false,
		adminVID:       1,
		sfpPlugged:     map[int]string{},
		stpMode:        1,
		bpduFwd:        1,
		lldpStatus:     1,
		mirrorIn:       "0",
		mirrorE:        "0",
		dhcpMode:       1,
		dhcpIP:         "192.0.2.10",
		dhcpMask:       "255.255.255.0",
		dhcpGW:         "192.0.2.1",
		dns1:           "192.0.2.1",
		jumboSize:      8,
		cablePollsLeft: 1,
		cableState:     0,
		cableLength:    12,
		uptime:         1200,
		rebootUptime:   15,
	}
	for pid := 1; pid <= 10; pid++ {
		en, an, link, spd, dpx, fctl, afctl := 1, 1, 0, 3, 1, 1, 0
		ptype := 1
		if pid == 8 {
			link = 1
		}
		if pid >= 9 {
			ptype, spd = 3, 4
		}
		f.ports = append(f.ports, nativePortRow{
			PID: pid, Type: ptype, Enable: &en, Link: &link, ANEn: &an,
			Speed: spd, Duplex: dpx, FlowCtl: fctl, ActSpd: spd, ActDpx: dpx, ActFctl: afctl,
		})
		f.pvids = append(f.pvids, nativePVIDRow{ID: pid, PVID: 1})
	}
	for gid := 1; gid <= 5; gid++ {
		st := 0
		f.lags = append(f.lags, nativeLAGRow{ID: gid, State: &st, Active: "0x0", Inactive: "0x0"})
	}
	for pid := 1; pid <= 8; pid++ {
		mode, pri, st := 1, 2, 0
		f.poe = append(f.poe, nativePoEPort{
			ID: pid, Type: 0, Mode: &mode, Priority: &pri, State: &st, UserData: 30000,
		})
	}
	f.savedCfg = f.encodeSavedCfg()
	return f
}

func (f *gwnFixture) encodeSavedCfg() []byte {
	var buf bytes.Buffer
	buf.Write(cfgFileHeader)
	writeRec := func(key string, val []byte) {
		buf.WriteString(key)
		buf.WriteByte('=')
		var n [4]byte
		binary.LittleEndian.PutUint32(n[:], uint32(len(val)))
		buf.Write(n[:])
		buf.Write(val)
		buf.WriteByte(0x00)
	}
	vlanCfg := make([]byte, 4)
	if f.dot1Q {
		vlanCfg[1] = 1
	} else {
		vlanCfg[0] = 1
	}
	binary.LittleEndian.PutUint16(vlanCfg[2:4], uint16(f.adminVID))
	writeRec("gs/vlan_cfg", vlanCfg)

	qvlan := make([]byte, maxVLANs*24)
	for i := range maxVLANs {
		binary.LittleEndian.PutUint16(qvlan[i*24:i*24+2], uint16(i+1))
	}
	if f.dot1Q {
		for idx, row := range f.vlans {
			if idx >= maxVLANs {
				break
			}
			slot := qvlan[idx*24 : (idx+1)*24]
			binary.LittleEndian.PutUint16(slot[0:2], uint16(row.VID))
			copy(slot[2:16], row.Descr)
			tm, _ := strconv.ParseUint(strings.TrimPrefix(strings.TrimPrefix(row.TagMap, "0x"), "0X"), 16, 32)
			um, _ := strconv.ParseUint(strings.TrimPrefix(strings.TrimPrefix(row.UntagMap, "0x"), "0X"), 16, 32)
			binary.LittleEndian.PutUint32(slot[16:20], uint32(tm))
			binary.LittleEndian.PutUint32(slot[20:24], uint32(um))
		}
	}
	writeRec("gs/qvlan_set", qvlan)

	pvid := make([]byte, 40)
	for i, row := range f.pvids {
		binary.LittleEndian.PutUint16(pvid[i*2:i*2+2], uint16(row.PVID))
	}
	writeRec("gs/pvid", pvid)

	ipBuf := make([]byte, 82)
	ipBuf[0] = byte(f.dhcpMode)
	copy(ipBuf[1:17], f.dhcpIP)
	copy(ipBuf[17:33], f.dhcpMask)
	copy(ipBuf[33:49], f.dhcpGW)
	copy(ipBuf[50:66], f.dns1)
	writeRec("gs/ip_info", ipBuf)

	sysBuf := make([]byte, 99)
	copy(sysBuf[0:33], f.devName)
	copy(sysBuf[33:66], f.sysLocation)
	copy(sysBuf[66:99], f.sysContact)
	writeRec("gs/sys_info", sysBuf)
	writeRec("sys/loop/loop_en", []byte{byte(f.loopEn)})
	return buf.Bytes()
}

func (f *gwnFixture) enableDot1QWithDefaultVLAN() {
	f.dot1Q = true
	f.vlans = []nativeVLANRow{
		{ID: 1, VID: 1, Descr: "Default", TagMap: "0x0", UntagMap: "0x7FE"},
	}
}

func writeEnvelope(w http.ResponseWriter, code int, msg string, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]any{"code": code, "msg": msg, "data": data})
}

func (f *gwnFixture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()

	cmd := r.URL.Query().Get("cmd")
	switch {
	case r.URL.Path == "/get.cgi" && cmd == "get_product_name":
		writeEnvelope(w, 200, "success", map[string]string{"productName": f.productName})
		return
	case r.URL.Path == "/get.cgi" && cmd == "get_nonce":
		writeEnvelope(w, 200, "success", map[string]string{"nonce": f.nonce})
		return
	case r.URL.Path == "/set.cgi" && cmd == "login":
		var body struct {
			Username string `json:"username"`
			Password string `json:"password"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		if f.loginErrorCode != 0 {
			writeEnvelope(w, 400, "error", map[string]any{"errorCode": f.loginErrorCode})
			return
		}
		want := sha256.Sum256([]byte(f.user + ":" + f.nonce + ":" + f.pass))
		if body.Username != f.user || body.Password != hex.EncodeToString(want[:]) {
			writeEnvelope(w, 400, "error", map[string]any{"errorCode": 1, "retryTimes": 4})
			return
		}
		f.loggedIn = true
		writeEnvelope(w, 200, "success", map[string]any{
			"token": f.token, "username": f.user, "firstLogin": 0, "errorCode": 0,
		})
		return
	}

	if r.URL.Path != "/get.cgi" && r.URL.Path != "/set.cgi" {
		http.Error(w, "bad path", http.StatusBadRequest)
		return
	}
	if !f.loggedIn || r.Header.Get("Authorization") != f.token {
		writeEnvelope(w, 401, "unauthorized", map[string]any{})
		return
	}

	if r.URL.Path == "/set.cgi" {
		f.handleSet(w, r, cmd)
		return
	}
	f.handleGet(w, r, cmd)
}

func (f *gwnFixture) handleGet(w http.ResponseWriter, r *http.Request, cmd string) {
	index, _ := strconv.Atoi(r.URL.Query().Get("index"))
	switch cmd {
	case "get_sysinfo":
		writeEnvelope(w, 200, "success", map[string]any{
			"devName": f.devName, "sysLocation": f.sysLocation, "sysContact": f.sysContact,
			"macAddr": f.mac, "ipAddr": f.dhcpIP, "netMask": f.dhcpMask, "gateway": f.dhcpGW,
			"sysVer": f.sysVer, "upTime": f.uptime, "bootVer": f.bootVer,
			"devPN": "9640017211A", "hwVer": f.hwVer, "devSN": f.serial, "sysObjID": "1.3.6.1.4.1.42397",
		})
	case "get_port_basic":
		list := make([]map[string]int, 0, len(f.ports))
		for _, p := range f.ports {
			pt := p.Type
			if f.badPortLayout && p.PID == 9 {
				pt = 1
			}
			list = append(list, map[string]int{"pid": p.PID, "type": pt, "tid": p.TID, "attr": 0})
		}
		writeEnvelope(w, 200, "success", map[string]any{"list": list})
	case "get_port":
		items, remain := f.slicePorts(index)
		writeEnvelope(w, 200, "success", map[string]any{"list": items, "remain": remain})
	case "sfp_port_mod_info":
		pid, _ := strconv.Atoi(r.URL.Query().Get("pid"))
		if conn, ok := f.sfpPlugged[pid]; ok {
			writeEnvelope(w, 200, "success", map[string]any{"plugged": 1, "ConnectorType": conn})
		} else {
			writeEnvelope(w, 200, "success", map[string]any{"plugged": 0})
		}
	case "get_vlan_state":
		en := 1
		if f.dot1Q {
			en = 0
		}
		writeEnvelope(w, 200, "success", map[string]int{"enable": en})
	case "get_8021q_vlan":
		if !f.dot1Q {
			writeEnvelope(w, 200, "success", map[string]any{"count": 32, "remain": 0})
			return
		}
		items, remain := f.sliceVLANs(index)
		writeEnvelope(w, 200, "success", map[string]any{"list": items, "remain": remain, "count": 32})
	case "get_8021q_pvid":
		writeEnvelope(w, 200, "success", map[string]any{"count": len(f.pvids), "list": f.pvids})
	case "get_mib_state":
		items := make([]map[string]any, 0, len(f.ports))
		for _, p := range f.ports {
			if p.PID <= index {
				continue
			}
			var tx, rx uint64
			if *p.Link == 1 {
				tx, rx = 100, 250
			}
			items = append(items, map[string]any{
				"id": p.PID, "enable": *p.Enable, "link": *p.Link,
				"TxGoodPkt": tx, "TxBadPkt": 0, "RxGoodPkt": rx, "RxBadPkt": 0,
			})
		}
		remain := 0
		if f.pageSize > 0 && len(items) > f.pageSize {
			remain = len(items) - f.pageSize
			items = items[:f.pageSize]
		}
		writeEnvelope(w, 200, "success", map[string]any{"list": items, "remain": remain, "count": len(f.ports)})
	case "get_ip":
		writeEnvelope(w, 200, "success", map[string]any{
			"dhcpStatus": f.dhcpMode, "ipAddr": f.dhcpIP, "netMask": f.dhcpMask,
			"gateway": f.dhcpGW, "dnsEn": 1, "dnsServer1": f.dns1, "dnsServer2": "0.0.0.0",
		})
	case "get_admin_vlan":
		writeEnvelope(w, 200, "success", map[string]int{"adminVid": f.adminVID})
	case "get_jumbo_cfg":
		writeEnvelope(w, 200, "success", map[string]int{"jumboSize": f.jumboSize})
	case "get_lag_list":
		writeEnvelope(w, 200, "success", map[string]any{"list": f.lags})
	case "poe_get_powerinfo":
		writeEnvelope(w, 200, "success", map[string]any{
			"portCount": 8, "powerFull": 150000, "pseFull": 130000, "pseRemained": 130000, "pseConsumed": 0,
		})
	case "poe_get_portlist":
		writeEnvelope(w, 200, "success", map[string]any{"listCount": len(f.poe), "portList": f.poe})
	case "stp_global":
		writeEnvelope(w, 200, "success", map[string]any{
			"enable": f.stpEnable, "bpduFwd": f.bpduFwd, "mode": f.stpMode,
			"forwardDelay": 15, "maxAge": 20, "HelloTime": 2, "priority": 32768, "pathCost": 0,
		})
	case "stp_port":
		items := make([]map[string]any, 0, len(f.ports))
		for _, p := range f.ports {
			if p.PID <= index {
				continue
			}
			role, state := "", ""
			switch p.PID {
			case 1:
				role, state = "Designated Port", "Forwarding"
			case 2:
				role, state = "Disabled Port", "Disabled"
			case 8:
				role, state = "Root Port", "Forwarding"
			}
			items = append(items, map[string]any{
				"id": p.PID, "enable": 1, "priority": 128, "pathCost": 0, "pathCostOper": 0,
				"edge": 0, "edgeOper": 0, "p2p": 2, "p2pOper": 0, "role": role, "state": state,
			})
		}
		remain := 0
		if f.pageSize > 0 && len(items) > f.pageSize {
			remain = len(items) - f.pageSize
			items = items[:f.pageSize]
		}
		writeEnvelope(w, 200, "success", map[string]any{"list": items, "remain": remain, "count": len(f.ports)})
	case "get_lldp_config":
		writeEnvelope(w, 200, "success", map[string]any{
			"lldpStatus": f.lldpStatus, "frmHandle": 1, "tlvAdvIntv": 30, "holdMulti": 4, "reinitDelay": 2, "transDelay": 2,
		})
	case "get_lldp_nei_info":
		writeEnvelope(w, 200, "success", map[string]any{
			"list": []map[string]any{{
				"localPort": 8, "chassisId": "02:00:00:00:00:03", "portId": "2dot5Gi0/1", "sysName": "upstream", "sysDescp": "",
			}},
		})
	case "get_loop_info":
		arr := make([]map[string]int, 10)
		for i := range arr {
			rs := 0
			if f.loopEn == 1 {
				rs = 1
			}
			arr[i] = map[string]int{"runState": rs, "status": 0}
		}
		writeEnvelope(w, 200, "success", map[string]any{"loopEn": f.loopEn, "dataArray": arr})
	case "get_mirror_info":
		writeEnvelope(w, 200, "success", map[string]any{
			"list": []map[string]any{{
				"id": 1, "obPort": f.mirrorOb, "inPortMap": f.mirrorIn, "ePortMap": f.mirrorE,
			}},
		})
	case "get_snooping_info":
		writeEnvelope(w, 200, "success", map[string]any{"igmpEn": f.igmpEn, "reportSuEn": 0, "umMoves": 1, "fastLeave": 0})
	case "get_l2mc_entry":
		writeEnvelope(w, 200, "success", map[string]any{"list": []any{}})
	case "get_dhcp_snoop_state":
		writeEnvelope(w, 200, "success", map[string]int{"state": f.dhcpEn})
	case "get_dhcp_snoop_list":
		list := make([]map[string]any, 10)
		for i := range list {
			list[i] = map[string]any{"portId": i + 1, "mode": 0}
		}
		writeEnvelope(w, 200, "success", map[string]any{"list": list})
	case "get_storm_ctrl_info":
		list := make([]map[string]any, 10)
		for i := range list {
			list[i] = map[string]any{"id": i + 1, "En": 0, "BCState": 0, "BCSpeed": 256, "MCState": 0, "MCSpeed": 256, "UCState": 0, "UCSpeed": 256}
		}
		writeEnvelope(w, 200, "success", map[string]any{"list": list, "count": 10, "remain": 0, "unit": 1, "IFG": 1})
	case "get_qos_info":
		list := make([]map[string]int, 10)
		for i := range list {
			list[i] = map[string]int{"id": i + 1, "portval": 0}
		}
		writeEnvelope(w, 200, "success", map[string]any{"mode": 0, "list": list})
	case "snmp_global":
		writeEnvelope(w, 200, "success", map[string]any{
			"snmpStatus": f.snmpStatus, "readCommStr": "secret-ro", "writeCommStr": "secret-rw", "trapCommStr": "secret-trap",
		})
	case "snmp_notify_edit":
		writeEnvelope(w, 200, "success", map[string]any{"srvHost": "", "udpPort": 162})
	case "flah_addr_ready":
		writeEnvelope(w, 200, "success", map[string]int{"state": 0})
	case "fwupgrade_request":
		writeEnvelope(w, 200, "success", map[string]int{"fwState": f.fwState})
	case "fwupgrade_verify":
		writeEnvelope(w, 200, "success", map[string]int{"fwStatus": f.fwVerifyStatus})
	case "get_cfgfile":
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(f.savedCfg)
	case "get_cable_diag_result":
		if f.cablePollsLeft > 0 {
			f.cablePollsLeft--
			writeEnvelope(w, 400, "error", map[string]int{"errorCode": 1})
			return
		}
		if f.cableErrCode != 0 {
			writeEnvelope(w, 400, "error", map[string]int{"errorCode": f.cableErrCode})
			return
		}
		writeEnvelope(w, 200, "success", map[string]any{
			"errorCode": 0, "port": 1, "state": f.cableState, "length": f.cableLength,
		})
	default:
		http.Error(w, "unknown get cmd: "+cmd, http.StatusBadRequest)
	}
}

func (f *gwnFixture) slicePorts(index int) ([]nativePortRow, int) {
	items := make([]nativePortRow, 0, len(f.ports))
	for _, p := range f.ports {
		if f.stallPaging || p.PID > index {
			items = append(items, p)
		}
	}
	remain := 0
	if f.pageSize > 0 && len(items) > f.pageSize {
		remain = len(items) - f.pageSize
		items = items[:f.pageSize]
	}
	return items, remain
}

func (f *gwnFixture) sliceVLANs(index int) ([]nativeVLANRow, int) {
	items := make([]nativeVLANRow, 0, len(f.vlans))
	for _, v := range f.vlans {
		if v.ID > index {
			items = append(items, v)
		}
	}
	remain := 0
	if f.pageSize > 0 && len(items) > f.pageSize {
		remain = len(items) - f.pageSize
		items = items[:f.pageSize]
	}
	return items, remain
}

func (f *gwnFixture) handleSet(w http.ResponseWriter, r *http.Request, cmd string) {
	if cmd == "logout" {
		f.loggedIn = false
		f.logouts++
		writeEnvelope(w, 200, "success", nil)
		return
	}
	f.writes++
	if f.failNextWrite {
		f.failNextWrite = false
		writeEnvelope(w, 500, "error", map[string]int{"errorCode": 99})
		return
	}
	if f.dropNextWrite {
		f.dropNextWrite = false
		writeEnvelope(w, 200, "success", nil)
		return
	}

	switch cmd {
	case "enable_vlan":
		var body struct {
			Enable int `json:"enable"`
			Type   int `json:"type"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Type == 2 {
			f.dot1Q = body.Enable == 1
			if f.dot1Q && len(f.vlans) == 0 {
				f.vlans = []nativeVLANRow{{ID: 1, VID: 1, Descr: "Default", TagMap: "0x0", UntagMap: "0x7FE"}}
			}
			if !f.dot1Q {
				f.vlans = nil
			}
		}
		writeEnvelope(w, 200, "success", nil)
	case "add_8021q_vlan":
		var body nativeVLANRow
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.vlans = append(f.vlans, body)
		writeEnvelope(w, 200, "success", nil)
	case "edit_8021q_vlan":
		var body nativeVLANRow
		_ = json.NewDecoder(r.Body).Decode(&body)
		for i := range f.vlans {
			if f.vlans[i].VID == body.VID {
				f.vlans[i] = body
			}
		}
		writeEnvelope(w, 200, "success", nil)
	case "del_8021q_vlan":
		var body struct {
			List []struct {
				VID int `json:"vid"`
			} `json:"list"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		for _, item := range body.List {
			f.vlans = slices.DeleteFunc(f.vlans, func(row nativeVLANRow) bool { return row.VID == item.VID })
		}
		writeEnvelope(w, 200, "success", nil)
	case "set_port":
		var body struct {
			PortMap string `json:"portMap"`
			Descr   string `json:"descr"`
			Enable  int    `json:"enable"`
			ANEn    int    `json:"ANEn"`
			Speed   int    `json:"speed"`
			Duplex  int    `json:"duplex"`
			FlowCtl int    `json:"flowCtl"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		p := profiles[0]
		ports, _ := p.decodePortMap(body.PortMap)
		for _, ps := range ports {
			pid, _ := strconv.Atoi(ps)
			en, an := body.Enable, body.ANEn
			f.ports[pid-1].Descr = body.Descr
			f.ports[pid-1].Enable = &en
			f.ports[pid-1].ANEn = &an
			f.ports[pid-1].Speed = body.Speed
			f.ports[pid-1].Duplex = body.Duplex
			f.ports[pid-1].FlowCtl = body.FlowCtl
		}
		writeEnvelope(w, 200, "success", nil)
	case "edit_8021q_pvid":
		var body struct {
			PortMap      string `json:"portMap"`
			PVID         int    `json:"pvid"`
			IngressCheck int    `json:"ingressCheck"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		p := profiles[0]
		ports, _ := p.decodePortMap(body.PortMap)
		for _, ps := range ports {
			pid, _ := strconv.Atoi(ps)
			f.pvids[pid-1].PVID = body.PVID
			f.pvids[pid-1].IngressCheck = body.IngressCheck
		}
		writeEnvelope(w, 200, "success", nil)
	case "poe_edit_portlist":
		var body struct {
			PortList []struct {
				ID       int `json:"id"`
				Type     int `json:"type"`
				Mode     int `json:"mode"`
				Priority int `json:"priority"`
				UserData int `json:"userData"`
			} `json:"portList"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		for _, item := range body.PortList {
			mode, pri := item.Mode, item.Priority
			f.poe[item.ID-1].Type = item.Type
			f.poe[item.ID-1].Mode = &mode
			f.poe[item.ID-1].Priority = &pri
			if mode == 0 {
				f.poe[item.ID-1].UserData = 0
			} else if mode == 1 {
				f.poe[item.ID-1].UserData = 30000
			} else {
				f.poe[item.ID-1].UserData = item.UserData
			}
		}
		writeEnvelope(w, 200, "success", nil)
	case "set_sysinfo":
		var body struct {
			DevName     string `json:"devName"`
			SysLocation string `json:"sysLocation"`
			SysContact  string `json:"sysContact"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.devName = body.DevName
		f.sysLocation = body.SysLocation
		f.sysContact = body.SysContact
		writeEnvelope(w, 200, "success", nil)
	case "edit_mirror_list":
		var body struct {
			Session   int    `json:"session"`
			ObPort    int    `json:"obPort"`
			InPortMap string `json:"inPortMap"`
			EPortMap  string `json:"ePortMap"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mirrorOb = body.ObPort
		f.mirrorIn = body.InPortMap
		f.mirrorE = body.EPortMap
		writeEnvelope(w, 200, "success", nil)
	case "reset_mirror_list":
		f.mirrorOb = 0
		f.mirrorIn = "0"
		f.mirrorE = "0"
		writeEnvelope(w, 200, "success", nil)
	case "set_port_loop":
		var body struct {
			LoopEn int `json:"loopEn"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.loopEn = body.LoopEn
		writeEnvelope(w, 200, "success", nil)
	case "cable_diag_test":
		writeEnvelope(w, 200, "success", nil)
	case "edit_lag_list":
		var body struct {
			ID      int    `json:"id"`
			PortMap string `json:"portMap"`
			Descr   string `json:"descr"`
			State   int    `json:"state"`
			Speed   int    `json:"speed"`
			FlowCtl int    `json:"flowCtl"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		st := body.State
		f.lags[body.ID-1].State = &st
		f.lags[body.ID-1].Descr = body.Descr
		f.lags[body.ID-1].Active = "0x0"
		f.lags[body.ID-1].Inactive = "0x" + strings.ToUpper(body.PortMap)
		f.lags[body.ID-1].Speed = body.Speed
		f.lags[body.ID-1].FlowCtl = body.FlowCtl
		writeEnvelope(w, 200, "success", nil)
	case "reset_lag_list":
		var body struct {
			GID int `json:"gid"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		st := 0
		f.lags[body.GID-1].State = &st
		f.lags[body.GID-1].Active = "0x0"
		f.lags[body.GID-1].Inactive = "0x0"
		writeEnvelope(w, 200, "success", nil)
	case "set_ip":
		var body struct {
			DHCPStatus int    `json:"dhcpStatus"`
			IPAddr     string `json:"ipAddr"`
			NetMask    string `json:"netMask"`
			Gateway    string `json:"gateway"`
			DNSEn      int    `json:"dnsEn"`
			DNSServer1 string `json:"dnsServer1"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.dhcpMode = body.DHCPStatus
		if body.DHCPStatus == 0 {
			f.dhcpIP = body.IPAddr
			f.dhcpMask = body.NetMask
			f.dhcpGW = body.Gateway
		}
		if body.DNSServer1 != "" {
			f.dns1 = body.DNSServer1
		}
		writeEnvelope(w, 200, "success", nil)
	case "save_configure":
		f.savedCfg = f.encodeSavedCfg()
		writeEnvelope(w, 200, "success", nil)
	case "fwupgrade_upload":
		mr, err := r.MultipartReader()
		if err != nil {
			http.Error(w, "bad multipart", http.StatusBadRequest)
			return
		}
		part, err := mr.NextPart()
		if err != nil {
			http.Error(w, "missing part", http.StatusBadRequest)
			return
		}
		n, _ := io.Copy(io.Discard, part)
		f.fwUploadedLen = int(n)
		writeEnvelope(w, 200, "success", nil)
	case "fwupgrade_install":
		var body struct {
			ReqFlag int `json:"reqFlag"`
			SaveCfg int `json:"saveCfg"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.ReqFlag == 1 {
			f.fwInstalled = true
			f.loggedIn = false
		} else {
			f.fwCanceled = true
		}
		writeEnvelope(w, 200, "success", nil)
	case "reboot":
		f.loggedIn = false
		f.uptime = f.rebootUptime
		writeEnvelope(w, 200, "success", nil)
	default:
		http.Error(w, "unknown set cmd: "+cmd, http.StatusBadRequest)
	}
}

func fixtureCreds(user, pass string) switches.Credentials {
	return func(bool) (string, string, error) { return user, pass, nil }
}

func TestDiscoveryMissNeverPromptsCredentials(t *testing.T) {
	for _, tc := range []struct {
		name    string
		handler http.HandlerFunc
	}{
		{"404", func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) }},
		{"400", func(w http.ResponseWriter, r *http.Request) { http.Error(w, "bad", http.StatusBadRequest) }},
		{"html", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("<html>login</html>")) }},
		{"other-product", func(w http.ResponseWriter, r *http.Request) {
			writeEnvelope(w, 200, "success", map[string]string{"productName": "OTHER-SW"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()
			called := false
			_, err := Connect(t.Context(), srv.URL, true, func(bool) (string, string, error) {
				called = true
				return "admin", "secret", nil
			})
			if !errors.Is(err, switches.ErrNoMatch) {
				t.Fatalf("got err=%v, want ErrNoMatch", err)
			}
			if called {
				t.Fatal("credentials callback was invoked on a public family miss")
			}
		})
	}
}

func TestDiscoveryTerminalRejectionsAndLogout(t *testing.T) {
	t.Run("bad password stops dispatch", func(t *testing.T) {
		f := newFixture()
		srv := httptest.NewServer(f)
		defer srv.Close()
		_, err := Connect(t.Context(), srv.URL, true, fixtureCreds("admin", "wrong"))
		if !errors.Is(err, switches.ErrLoginRejected) {
			t.Fatalf("got err=%v, want ErrLoginRejected", err)
		}
	})

	t.Run("unsupported firmware stops dispatch and logs out", func(t *testing.T) {
		f := newFixture()
		f.sysVer = "9.9.9.999"
		srv := httptest.NewServer(f)
		defer srv.Close()
		_, err := Connect(t.Context(), srv.URL, true, fixtureCreds("admin", "fixture-pass"))
		if !errors.Is(err, switches.ErrUnsupported) {
			t.Fatalf("got err=%v, want ErrUnsupported", err)
		}
		if f.logouts != 1 {
			t.Fatalf("logouts=%d, want 1", f.logouts)
		}
	})

	t.Run("bad port layout stops dispatch and logs out", func(t *testing.T) {
		f := newFixture()
		f.badPortLayout = true
		srv := httptest.NewServer(f)
		defer srv.Close()
		_, err := Connect(t.Context(), srv.URL, true, fixtureCreds("admin", "fixture-pass"))
		if !errors.Is(err, switches.ErrUnsupported) {
			t.Fatalf("got err=%v, want ErrUnsupported", err)
		}
		if f.logouts != 1 {
			t.Fatalf("logouts=%d, want 1", f.logouts)
		}
	})
}

func TestSnapshotSharesLAGTableAndRefreshesAfterWriteAttempt(t *testing.T) {
	f := newFixture()
	var mu sync.Mutex
	reads := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("cmd") == "get_lag_list" {
			mu.Lock()
			reads++
			mu.Unlock()
		}
		f.ServeHTTP(w, r)
	}))
	defer srv.Close()
	conn, err := Connect(t.Context(), srv.URL, true, fixtureCreds("admin", "fixture-pass"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	d := conn.Session.(*device)
	ctx := readsnapshot.Scope(t.Context())
	check := func(want int) {
		t.Helper()
		if _, err := d.ConfiguredLAGs(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := d.LinkAggregationConfig(ctx); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		defer mu.Unlock()
		if reads != want {
			t.Fatalf("native LAG reads = %d, want %d", reads, want)
		}
	}
	check(1)
	// An unsuccessful authenticated write still invalidates existing reads.
	if err := d.postJSON(t.Context(), "fixture_unsupported_change", nil, nil, true); err == nil {
		t.Fatal("fixture unexpectedly accepted unknown write")
	}
	check(2)
}

func TestReadOnlyInventoryPaginationAndVerifiedOnly(t *testing.T) {
	f := newFixture()
	f.pageSize = 3
	f.sfpPlugged[9] = "Copper pigtail"
	f.enableDot1QWithDefaultVLAN()
	f.vlans = append(f.vlans, nativeVLANRow{ID: 2, VID: 20, Descr: "SRV", TagMap: "0x100", UntagMap: "0x2"})
	srv := httptest.NewServer(f)
	defer srv.Close()

	ctx := webmgmt.WithVerifiedOnly(t.Context())
	conn, err := Connect(ctx, srv.URL, true, fixtureCreds("admin", "fixture-pass"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	if conn.Draft {
		t.Fatal("hardware-qualified GWN7721P should not be marked Draft")
	}
	if conn.StartupConfigRead != nil || conn.StartupSave != nil {
		t.Fatal("1.0.7.128 must not bind StartupConfigRead/StartupSave because get_cfgfile exports running config")
	}
	if conn.PoEWrite == nil || conn.InterfaceWrite == nil || conn.SystemSettingsWrite == nil || conn.CableTest == nil ||
		conn.VLANWrite == nil || conn.VLANModeWrite == nil || conn.MirroringWrite == nil || conn.LoopConfigWrite == nil ||
		conn.LAGConfigWrite == nil || conn.Reboot == nil || conn.ManagementIPv4Plan == nil || conn.ManagementIPv4Write == nil ||
		conn.FirmwareUpgrade == nil {
		t.Fatal("verified-only should keep all hardware-qualified writers bound")
	}

	sys, err := conn.SystemInfoRead.SystemInfo(ctx)
	if err != nil || sys.ProductName != "GWN7721P" || sys.BaseMAC != "02:00:00:77:21:01" || sys.SerialNumber != "FIXTURE001" {
		t.Fatalf("SystemInfo=%+v err=%v", sys, err)
	}
	inv, err := conn.Inventory.Inventory(ctx)
	if err != nil || len(inv.VLANs) != 2 || len(inv.Interfaces) != 10 {
		t.Fatalf("Inventory=%+v err=%v", inv, err)
	}
	if inv.VLANs[1].ID != 20 || !slices.Equal(inv.VLANs[1].Tagged, []string{"8"}) || !slices.Equal(inv.VLANs[1].Untagged, []string{"1"}) {
		t.Fatalf("VLAN 20=%+v", inv.VLANs[1])
	}
	statuses, err := conn.Status.PortStatus(ctx)
	if err != nil || len(statuses) != 10 {
		t.Fatalf("PortStatus len=%d err=%v", len(statuses), err)
	}
	if statuses[7].Negotiated != "2.5G full" || statuses[8].SFPModule != switches.SFPModuleDAC || statuses[9].SFPModule != switches.SFPModuleEmpty {
		t.Fatalf("unexpected status: p8=%+v p9=%+v p10=%+v", statuses[7], statuses[8], statuses[9])
	}
	poe, err := conn.PoERead.PoE(ctx)
	if err != nil || len(poe) != 8 || poe[0].Priority != 0 || poe[0].PowerLimitWatts != 30 {
		t.Fatalf("PoE=%+v err=%v", poe, err)
	}
	for _, port := range poe {
		if port.Standard != switches.PoE8023at {
			t.Errorf("PoE port %s standard = %q, want 802.3at", port.Port, port.Standard)
		}
	}
	ip, err := conn.ManagementIPv4Read.ManagementIPv4(ctx)
	if err != nil || ip.Mode != switches.IPv4DHCP || ip.Effective.Address != "192.0.2.10/24" || !slices.Equal(ip.NameServers, []string{"192.0.2.1"}) {
		t.Fatalf("ManagementIPv4=%+v err=%v", ip, err)
	}
	snmp, err := conn.SNMPRead.SNMPConfig(ctx)
	if err != nil || snmp.Enabled || snmp.CommunityCount != 2 {
		t.Fatalf("SNMP=%+v err=%v", snmp, err)
	}
	rawSNMP, _ := json.Marshal(snmp)
	if strings.Contains(string(rawSNMP), "secret-ro") || strings.Contains(string(rawSNMP), "secret-rw") {
		t.Fatalf("SNMP JSON leaked community strings: %s", rawSNMP)
	}
	if _, err := conn.Counters.PortCounters(ctx); err != nil {
		t.Fatal(err)
	}
	tree, err := conn.STP.SpanningTree(ctx)
	if err != nil || len(tree.Ports) != 10 {
		t.Fatalf("SpanningTree=%+v err=%v", tree, err)
	}
	if port := tree.Ports[0]; port.Role != "Designated Port" || port.RoleKind != switches.STPPortRoleDesignated ||
		port.State != "Forwarding" || port.StateKind != switches.STPPortStateForwarding {
		t.Errorf("expected the native label and typed designated role for port 1, got %+v", port)
	}
	if port := tree.Ports[7]; port.Role != "Root Port" || port.RoleKind != switches.STPPortRoleRoot {
		t.Errorf("expected the native label and typed root role for port 8, got %+v", port)
	}
	if port := tree.Ports[1]; port.Role != "Disabled Port" || port.RoleKind != switches.STPPortRoleDisabled ||
		port.StateKind != switches.STPPortStateDisabled {
		t.Errorf("expected the native label and typed disabled role for port 2, got %+v", port)
	}
	if _, err := conn.LLDP.LLDPNeighbors(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Loop.LoopProtection(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.IGMP.IGMPSnooping(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.DHCPConfigRead.DHCPSnoopingConfig(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.StormControlRead.StormControl(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.PortQoSRead.PortQoS(ctx); err != nil {
		t.Fatal(err)
	}
	if j, err := conn.JumboFrames.JumboFrames(ctx); err != nil || j.FrameSizeBytes != 9216 {
		t.Fatalf("JumboFrames=%+v err=%v", j, err)
	}
	if cfg, err := conn.Backup.NativeBackup(ctx); err != nil || !bytes.HasPrefix(cfg, cfgFileHeader) {
		t.Fatalf("NativeBackup=%x err=%v", cfg[:min(len(cfg), 8)], err)
	}
	if f.writes != 0 {
		t.Fatalf("read-only pass issued %d writes", f.writes)
	}
}

func TestStalledPaginationRejected(t *testing.T) {
	f := newFixture()
	f.pageSize = 3
	srv := httptest.NewServer(f)
	defer srv.Close()
	conn, err := Connect(t.Context(), srv.URL, true, fixtureCreds("admin", "fixture-pass"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	f.mu.Lock()
	f.stallPaging = true
	f.mu.Unlock()
	if _, err := conn.Status.PortStatus(t.Context()); err == nil {
		t.Fatal("expected stalled pagination error")
	}
}

func TestVLANModeAndVLANWriteTransitions(t *testing.T) {
	f := newFixture()
	srv := httptest.NewServer(f)
	defer srv.Close()
	conn, err := Connect(t.Context(), srv.URL, true, fixtureCreds("admin", "fixture-pass"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx := t.Context()

	// Creating VLAN before enabling 802.1Q must fail with ErrConflict.
	name := "Lab"
	if _, err := conn.Mutate(ctx, switches.Mutation{
		Resource: "vlan", Action: "create", VLAN: &switches.VLANIntent{ID: 30, Name: &name},
	}, true); !errors.Is(err, switches.ErrConflict) {
		t.Fatalf("create before 802.1Q: got %v, want ErrConflict", err)
	}

	// Dry-run enable 802.1Q sends zero writes.
	enableReq := switches.Mutation{Resource: "vlan_mode", Action: "enable", VLANMode: &switches.VLANModeIntent{Mode: "802.1q"}}
	res, err := conn.Mutate(ctx, enableReq, false)
	if err != nil || !res.Changed || f.writes != 0 {
		t.Fatalf("dry-run vlan_mode: res=%+v err=%v writes=%d", res, err, f.writes)
	}
	// Apply enable 802.1Q and verify no-op reapply.
	if res, err = conn.Mutate(ctx, enableReq, true); err != nil || !res.Changed || f.writes != 1 {
		t.Fatalf("apply vlan_mode: res=%+v err=%v writes=%d", res, err, f.writes)
	}
	if res, err = conn.Mutate(ctx, enableReq, true); err != nil || res.Changed || f.writes != 1 {
		t.Fatalf("noop vlan_mode: res=%+v err=%v writes=%d", res, err, f.writes)
	}

	// Create VLAN 30 with port 1 untagged, port 8 tagged.
	tagged, untagged := []string{"8"}, []string{"1"}
	createReq := switches.Mutation{
		Resource: "vlan", Action: "create",
		VLAN: &switches.VLANIntent{ID: 30, Name: &name, Tagged: &tagged, Untagged: &untagged},
	}
	if res, err = conn.Mutate(ctx, createReq, false); err != nil || !res.Changed || f.writes != 1 {
		t.Fatalf("dry-run create vlan: res=%+v err=%v writes=%d", res, err, f.writes)
	}
	if res, err = conn.Mutate(ctx, createReq, true); err != nil || !res.Changed || f.writes != 2 {
		t.Fatalf("apply create vlan: res=%+v err=%v writes=%d", res, err, f.writes)
	}

	// Set port 1 PVID to 30, then verify VLAN 30 deletion is blocked while in use as PVID.
	pvid30 := 30
	if _, err := conn.Mutate(ctx, switches.Mutation{
		Resource: "interface", Action: "update",
		Interface: &switches.InterfaceIntent{Port: "1", PVID: &pvid30},
	}, true); err != nil {
		t.Fatalf("set PVID 30: %v", err)
	}
	if _, err := conn.Mutate(ctx, switches.Mutation{
		Resource: "vlan", Action: "delete", VLAN: &switches.VLANIntent{ID: 30},
	}, true); !errors.Is(err, switches.ErrConflict) {
		t.Fatalf("delete in-use PVID VLAN: got %v, want ErrConflict", err)
	}

	// Protected VLAN 1 cannot be deleted.
	if _, err := conn.Mutate(ctx, switches.Mutation{
		Resource: "vlan", Action: "delete", VLAN: &switches.VLANIntent{ID: 1},
	}, true); !errors.Is(err, switches.ErrConflict) {
		t.Fatalf("delete VLAN 1: got %v, want ErrConflict", err)
	}

	// Move PVID back to 1, then delete VLAN 30.
	pvid1 := 1
	if _, err := conn.Mutate(ctx, switches.Mutation{
		Resource: "interface", Action: "update",
		Interface: &switches.InterfaceIntent{Port: "1", PVID: &pvid1},
	}, true); err != nil {
		t.Fatalf("restore PVID 1: %v", err)
	}
	if res, err = conn.Mutate(ctx, switches.Mutation{
		Resource: "vlan", Action: "delete", VLAN: &switches.VLANIntent{ID: 30},
	}, true); err != nil || !res.Changed {
		t.Fatalf("delete VLAN 30: res=%+v err=%v", res, err)
	}
}

func TestInterfacePoESystemMirrorLoopAndCableWrites(t *testing.T) {
	origPoll := cablePollInterval
	cablePollInterval = time.Millisecond
	defer func() { cablePollInterval = origPoll }()

	f := newFixture()
	srv := httptest.NewServer(f)
	defer srv.Close()
	conn, err := Connect(t.Context(), srv.URL, true, fixtureCreds("admin", "fixture-pass"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx := t.Context()

	// Interface description & admin down/up on spare port 1.
	desc := "lab-spare"
	off := false
	res, err := conn.Mutate(ctx, switches.Mutation{
		Resource: "interface", Action: "update",
		Interface: &switches.InterfaceIntent{Port: "1", Description: &desc, Enabled: &off},
	}, true)
	if err != nil || !res.Changed {
		t.Fatalf("interface update port 1: res=%+v err=%v", res, err)
	}
	// Refuses disabling sole active uplink port 8.
	if _, err := conn.Mutate(ctx, switches.Mutation{
		Resource: "interface", Action: "update",
		Interface: &switches.InterfaceIntent{Port: "8", Enabled: &off},
	}, true); !errors.Is(err, switches.ErrConflict) {
		t.Fatalf("disable sole active link: got %v, want ErrConflict", err)
	}
	// Re-enable port 1 so cable test can run.
	on := true
	if _, err := conn.Mutate(ctx, switches.Mutation{
		Resource: "interface", Action: "update",
		Interface: &switches.InterfaceIntent{Port: "1", Enabled: &on},
	}, true); err != nil {
		t.Fatalf("re-enable port 1: %v", err)
	}

	// PoE priority + disable + re-enable; manual watt cap rejected (native mode=3 is FORCED_ON).
	priHigh, limit15 := 2, 15
	if _, err := conn.Mutate(ctx, switches.Mutation{
		Resource: "poe_ports", Action: "update",
		PoE: &switches.PoEIntent{Port: "1", PowerLimitWatts: &limit15},
	}, false); !errors.Is(err, switches.ErrUnsupported) {
		t.Fatalf("PoE manual limit: got %v, want ErrUnsupported", err)
	}
	if res, err = conn.Mutate(ctx, switches.Mutation{
		Resource: "poe_ports", Action: "update",
		PoE: &switches.PoEIntent{Port: "1", Priority: &priHigh},
	}, true); err != nil || !res.Changed {
		t.Fatalf("PoE priority update: res=%+v err=%v", res, err)
	}
	gotPoE, err := conn.PoERead.PoE(ctx)
	if err != nil || gotPoE[0].Priority != 2 || gotPoE[0].PowerLimitMode != "auto" || gotPoE[0].PowerLimitWatts != 30 {
		t.Fatalf("PoE readback=%+v err=%v", gotPoE[0], err)
	}
	if res, err = conn.Mutate(ctx, switches.Mutation{
		Resource: "poe_ports", Action: "update",
		PoE: &switches.PoEIntent{Port: "1", Enabled: &off},
	}, true); err != nil || !res.Changed {
		t.Fatalf("PoE disable: res=%+v err=%v", res, err)
	}
	if res, err = conn.Mutate(ctx, switches.Mutation{
		Resource: "poe_ports", Action: "update",
		PoE: &switches.PoEIntent{Port: "1", Enabled: &on},
	}, true); err != nil || !res.Changed {
		t.Fatalf("PoE re-enable: res=%+v err=%v", res, err)
	}
	// Critical priority (3) rejected as unsupported.
	priCrit := 3
	if _, err := conn.Mutate(ctx, switches.Mutation{
		Resource: "poe_ports", Action: "update",
		PoE: &switches.PoEIntent{Port: "1", Priority: &priCrit},
	}, false); !errors.Is(err, switches.ErrUnsupported) {
		t.Fatalf("PoE critical priority: got %v, want ErrUnsupported", err)
	}
	// Uncertain outcome when switch drops PoE write silently.
	f.mu.Lock()
	f.dropNextWrite = true
	f.mu.Unlock()
	if _, err := conn.Mutate(ctx, switches.Mutation{
		Resource: "poe_ports", Action: "update",
		PoE: &switches.PoEIntent{Port: "1", Enabled: &off},
	}, true); !errors.Is(err, switches.ErrApplyUncertain) {
		t.Fatalf("dropped PoE write: got %v, want ErrApplyUncertain", err)
	}

	// System settings update.
	loc := "bench-1"
	if res, err = conn.Mutate(ctx, switches.Mutation{
		Resource: "system_settings", Action: "update",
		SystemSettings: &switches.SystemSettingsIntent{SystemSettings: switches.SystemSettings{Location: &loc}},
	}, true); err != nil || !res.Changed {
		t.Fatalf("system settings: res=%+v err=%v", res, err)
	}

	// Mirroring set and clear.
	dest, srcs := "2", []string{"1"}
	if res, err = conn.Mutate(ctx, switches.Mutation{
		Resource: "mirror_sessions", Action: "update",
		Mirror: &switches.MirrorIntent{ID: 1, DestinationPort: &dest, RXSourcePorts: &srcs},
	}, true); err != nil || !res.Changed {
		t.Fatalf("mirror set: res=%+v err=%v", res, err)
	}
	if res, err = conn.Mutate(ctx, switches.Mutation{
		Resource: "mirror_sessions", Action: "update",
		Mirror: &switches.MirrorIntent{ID: 1, Enabled: &off},
	}, true); err != nil || !res.Changed {
		t.Fatalf("mirror clear: res=%+v err=%v", res, err)
	}

	// Loop detection enable and disable.
	if res, err = conn.Mutate(ctx, switches.Mutation{
		Resource: "loop_detection", Action: "update",
		LoopDetection: &switches.LoopDetectionIntent{Enabled: &on},
	}, true); err != nil || !res.Changed {
		t.Fatalf("loop enable: res=%+v err=%v", res, err)
	}

	// Cable test on idle copper port 1 succeeds; SFP+ port 9 rejected; live port 8 rejected.
	cable, err := conn.CableTest.CableTest(ctx, "1")
	if err != nil || cable.Port != "1" || cable.Status != "open" || cable.FaultMeters == nil || *cable.FaultMeters != 12 {
		t.Fatalf("cable test port 1: %+v err=%v", cable, err)
	}
	if _, err := conn.CableTest.CableTest(ctx, "9"); !errors.Is(err, switches.ErrUnsupported) {
		t.Fatalf("cable test SFP+ port 9: got %v, want ErrUnsupported", err)
	}
	if _, err := conn.CableTest.CableTest(ctx, "8"); !errors.Is(err, switches.ErrConflict) {
		t.Fatalf("cable test active port 8: got %v, want ErrConflict", err)
	}
}

func TestPortBitmapValidation(t *testing.T) {
	p := profiles[0]
	for _, bad := range []string{"", "0x1", "0x800", "xyz"} {
		if _, err := p.decodePortMap(bad); err == nil {
			t.Errorf("decodePortMap(%q) succeeded, want error", bad)
		}
	}
	got, err := p.decodePortMap("0x7FE")
	if err != nil || len(got) != 10 || got[0] != "1" || got[9] != "10" {
		t.Fatalf("decodePortMap(0x7FE) = %v, %v", got, err)
	}
	hexStr, err := p.encodePortMap([]string{"1", "8", "10"})
	if err != nil || hexStr != fmt.Sprintf("%x", (1<<1)|(1<<8)|(1<<10)) {
		t.Fatalf("encodePortMap = %q, %v", hexStr, err)
	}
}

func TestStaticLAGManagementIPv4AndReboot(t *testing.T) {
	origPoll, origWindow := rebootPollInterval, rebootVerifyWindow
	rebootPollInterval = 5 * time.Millisecond
	rebootVerifyWindow = 500 * time.Millisecond
	defer func() {
		rebootPollInterval = origPoll
		rebootVerifyWindow = origWindow
	}()

	f := newFixture()
	srv := httptest.NewServer(f)
	defer srv.Close()
	conn, err := Connect(t.Context(), srv.URL, true, fixtureCreds("admin", "fixture-pass"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx := t.Context()

	// LACP rejected as unsupported.
	lacp := switches.LAGModeLACP
	if _, err := conn.LAGConfigWrite.MutateLAG(ctx, switches.LAGIntent{
		ID: "LAG1", Mode: &lacp, Members: &[]string{"1", "2"},
	}, false); !errors.Is(err, switches.ErrUnsupported) {
		t.Fatalf("LACP mode: got %v, want ErrUnsupported", err)
	}
	// Mixed copper + SFP+ rejected.
	static := switches.LAGModeStatic
	if _, err := conn.LAGConfigWrite.MutateLAG(ctx, switches.LAGIntent{
		ID: "LAG1", Mode: &static, Members: &[]string{"1", "9"},
	}, false); !errors.Is(err, switches.ErrInvalidRequest) {
		t.Fatalf("mixed media LAG: got %v, want ErrInvalidRequest", err)
	}
	// Sole active uplink port 8 rejected.
	if _, err := conn.LAGConfigWrite.MutateLAG(ctx, switches.LAGIntent{
		ID: "LAG1", Mode: &static, Members: &[]string{"1", "8"},
	}, false); !errors.Is(err, switches.ErrConflict) {
		t.Fatalf("sole active link in LAG: got %v, want ErrConflict", err)
	}
	// Create static LAG1 on ports 1 and 2, verify readback + port 1 protection, then reset.
	res, err := conn.LAGConfigWrite.MutateLAG(ctx, switches.LAGIntent{
		ID: "LAG1", Mode: &static, Members: &[]string{"1", "2"},
	}, true)
	if err != nil || !res.Changed {
		t.Fatalf("create static LAG1: res=%+v err=%v", res, err)
	}
	desc := "blocked"
	if _, err := conn.Mutate(ctx, switches.Mutation{
		Resource: "interface", Action: "update",
		Interface: &switches.InterfaceIntent{Port: "1", Description: &desc},
	}, false); !errors.Is(err, switches.ErrConflict) {
		t.Fatalf("edit port in LAG: got %v, want ErrConflict", err)
	}
	disabled := switches.LAGModeDisabled
	if res, err = conn.LAGConfigWrite.MutateLAG(ctx, switches.LAGIntent{
		ID: "LAG1", Mode: &disabled,
	}, true); err != nil || !res.Changed {
		t.Fatalf("reset LAG1: res=%+v err=%v", res, err)
	}

	// Management IPv4 plan & same-host static apply.
	modeStatic, addr, gw := switches.IPv4Static, "192.0.2.10/24", "192.0.2.1"
	plan, err := conn.ManagementIPv4Plan.PlanManagementIPv4(ctx, switches.ManagementIPv4Intent{
		Mode: &modeStatic, Address: &addr, Gateway: &gw,
	})
	if err != nil || !plan.Changed {
		t.Fatalf("plan static IPv4: res=%+v err=%v", plan, err)
	}
	// Apply DHCP -> static keeping loopback address unchanged via VerifyAddress="" (same host).
	modeDHCP := switches.IPv4DHCP
	applied, err := conn.ManagementIPv4Write.ApplyManagementIPv4(ctx, switches.ManagementIPv4Intent{
		Mode: &modeDHCP,
	})
	if err != nil || applied.Changed {
		t.Fatalf("noop DHCP IPv4: res=%+v err=%v", applied, err)
	}

	// Normal reboot verifies fresh lower uptime on same device.
	rb, err := conn.Reboot.Reboot(ctx)
	if err != nil || rb.UptimeBeforeSeconds != 1200 || rb.UptimeAfterSeconds != 15 {
		t.Fatalf("Reboot=%+v err=%v", rb, err)
	}
}

func TestStartupConfigAndSaveStartup(t *testing.T) {
	f := newFixture()
	srv := httptest.NewServer(f)
	defer srv.Close()
	conn, err := Connect(t.Context(), srv.URL, true, fixtureCreds("admin", "fixture-pass"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx := t.Context()
	dev := conn.Session.(*device)

	// Before saving, startup config has 802.1Q disabled -> empty VLAN list.
	sc, err := dev.StartupConfig(ctx)
	if err != nil || len(sc.VLANs) != 0 {
		t.Fatalf("initial StartupConfig=%+v err=%v", sc, err)
	}
	// Enable 802.1Q and create VLAN 30 in running memory ONLY (not saved yet).
	if _, err := conn.Mutate(ctx, switches.Mutation{
		Resource: "vlan_mode", Action: "enable", VLANMode: &switches.VLANModeIntent{Mode: "802.1q"},
	}, true); err != nil {
		t.Fatal(err)
	}
	name := "Lab30"
	tagged, untagged := []string{"2"}, []string{"1"}
	if _, err := conn.Mutate(ctx, switches.Mutation{
		Resource: "vlan", Action: "create",
		VLAN: &switches.VLANIntent{ID: 30, Name: &name, Tagged: &tagged, Untagged: &untagged},
	}, true); err != nil {
		t.Fatal(err)
	}
	// StartupConfig must still show old saved state (empty VLANs) before SaveStartup.
	sc, err = dev.StartupConfig(ctx)
	if err != nil || len(sc.VLANs) != 0 {
		t.Fatalf("unsaved StartupConfig=%+v err=%v", sc, err)
	}
	// SaveStartup writes flash and independently verifies all 4 resource groups.
	saveRes, err := dev.SaveStartup(ctx)
	if err != nil || len(saveRes.VerifiedResources) != 4 {
		t.Fatalf("SaveStartup=%+v err=%v", saveRes, err)
	}
	sc, err = dev.StartupConfig(ctx)
	if err != nil || len(sc.VLANs) != 2 || sc.VLANs[1].ID != 30 || sc.VLANs[1].Name != "Lab30" ||
		!slices.Equal(sc.VLANs[1].Tagged, []string{"2"}) || !slices.Equal(sc.VLANs[1].Untagged, []string{"1"}) {
		t.Fatalf("saved StartupConfig=%+v err=%v", sc, err)
	}
	// Corrupt startup binary is rejected cleanly.
	if _, err := decodeCfgFile([]byte("bad-header"), profiles[0]); err == nil {
		t.Fatal("expected corrupt cfgfile header error")
	}
	// Dropped save returns ErrApplyUncertain because saved flash contradicts running state.
	loc := "unsaved-loc"
	if _, err := conn.Mutate(ctx, switches.Mutation{
		Resource: "system_settings", Action: "update",
		SystemSettings: &switches.SystemSettingsIntent{SystemSettings: switches.SystemSettings{Location: &loc}},
	}, true); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.dropNextWrite = true
	f.mu.Unlock()
	if _, err := dev.SaveStartup(ctx); !errors.Is(err, switches.ErrApplyUncertain) {
		t.Fatalf("dropped save: got %v, want ErrApplyUncertain", err)
	}
}

func makeFixtureGWNImage(version string, payload []byte) []byte {
	buf := make([]byte, gwnxHeaderSize+len(payload))
	copy(buf[:4], gwnxMagic)
	copy(buf[20:36], version)
	binary.LittleEndian.PutUint32(buf[36:40], gwnxHeaderSize)
	binary.LittleEndian.PutUint32(buf[40:44], uint32(len(payload)))
	binary.LittleEndian.PutUint32(buf[44:48], crc32.ChecksumIEEE(payload))
	binary.LittleEndian.PutUint32(buf[56:60], gwnxFamilyID)
	copy(buf[gwnxHeaderSize:], payload)
	return buf
}

type readWriteSeekerBuffer struct {
	*bytes.Reader
}

func (b *readWriteSeekerBuffer) Write([]byte) (int, error) { return 0, errors.New("read-only") }

func TestFirmwarePrepareAndDeploy(t *testing.T) {
	f := newFixture()
	srv := httptest.NewServer(f)
	defer srv.Close()
	conn, err := Connect(t.Context(), srv.URL, true, fixtureCreds("admin", "fixture-pass"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx := t.Context()

	// Same-version image returns nil plan (up_to_date) without uploading.
	sameImg := makeFixtureGWNImage("1.0.7.129", []byte("payload-129"))
	plan, err := conn.FirmwareUpgrade.PrepareFirmware(ctx, switches.FirmwareFile, true, &readWriteSeekerBuffer{bytes.NewReader(sameImg)})
	if err != nil || plan != nil {
		t.Fatalf("same-version PrepareFirmware = %+v, %v; want nil, nil", plan, err)
	}

	// Corrupt CRC32 rejected cleanly.
	badImg := makeFixtureGWNImage("1.0.7.130", []byte("payload-130"))
	badImg[len(badImg)-1] ^= 0xff
	if _, err := conn.FirmwareUpgrade.PrepareFirmware(ctx, switches.FirmwareFile, true, &readWriteSeekerBuffer{bytes.NewReader(badImg)}); !errors.Is(err, switches.ErrInvalidRequest) {
		t.Fatalf("corrupt CRC PrepareFirmware = %v, want ErrInvalidRequest", err)
	}

	// Valid 1.0.7.130 image prepares cleanly without writing to the switch.
	img129 := makeFixtureGWNImage("1.0.7.130", []byte("payload-130-valid"))
	plan, err = conn.FirmwareUpgrade.PrepareFirmware(ctx, switches.FirmwareFile, true, &readWriteSeekerBuffer{bytes.NewReader(img129)})
	if err != nil || plan == nil || plan.TargetBuild != "1.0.7.130" || plan.CurrentBuild != "1.0.7.129" || f.writes != 0 {
		t.Fatalf("valid PrepareFirmware = %+v, err=%v, writes=%d", plan, err, f.writes)
	}

	// Device verify rejection (fwStatus=3) sends cancel (reqFlag=0) and does not install.
	f.mu.Lock()
	f.fwVerifyStatus = 3
	f.mu.Unlock()
	if err := conn.FirmwareUpgrade.DeployFirmware(ctx, *plan, bytes.NewReader(img129), func([]byte) error { return nil }); !errors.Is(err, switches.ErrConflict) || !f.fwCanceled || f.fwInstalled {
		t.Fatalf("rejected verify: err=%v canceled=%v installed=%v", err, f.fwCanceled, f.fwInstalled)
	}

	// Successful deploy backs up config, uploads exact bytes, verifies, and commits install.
	f.mu.Lock()
	f.fwVerifyStatus = 0
	f.fwCanceled = false
	f.mu.Unlock()
	var backupSaved []byte
	if err := conn.FirmwareUpgrade.DeployFirmware(ctx, *plan, bytes.NewReader(img129), func(b []byte) error {
		backupSaved = append([]byte(nil), b...)
		return nil
	}); err != nil {
		t.Fatalf("DeployFirmware: %v", err)
	}
	if !bytes.HasPrefix(backupSaved, cfgFileHeader) || f.fwUploadedLen != len(img129) || !f.fwInstalled {
		t.Fatalf("deploy state: backup=%d uploaded=%d/%d installed=%v", len(backupSaved), f.fwUploadedLen, len(img129), f.fwInstalled)
	}
}

var _ = context.Background
