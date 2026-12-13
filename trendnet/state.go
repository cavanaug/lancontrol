package trendnet

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
)

const PortCount = 28

const linkDown = 2

type VLAN struct {
	ID               int
	Name             string
	Tagged, Untagged []int
}

type Interface struct {
	Port, PVID                 int
	Description                string
	Enabled, LinkUp, LinkKnown bool
}

type LAG struct {
	ID      int
	Members []int
}

type State struct {
	Model, Firmware string
	VLANs           map[int]VLAN
	Interfaces      map[int]Interface
	LAGs            []LAG
}

type Info struct {
	Boot string
	// WriteUIError is nil for the qualified web UI, wraps ErrUnsupportedProfile
	// for an unrecognized revision, or holds the error that prevented the probe.
	WriteUIError error
}

var ErrUnsupportedProfile = errors.New("unsupported TRENDnet model or firmware; expected TEG-3284WS 1.00.003")

// Some firmware fields are JSON strings containing integers, others are JSON
// integers. In both cases reject invalid numbers rather than assuming zero.
type number int

func (n *number) UnmarshalJSON(raw []byte) error {
	id, err := strconv.Atoi(string(bytes.Trim(raw, `"`)))
	if err != nil {
		return errors.New("invalid TRENDnet number")
	}
	*n = number(id)
	return nil
}

func (c *Client) Read(ctx context.Context) (State, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s, err := c.login(ctx)
	if err != nil {
		return State{}, err
	}
	defer s.close()
	if _, err := s.identify(ctx); err != nil {
		return State{}, err
	}
	return s.read(ctx)
}

func (s *session) identify(ctx context.Context) (Info, error) {
	var info struct {
		Description string `json:"sysInfoDescr"`
		Firmware    string `json:"sysInfoFirmwareVersion"`
		Boot        string `json:"sysInfoBootloaderVersion"`
	}
	if err := s.get(ctx, "sysSystemInfo", &info); err != nil {
		return Info{}, err
	}
	if info.Firmware != Firmware || !strings.Contains(info.Description, Model) {
		return Info{}, ErrUnsupportedProfile
	}
	return Info{Boot: info.Boot}, nil
}

func (s *session) read(ctx context.Context) (State, error) {
	vlans, err := s.vlans(ctx)
	if err != nil {
		return State{}, err
	}
	pvids, err := s.pvids(ctx)
	if err != nil {
		return State{}, err
	}
	var rows []struct {
		Port        number  `json:"phyInfIndex"`
		Description *string `json:"phyInfportDescription"`
		Enabled     number  `json:"phyInfAdminStatus"`
		Link        number  `json:"phyInfLinkStatus"`
	}
	// The interface page is a separate authenticated lookup, not an RPC.
	if err := s.fields(ctx, "/iss/specific/phyInfEntry.js", &rows); err != nil {
		return State{}, err
	}
	if len(rows) != PortCount {
		return State{}, errors.New("incomplete TRENDnet physical interface table")
	}
	ports := make(map[int]Interface, PortCount)
	for _, row := range rows {
		index := int(row.Port)
		var id number
		if !validPort(index) || ports[index].Port != 0 || row.Description == nil ||
			row.Enabled != 1 && row.Enabled != 2 || json.Unmarshal(pvids[index]["dot1qPvid"], &id) != nil {
			return State{}, errors.New("invalid TRENDnet physical interface row")
		}
		if _, present := vlans[int(id)]; !present {
			return State{}, errors.New("TRENDnet PVID refers to an unknown VLAN")
		}
		// Unknown link codes must never qualify a port as safe to edit.
		ports[index] = Interface{
			Port: index, PVID: int(id), Description: *row.Description, Enabled: row.Enabled == 1,
			LinkUp: row.Link != linkDown, LinkKnown: row.Link == 1 || row.Link == linkDown,
		}
	}
	lags, err := s.lags(ctx)
	if err != nil {
		return State{}, err
	}
	return State{Model: Model, Firmware: Firmware, VLANs: vlans, Interfaces: ports, LAGs: lags}, nil
}

func (s *session) vlans(ctx context.Context) (map[int]VLAN, error) {
	const pageSize = 25
	out := make(map[int]VLAN)
	total := -1
	for start := 1; start <= 4094; start += pageSize {
		var rows []struct {
			Count    number  `json:"Count"`
			ID       number  `json:"dot1qVlanStaticVlanId"`
			Name     *string `json:"dot1qVlanStaticName"`
			Egress   string  `json:"dot1qVlanStaticEgressPorts"`
			Untagged string  `json:"dot1qVlanStaticUntaggedPorts"`
		}
		// From/To are 1-based row positions, not VLAN IDs.
		if err := s.get(ctx, "dot1qVlanStaticEntry", &rows, start, min(start+pageSize-1, 4094)); err != nil {
			return nil, err
		}
		if len(rows) == 0 {
			return nil, errors.New("missing TRENDnet VLAN table page")
		}
		if total == -1 {
			total = int(rows[0].Count)
		}
		if total < 1 || total > 4094 || int(rows[0].Count) != total || len(rows) != min(pageSize, total-len(out)) {
			return nil, errors.New("TRENDnet VLAN table size changed during read")
		}
		for _, row := range rows {
			id := int(row.ID)
			if !validVID(id) || out[id].ID != 0 || row.Name == nil {
				return nil, errors.New("invalid TRENDnet VLAN row")
			}
			untagged, untErr := decodePorts(row.Untagged)
			egress, egErr := decodePorts(row.Egress)
			if untErr != nil || egErr != nil || !subset(untagged, egress) {
				return nil, errors.New("unsupported TRENDnet VLAN membership bitmap")
			}
			tagged := slices.DeleteFunc(egress, func(port int) bool { return slices.Contains(untagged, port) })
			out[id] = VLAN{ID: id, Name: *row.Name, Tagged: tagged, Untagged: untagged}
		}
		if len(out) == total && out[1].ID == 1 {
			return out, nil
		}
	}
	return nil, errors.New("incomplete TRENDnet VLAN table")
}

// Retain the native PVID row: BatchPost expects its other fields unchanged.
func (s *session) pvids(ctx context.Context) (map[int]map[string]json.RawMessage, error) {
	var rows []map[string]json.RawMessage
	if err := s.get(ctx, "dot1qPortVlanEntry", &rows); err != nil {
		return nil, err
	}
	out := make(map[int]map[string]json.RawMessage, PortCount)
	for _, row := range rows {
		var index number
		if json.Unmarshal(row["dot1qPortIndex"], &index) != nil || !validPort(int(index)) || out[int(index)] != nil {
			return nil, errors.New("invalid TRENDnet PVID row")
		}
		out[int(index)] = row
	}
	if len(out) != PortCount {
		return nil, errors.New("incomplete TRENDnet PVID table")
	}
	return out, nil
}

func (s *session) lags(ctx context.Context) ([]LAG, error) {
	var rows []struct {
		Index   number `json:"laPortChannelIfIndex"`
		Members string `json:"laPortChannelMemberList"`
	}
	if err := s.get(ctx, "laPortChannelEntry", &rows); err != nil {
		return nil, err
	}
	if len(rows) != 8 {
		return nil, errors.New("incomplete TRENDnet LAG table")
	}
	lags := make([]LAG, 8)
	for _, row := range rows {
		id := int(row.Index) - PortCount
		members, err := decodePorts(row.Members)
		if id < 1 || id > len(lags) || lags[id-1].ID != 0 || err != nil {
			return nil, errors.New("invalid TRENDnet LAG row")
		}
		lags[id-1] = LAG{ID: id, Members: members}
	}
	return lags, nil
}

// Native reads are colon-delimited eight-byte bitmaps. The leading bit is
// physical port 1; only the first 28 bits represent physical ports.
func decodePorts(value string) ([]int, error) {
	parts := strings.Split(value, ":")
	if len(parts) != 8 {
		return nil, errors.New("invalid native port bitmap")
	}
	bitmap, err := hex.DecodeString(strings.Join(parts, ""))
	if err != nil || len(bitmap) != 8 || bitmap[3]&15 != 0 || !bytes.Equal(bitmap[4:], make([]byte, 4)) {
		return nil, errors.New("invalid native physical port bitmap")
	}
	for _, p := range parts {
		if len(p) != 2 {
			return nil, errors.New("invalid native port bitmap")
		}
	}
	var ports []int
	for i := range PortCount {
		if bitmap[i/8]&(0x80>>(i%8)) != 0 {
			ports = append(ports, i+1)
		}
	}
	return ports, nil
}

// BatchPost expects the same bit order but a continuous 16-digit hex string.
func encodePorts(ports []int) string {
	var bitmap [8]byte
	for _, port := range ports {
		i := port - 1
		bitmap[i/8] |= 0x80 >> (i % 8)
	}
	return hex.EncodeToString(bitmap[:])
}

func subset(left, right []int) bool {
	for _, port := range left {
		if !slices.Contains(right, port) {
			return false
		}
	}
	return true
}

func validVID(id int) bool  { return id >= 1 && id <= 4094 }
func validPort(id int) bool { return id >= 1 && id <= PortCount }
