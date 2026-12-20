package openwrt

import (
	"context"
	"encoding/json"
	"net/netip"
	"slices"
	"strings"

	"github.com/cavanaug/switchctl/internal/wireless"
)

type iwinfoStation struct {
	MAC              string     `json:"mac"`
	Signal           *int       `json:"signal"`
	SignalAvg        *int       `json:"signal_avg"`
	Noise            *int       `json:"noise"`
	InactiveMS       *uint64    `json:"inactive"`
	ConnectedSeconds *uint64    `json:"connected_time"`
	RX               iwinfoLink `json:"rx"`
	TX               iwinfoLink `json:"tx"`
}

type iwinfoLink struct {
	BitrateKbps uint64  `json:"rate"`
	WidthMHz    int     `json:"mhz"`
	HT          bool    `json:"ht"`
	VHT         bool    `json:"vht"`
	HE          bool    `json:"he"`
	EHT         bool    `json:"eht"`
	MCS         *uint64 `json:"mcs"`
	NSS         int     `json:"nss"`
	ShortGI     *bool   `json:"short_gi"`
	HEGI        *uint64 `json:"he_gi"`
	EHTGI       *uint64 `json:"eht_gi"`
	Bytes       *uint64 `json:"bytes"`
	Packets     *uint64 `json:"packets"`
	Retries     *uint64 `json:"retries"`
	Failed      *uint64 `json:"failed"`
	DropMisc    *uint64 `json:"drop_misc"`
}

func (l iwinfoLink) observation() *wireless.ClientLink {
	link := wireless.ClientLink{
		Bytes: l.Bytes, Packets: l.Packets, Retries: l.Retries, Failed: l.Failed, DroppedMisc: l.DropMisc,
	}
	if l.BitrateKbps > 0 {
		link.BitrateKbps, link.WidthMHz = l.BitrateKbps, max(l.WidthMHz, 0)
		link.MCS, link.SpatialStreams, link.ShortGI = l.MCS, max(l.NSS, 0), l.ShortGI
		switch {
		case l.EHT:
			link.Mode, link.GuardIntervalNS = "eht", iwinfoGuardInterval(l.EHTGI)
		case l.HE:
			link.Mode, link.GuardIntervalNS = "he", iwinfoGuardInterval(l.HEGI)
		case l.VHT:
			link.Mode = "vht"
		case l.HT:
			link.Mode = "ht"
		}
	}
	if link == (wireless.ClientLink{}) {
		return nil
	}
	return &link
}

func iwinfoGuardInterval(code *uint64) int {
	// nl80211 uses the same three guard interval codes for HE and EHT.
	intervals := [...]int{800, 1600, 3200}
	if code == nil || *code >= uint64(len(intervals)) {
		return 0
	}
	return intervals[*code]
}

func (d *Device) Clients(ctx context.Context) ([]wireless.Client, error) {
	snapshot, err := d.readSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	clients := []wireless.Client{}
	for _, observer := range snapshot.observers(true, false) {
		stations, err := d.bssClients(ctx, observer)
		if err != nil {
			return nil, err
		}
		clients = append(clients, stations...)
	}
	if len(clients) != 0 {
		d.addHostHints(ctx, clients)
	}
	return clients, nil
}

func (d *Device) bssClients(ctx context.Context, observer rfObserver) ([]wireless.Client, error) {
	stations, err := d.interfaceClients(ctx, observer)
	if err != nil || len(observer.vlans) == 0 {
		return stations, err
	}
	indices := make(map[string]int)
	for i, station := range stations {
		indices[station.MAC] = i
	}
	// An AP/VLAN has its own kernel station list. Keep the parent interface
	// for SSID attribution and hostapd operations such as disconnect.
	vlanByMAC := make(map[string]int)
	for _, vlan := range observer.vlans {
		if vlan.Name == "" {
			continue
		}
		rows, err := d.interfaceClients(ctx, rfObserver{radioID: observer.radioID, ifname: vlan.Name, ssid: observer.ssid})
		if err != nil {
			return nil, err
		}
		for _, station := range rows {
			index, found := indices[station.MAC]
			if previous, seen := vlanByMAC[station.MAC]; seen {
				// A station seen on conflicting VLANs during a read still
				// counts toward the BSS total, with no reliable VLAN.
				if previous != vlan.VID {
					stations[index].VLAN = 0
				}
				continue
			}
			vlanByMAC[station.MAC] = vlan.VID
			station.Interface = observer.ifname
			if vlan.VID >= 1 && vlan.VID <= 4094 {
				station.VLAN = vlan.VID
			}
			if found {
				stations[index] = station
			} else {
				indices[station.MAC] = len(stations)
				stations = append(stations, station)
			}
		}
	}
	return stations, nil
}

func (d *Device) interfaceClients(ctx context.Context, observer rfObserver) ([]wireless.Client, error) {
	stations, err := d.kernelClients(ctx, observer)
	if err != nil || len(stations) == 0 {
		return stations, err
	}
	// Keep the kernel station list authoritative: iwinfo can return
	// an empty or limited set of observations.
	details := d.iwinfoClients(ctx, observer)
	for i, station := range stations {
		if detail, ok := details[station.MAC]; ok {
			if station.SignalDBm != nil {
				detail.SignalDBm = station.SignalDBm
			}
			stations[i] = detail
		}
	}
	return stations, nil
}

func (d *Device) iwinfoClients(ctx context.Context, observer rfObserver) map[string]wireless.Client {
	text, err := d.read(ctx, "wireless station details", `ubus call iwinfo assoclist '{"device":"`+observer.ifname+`"}'`)
	var reply struct {
		Results []iwinfoStation `json:"results"`
	}
	if err != nil || json.Unmarshal([]byte(text), &reply) != nil {
		return nil
	}
	clients := make(map[string]wireless.Client, len(reply.Results))
	for _, row := range reply.Results {
		mac := macValue(row.MAC)
		if _, duplicate := clients[mac]; mac == "" || duplicate {
			return nil
		}
		clients[mac] = wireless.Client{
			MAC: mac, RadioID: observer.radioID, Interface: observer.ifname, SSID: observer.ssid,
			SignalDBm: iwinfoDBm(row.Signal), SignalAvgDBm: iwinfoDBm(row.SignalAvg), NoiseDBm: iwinfoDBm(row.Noise),
			InactiveMS: row.InactiveMS, ConnectedSeconds: row.ConnectedSeconds,
			RX: row.RX.observation(), TX: row.TX.observation(),
		}
	}
	return clients
}

func iwinfoDBm(value *int) *int {
	// iwinfo fills an unreported signal or noise with zero.
	if value == nil || *value == 0 {
		return nil
	}
	return value
}

func (d *Device) kernelClients(ctx context.Context, observer rfObserver) ([]wireless.Client, error) {
	text, err := d.read(ctx, "connected wireless clients", "LC_ALL=C iw dev "+observer.ifname+" station dump")
	if err != nil {
		return nil, err
	}
	var clients []wireless.Client
	var current *wireless.Client
	for line := range strings.SplitSeq(text, "\n") {
		if address, ok := strings.CutPrefix(line, "Station "); ok {
			current = nil
			if mac := macValue(firstField(address)); mac != "" {
				clients = append(clients, wireless.Client{
					MAC: mac, RadioID: observer.radioID, Interface: observer.ifname, SSID: observer.ssid,
				})
				current = &clients[len(clients)-1]
			}
		} else if value, ok := strings.CutPrefix(strings.TrimSpace(line), "signal:"); ok && current != nil {
			current.SignalDBm = intValue(firstField(value))
		}
	}
	return clients, nil
}

func (d *Device) addHostHints(ctx context.Context, clients []wireless.Client) {
	text, err := d.read(ctx, "wireless client host hints", "ubus call luci-rpc getHostHints")
	var reply map[string]struct {
		Name string   `json:"name"`
		IPv4 []string `json:"ipaddrs"`
		IPv6 []string `json:"ip6addrs"`
	}
	if err != nil || json.Unmarshal([]byte(text), &reply) != nil {
		return
	}
	// The LuCI RPC keys the hint table by MAC address.
	for i := range clients {
		client := &clients[i]
		hint, ok := reply[strings.ToUpper(client.MAC)]
		if !ok {
			hint = reply[client.MAC]
		}
		client.Hostname = strings.TrimSpace(hint.Name)
		for _, family := range [][]string{hint.IPv4, hint.IPv6} {
			for _, value := range family {
				addr, err := netip.ParseAddr(value)
				if err != nil || addr.IsUnspecified() || addr.IsMulticast() || addr.Zone() != "" {
					continue
				}
				ip := addr.Unmap().String()
				if !slices.Contains(client.IPAddresses, ip) {
					client.IPAddresses = append(client.IPAddresses, ip)
				}
			}
		}
	}
}
