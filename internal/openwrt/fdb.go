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
)

func (d *device) MACTable(ctx context.Context) ([]switches.MACEntry, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	topology, err := d.read(ctx, "DSA topology", topologyCommand)
	if err != nil {
		return nil, err
	}
	bridge, ports, err := selectBridge(topology, d.bridge)
	if err != nil {
		return nil, err
	}
	// Use the bridge's forwarding database, not the IP neighbor table or
	// the driver's separate hardware (self) entries.
	command := `ucode -e 'import * as r from "rtnl";
let rows = r.request(r.const.RTM_GETNEIGH, r.const.NLM_F_DUMP, { family: r.const.AF_BRIDGE });
if (type(rows) != "array") exit(1);
let out = [];
for (let x in rows) if (x.master == "` + bridge + `")
  push(out, { dev: x.dev, master: x.master, lladdr: x.lladdr, vlan: x.vlan, state: x.state });
printf("%J\n", out);'`
	text, err := d.read(ctx, "bridge forwarding database", command)
	if err != nil {
		return nil, err
	}
	var rows []struct {
		Port    string `json:"dev"`
		Bridge  string `json:"master"`
		Address string `json:"lladdr"`
		VLAN    int    `json:"vlan"`
		State   int    `json:"state"`
	}
	if err := json.Unmarshal([]byte(text), &rows); err != nil || rows == nil {
		return nil, errors.New("invalid OpenWrt bridge forwarding database")
	}
	entries := []switches.MACEntry{}
	for _, row := range rows {
		if row.Bridge != bridge || ports[row.Port].bridge != bridge || row.VLAN == 0 ||
			(row.State != fdbReachable && row.State != fdbStale) {
			continue
		}
		mac, err := net.ParseMAC(row.Address)
		if err != nil || len(mac) != 6 || row.VLAN < 1 || row.VLAN > 4094 {
			return nil, errors.New("invalid OpenWrt learned MAC entry")
		}
		if mac[0]&1 == 0 {
			entries = append(entries, switches.MACEntry{Port: row.Port, Address: mac.String(), Type: "dynamic", VLAN: row.VLAN})
		}
	}
	slices.SortFunc(entries, func(a, b switches.MACEntry) int {
		return cmp.Or(cmp.Compare(a.VLAN, b.VLAN), cmp.Compare(a.Address, b.Address), cmp.Compare(a.Port, b.Port))
	})
	return slices.Compact(entries), nil
}
