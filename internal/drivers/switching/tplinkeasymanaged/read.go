package tplinkeasymanaged

import (
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
)

type port struct {
	admin, speed, duplex, flow, ability, lag int
	pvid, ingress                            int
	link, linkSpeed, linkDuplex, linkFlow    int
	loopState                                int
	label                                    string
}

type vlan struct {
	id, slot         int
	name             string
	tagged, untagged uint64 // the VLAN UI uses bit N for physical port N
}

type state struct {
	ports      []port
	vlans      map[int]vlan
	limit      int
	management int
	ip         switches.ManagementIPv4
}

func (p profile) readState(ctx context.Context, read pageReader) (state, error) {
	page, err := read(ctx, vlanPage)
	if err != nil {
		return state{}, err
	}
	var limit, mode, management, layout int
	var table struct {
		Count int
	}
	var pvids, ingress []int
	for _, field := range []struct {
		name string
		dest any
	}{
		{"portMaxNum", &layout}, {"vlan1qMaxNum", &limit}, {"vlanState", &mode},
		{"vlan_ds", &table}, {"pvids", &pvids}, {"ingressChecks", &ingress}, {"mgmtVid", &management},
	} {
		if err := parseData(page, field.name, field.dest); err != nil {
			return state{}, err
		}
	}
	if layout != p.ports || mode != 2 || limit != 32 || table.Count < 1 || table.Count > limit ||
		!validVLAN(management) || !enumRow(pvids, p.ports, 1, 4094) || !enumRow(ingress, p.ports, 0, 1) {
		return state{}, fmt.Errorf("invalid or unsupported TP-Link 802.1Q capture layout")
	}
	payload, err := read(ctx, vlanData)
	if err != nil {
		return state{}, err
	}
	vlans, err := parseVLANs(payload, p.ports, table.Count, limit)
	if err != nil {
		return state{}, err
	}
	if vlans[1].id != 1 || vlans[management].id != management {
		return state{}, fmt.Errorf("TP-Link capture is missing its default or management VLAN")
	}
	ipPageData, err := read(ctx, ipPage)
	if err != nil {
		return state{}, err
	}
	ipv4, err := parseManagementIPv4(ipPageData, management)
	if err != nil {
		return state{}, err
	}
	// Read carrier and loop state last, after the VLAN and management tables,
	// so callers can use the freshest observations before sending a write.
	ports, err := p.readPorts(ctx, read)
	if err != nil {
		return state{}, err
	}
	for i := range ports {
		ports[i].pvid, ports[i].ingress = pvids[i], ingress[i]
	}
	return state{ports: ports, vlans: vlans, limit: limit, management: management, ip: ipv4}, nil
}

func parseVLANs(payload []byte, ports, count, limit int) (map[int]vlan, error) {
	rows := strings.Split(strings.TrimSuffix(strings.TrimSpace(string(payload)), ";"), ";")
	if len(rows) != count {
		return nil, fmt.Errorf("incomplete TP-Link VLAN table")
	}
	table := make(map[int]vlan, count)
	slots := make(map[int]bool, count)
	physicalMask := (uint64(1)<<(ports+1) - 1) &^ 1
	for _, row := range rows {
		fields := strings.Split(row, ",")
		if len(fields) != 6 {
			return nil, fmt.Errorf("invalid TP-Link VLAN row")
		}
		slot, slotErr := strconv.Atoi(fields[0])
		id, idErr := strconv.Atoi(fields[1])
		_, memberErr := strconv.ParseUint(fields[3], 10, 32)
		tagged, tagErr := strconv.ParseUint(fields[4], 10, 32)
		untagged, untagErr := strconv.ParseUint(fields[5], 10, 32)
		if slotErr != nil || idErr != nil || memberErr != nil || tagErr != nil || untagErr != nil ||
			!validVLAN(id) || slot < 1 || slot > limit || slots[slot] || table[id].id != 0 ||
			tagged&untagged != 0 || (tagged|untagged)&^physicalMask != 0 {
			return nil, fmt.Errorf("invalid TP-Link VLAN index or membership")
		}
		slots[slot] = true
		table[id] = vlan{id: id, slot: slot, name: fields[2], tagged: tagged, untagged: untagged}
	}
	return table, nil
}

func (p profile) readPorts(ctx context.Context, read pageReader) ([]port, error) {
	page, err := read(ctx, portPage)
	if err != nil {
		return nil, err
	}
	var layout, loopStates []int
	var config struct {
		Admin   []int `json:"state"`
		Speed   []int `json:"spd_cfg"`
		Duplex  []int `json:"mode_cfg"`
		Flow    []int `json:"fc_cfg"`
		Ability []int `json:"ability"`
		LAG     []int `json:"trunk_info"`
	}
	if err := parseData(page, "max_port_num", &layout); err != nil {
		return nil, err
	}
	if err := parseData(page, "all_info", &config); err != nil {
		return nil, err
	}
	if err := parseData(page, "portState", &loopStates); err != nil {
		return nil, err
	}
	// The stock port selector disables ports in states 1 (blocked) and 2 (loop detected).
	if len(layout) != 1 || layout[0] != p.ports ||
		!enumRow(config.Admin, p.ports, 0, 1) || !enumRow(config.Speed, p.ports, 0, 3) ||
		!enumRow(config.Duplex, p.ports, 0, 2) || !enumRow(config.Flow, p.ports, 0, 1) ||
		!enumRow(config.Ability, p.ports, 0, 31) || !enumRow(config.LAG, p.ports, 0, p.lags) ||
		!enumRow(loopStates, p.ports, 0, 2) {
		return nil, fmt.Errorf("invalid TP-Link port configuration layout")
	}
	labels := make([]string, p.ports)
	if p.omadaV2 {
		if err := parseData(page, "port_name", &labels); err != nil {
			return nil, err
		}
		if len(labels) != p.ports {
			return nil, fmt.Errorf("invalid TP-Link port name layout")
		}
	}
	payload, err := read(ctx, portData)
	if err != nil {
		return nil, err
	}
	rows := strings.Split(strings.TrimSuffix(strings.TrimSpace(string(payload)), "&"), "&")
	if len(rows) != 4 {
		return nil, fmt.Errorf("invalid TP-Link port status table")
	}
	var runtime [4][]int
	for i, row := range rows {
		for _, field := range strings.Split(strings.TrimSuffix(row, ","), ",") {
			value, err := strconv.Atoi(field)
			if err != nil {
				return nil, fmt.Errorf("invalid TP-Link port status value")
			}
			runtime[i] = append(runtime[i], value)
		}
		if !enumRow(runtime[i], p.ports, 0, [...]int{1, 3, 2, 1}[i]) {
			return nil, fmt.Errorf("invalid TP-Link port status layout")
		}
	}
	result := make([]port, p.ports)
	for i := range result {
		result[i] = port{
			admin: config.Admin[i], speed: config.Speed[i], duplex: config.Duplex[i], flow: config.Flow[i],
			ability: config.Ability[i], lag: config.LAG[i], label: labels[i],
			link: runtime[0][i], linkSpeed: runtime[1][i], linkDuplex: runtime[2][i], linkFlow: runtime[3][i],
			loopState: loopStates[i],
		}
		if result[i].link == 1 && (result[i].linkSpeed == 0 || result[i].linkDuplex == 2 || result[i].admin == 0) {
			return nil, fmt.Errorf("inconsistent TP-Link operational port status")
		}
	}
	return result, nil
}

func enumRow(row []int, count, min, max int) bool {
	return len(row) == count && !slices.ContainsFunc(row, func(value int) bool { return value < min || value > max })
}

func validVLAN(id int) bool { return id >= 1 && id <= 4094 }

func parseManagementIPv4(page []byte, management int) (switches.ManagementIPv4, error) {
	var ip struct {
		State   *int
		VLAN    int
		MaxVLAN int
		AutoDNS *int     `json:"autodnsstate"`
		IP      []string `json:"ipStr"`
		Mask    []string `json:"netmaskStr"`
		Gateway []string `json:"gatewayStr"`
		DNS     []string `json:"dnsStr"`
	}
	if err := parseData(page, "ip_ds", &ip); err != nil {
		return switches.ManagementIPv4{}, err
	}
	// The stock ip_ds renderer emits vlan:1 regardless of the management
	// VID. The VLAN settings page supplies the actual management VID.
	if ip.State == nil || *ip.State < 0 || *ip.State > 1 || ip.AutoDNS == nil || *ip.AutoDNS < 0 || *ip.AutoDNS > 1 ||
		ip.MaxVLAN != 4094 || ip.VLAN != 1 || len(ip.IP) != 1 || len(ip.Mask) != 1 || len(ip.Gateway) != 1 || len(ip.DNS) != 1 {
		return switches.ManagementIPv4{}, fmt.Errorf("invalid TP-Link management IPv4 configuration")
	}
	result := switches.ManagementIPv4{Mode: switches.IPv4Static, Interface: fmt.Sprintf("Vlan%d", management), NameServers: []string{}}
	dhcp := *ip.State == 1
	if dhcp {
		result.Mode = switches.IPv4DHCP
	}
	mask, err := netip.ParseAddr(ip.Mask[0])
	addr, addressErr := netip.ParseAddr(ip.IP[0])
	if err != nil || !mask.Is4() || addressErr != nil || !addr.Is4() {
		return switches.ManagementIPv4{}, fmt.Errorf("invalid TP-Link management address or subnet mask")
	}
	maskBytes := mask.As4()
	ones, bits := net.IPMask(maskBytes[:]).Size()
	gateway := ip.Gateway[0]
	if gateway == "0.0.0.0" {
		gateway = ""
	}
	gatewayAddr, _ := netip.ParseAddr(gateway)
	if bits != 32 || (gateway != "" && !managementIPv4Host(gatewayAddr)) {
		return switches.ManagementIPv4{}, fmt.Errorf("invalid TP-Link management subnet mask or gateway")
	}
	if ones > 0 && managementIPv4Host(addr) {
		prefix := netip.PrefixFrom(addr, ones)
		if !dhcp {
			addressBytes := addr.As4()
			broadcast := binary.BigEndian.Uint32(addressBytes[:])|binary.BigEndian.Uint32(maskBytes[:]) == ^uint32(0)
			if addr == prefix.Masked().Addr() || broadcast {
				return switches.ManagementIPv4{}, fmt.Errorf("TP-Link static management address is the subnet or broadcast address")
			}
		}
		result.Effective = &switches.IPv4Network{Address: prefix.String(), Gateway: gateway}
	} else if !(dhcp && addr.IsUnspecified() && gateway == "") {
		return switches.ManagementIPv4{}, fmt.Errorf("invalid TP-Link management host address")
	}
	if !dhcp {
		configured := *result.Effective
		result.Configured = &configured
	}
	// With automatic DNS, the form's single DNS field does not establish a configured server.
	if dhcp && *ip.AutoDNS == 1 {
		result.DNSEnabled = true
	} else if dns := ip.DNS[0]; dns != "" && dns != "0.0.0.0" {
		dnsAddr, _ := netip.ParseAddr(dns)
		if !managementIPv4Host(dnsAddr) {
			return switches.ManagementIPv4{}, fmt.Errorf("invalid TP-Link management DNS server")
		}
		result.NameServers = append(result.NameServers, dns)
		result.DNSEnabled = true
	}
	return result, nil
}

func managementIPv4Host(addr netip.Addr) bool {
	return addr.Is4() && addr.As4()[0] != 0 && (addr.IsGlobalUnicast() || addr.IsLinkLocalUnicast())
}

func (v vlan) value(ports int) switches.VLAN {
	tagged, untagged := []string{}, []string{}
	for n := 1; n <= ports; n++ {
		if v.tagged&(1<<n) != 0 {
			tagged = append(tagged, strconv.Itoa(n))
		}
		if v.untagged&(1<<n) != 0 {
			untagged = append(untagged, strconv.Itoa(n))
		}
	}
	return switches.VLAN{ID: v.id, Name: v.name, Tagged: tagged, Untagged: untagged}
}

func (p port) status(index int, portNames bool) switches.PortStatus {
	enabled, up := p.admin == 1, p.link == 1
	flow := [...]string{"off", "on"}
	value := switches.PortStatus{
		Port: strconv.Itoa(index + 1), Admin: [...]string{"disabled", "enabled"}[p.admin],
		Enabled: &enabled, LinkUp: &up, FlowControl: flow[p.flow], ActiveFlow: flow[p.linkFlow], Negotiated: "down",
	}
	speeds := [...]string{"auto", "10M", "100M", "1G"}
	duplex := [...]string{"half", "full"}
	if p.ability == 31 && p.speed == 0 && p.duplex == 2 {
		value.Speed = "auto"
	} else if p.speed > 0 && p.duplex < 2 {
		value.Speed = speeds[p.speed] + " " + duplex[p.duplex]
	}
	if up {
		value.Negotiated = speeds[p.linkSpeed] + " " + duplex[p.linkDuplex]
	}
	if portNames {
		label := p.label
		value.Description = &label
	}
	return value
}

func (p port) portVLAN(index int) switches.PortVLAN {
	return switches.PortVLAN{Port: strconv.Itoa(index + 1), PVID: p.pvid}
}

func (s *snapshot) VLANs(context.Context) ([]switches.VLAN, error) {
	result := make([]switches.VLAN, 0, len(s.state.vlans))
	for _, row := range s.state.vlans {
		result = append(result, row.value(s.profile.ports))
	}
	slices.SortFunc(result, func(a, b switches.VLAN) int { return a.ID - b.ID })
	return result, nil
}

func (s *snapshot) PortVLANs(context.Context) ([]switches.PortVLAN, error) {
	result := make([]switches.PortVLAN, 0, s.profile.ports)
	for i, row := range s.state.ports {
		result = append(result, row.portVLAN(i))
	}
	return result, nil
}

func (s *snapshot) PortStatus(context.Context) ([]switches.PortStatus, error) {
	return s.portStatus(), nil
}

func (s *snapshot) portStatus() []switches.PortStatus {
	result := make([]switches.PortStatus, 0, s.profile.ports)
	for i, row := range s.state.ports {
		result = append(result, row.status(i, s.profile.omadaV2))
	}
	return result
}

func (s *snapshot) LinkAggregation(context.Context) ([]switches.LAG, error) {
	return s.linkAggregation(), nil
}

func (s *snapshot) linkAggregation() []switches.LAG {
	members := make([][]string, s.profile.lags+1)
	for i, row := range s.state.ports {
		if row.lag != 0 {
			members[row.lag] = append(members[row.lag], strconv.Itoa(i+1))
		}
	}
	result := make([]switches.LAG, 0, s.profile.lags)
	for id, ports := range members {
		if len(ports) != 0 {
			result = append(result, switches.LAG{ID: strconv.Itoa(id), Members: ports})
		}
	}
	return result
}

func (s *snapshot) Inventory(ctx context.Context) (switches.Inventory, error) {
	vlans, _ := s.VLANs(ctx)
	ports, _ := s.PortVLANs(ctx)
	status, _ := s.PortStatus(ctx)
	lags, _ := s.LinkAggregation(ctx)
	result := switches.Inventory{VLANs: vlans, Interfaces: make([]switches.Interface, 0, len(ports)), LAGs: make([]switches.Aggregate, 0, len(lags))}
	for i, row := range ports {
		result.Interfaces = append(result.Interfaces, switches.InterfaceFromPort(row, status[i]))
	}
	for _, lag := range lags {
		result.LAGs = append(result.LAGs, switches.Aggregate{ID: lag.ID, Members: lag.Members})
	}
	return result, nil
}

func (s *snapshot) ManagementIPv4(context.Context) (switches.ManagementIPv4, error) {
	ip := s.state.ip
	ip.NameServers = slices.Clone(ip.NameServers)
	if ip.Effective != nil {
		effective := *ip.Effective
		ip.Effective = &effective
	}
	if ip.Configured != nil {
		configured := *ip.Configured
		ip.Configured = &configured
	}
	return ip, nil
}
