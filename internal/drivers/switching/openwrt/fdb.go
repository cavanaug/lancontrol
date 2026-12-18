package openwrt

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net"
	"slices"

	"github.com/cavanaug/switchctl/internal/switches"
)

const (
	fdbReachable = 0x02 // Linux NUD_REACHABLE
	fdbStale     = 0x04 // Linux NUD_STALE
	fdbSelf      = 0x02 // Linux NTF_SELF
)

func (d *device) MACTable(ctx context.Context) ([]switches.MACEntry, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	topology, err := d.session.Read(ctx, "DSA topology", topologyCommand)
	if err != nil {
		return nil, err
	}
	bridge, ports, err := selectBridge(topology, d.bridge)
	if err != nil {
		return nil, err
	}
	// DSA on the stock MT7531 also dumps learned address-table rows as
	// NTF_SELF + NUD_REACHABLE with NDA_VLAN and no NDA_MASTER.
	stock := matchesGLMT6000Stock(d.identity)
	filter := `x.master == "` + bridge + `"`
	if stock {
		filter += ` || (x.master == null && x.flags == r.const.NTF_SELF)`
	}
	command := `ucode -e 'import * as r from "rtnl";
let rows = r.request(r.const.RTM_GETNEIGH, r.const.NLM_F_DUMP, { family: r.const.AF_BRIDGE });
if (type(rows) != "array") exit(1);
let out = [];
for (let x in rows) if (` + filter + `)
  push(out, { dev: x.dev, master: x.master, lladdr: x.lladdr, vlan: x.vlan, state: x.state, flags: x.flags });
printf("%J\n", out);'`
	text, err := d.session.Read(ctx, "bridge forwarding database", command)
	if err != nil {
		return nil, err
	}
	var rows []struct {
		Port    string `json:"dev"`
		Bridge  string `json:"master"`
		Address string `json:"lladdr"`
		VLAN    int    `json:"vlan"`
		State   int    `json:"state"`
		Flags   int    `json:"flags"`
	}
	if err := json.Unmarshal([]byte(text), &rows); err != nil || rows == nil {
		return nil, errors.New("invalid OpenWrt bridge forwarding database")
	}
	var membership map[string]map[int]vlanFlags
	if stock {
		// Self rows have no bridge ID. Check current kernel VLAN membership
		// on the DSA port before adding a hardware-only sighting.
		status, err := d.session.Read(ctx, "kernel bridge VLAN table", kernelVLANCommand(bridge))
		if err != nil {
			return nil, err
		}
		membership, err = parseKernelVLANs(bridge, ports, status)
		if err != nil {
			return nil, err
		}
	}
	type macVLAN struct {
		address string
		vlan    int
	}
	bridgeEntries := make(map[macVLAN]bool)
	hardwareEntries := make(map[macVLAN]switches.MACEntry)
	entries := []switches.MACEntry{}
	for _, row := range rows {
		if ports[row.Port].bridge != bridge || row.VLAN == 0 {
			continue
		}
		bridgeRow := row.Bridge == bridge && (row.State == fdbReachable || row.State == fdbStale)
		_, vlanMember := membership[row.Port][row.VLAN]
		hardwareRow := stock && vlanMember && row.Bridge == "" && row.Flags == fdbSelf && row.State == fdbReachable
		if !bridgeRow && !hardwareRow {
			continue
		}
		mac, err := net.ParseMAC(row.Address)
		if err != nil || len(mac) != 6 || row.VLAN < 1 || row.VLAN > 4094 {
			return nil, errors.New("invalid OpenWrt learned MAC entry")
		}
		if mac[0]&1 != 0 {
			continue
		}
		entry := switches.MACEntry{Port: row.Port, Address: mac.String(), Type: "dynamic", VLAN: row.VLAN}
		key := macVLAN{address: entry.Address, vlan: entry.VLAN}
		if bridgeRow {
			bridgeEntries[key] = true
			entries = append(entries, entry)
			continue
		}
		if previous, ok := hardwareEntries[key]; ok && previous.Port != entry.Port {
			// The ASIC dump walks ports separately, so a moving address
			// may appear on more than one port. There is no timestamp
			// to resolve competing hardware-only observations.
			entry.Port = ""
		}
		hardwareEntries[key] = entry
	}
	for key, entry := range hardwareEntries {
		if !bridgeEntries[key] && entry.Port != "" {
			entries = append(entries, entry)
		}
	}
	slices.SortFunc(entries, func(a, b switches.MACEntry) int {
		return cmp.Or(cmp.Compare(a.VLAN, b.VLAN), cmp.Compare(a.Address, b.Address), cmp.Compare(a.Port, b.Port))
	})
	return slices.Compact(entries), nil
}
