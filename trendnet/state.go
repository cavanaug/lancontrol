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

	"github.com/cavanaug/switchctl/internal/webmgmt"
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
	Negotiated                 string
	Enabled, LinkUp, LinkKnown bool
	// Combo ports have two native media rows, without a single qualified
	// admin status or description. Link status covers both media.
	Combo bool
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
	Boot                      string
	Model, Firmware, Hardware string
	PortCount                 int
	Draft                     bool
	Diagnostics, Backup       bool
	ManagementIPv4            bool
	// WriteUIError is nil for the qualified web UI, wraps ErrUnsupportedProfile
	// for an unrecognized revision, or holds the error that prevented the probe.
	WriteUIError error
}

var ErrUnsupportedProfile = errors.New("unsupported TRENDnet device profile")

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
		ObjectID    string `json:"sysInfoObjectID"`
	}
	if err := s.get(ctx, "sysSystemInfo", &info); err != nil {
		return Info{}, err
	}
	p, err := matchProfile(info.Description, info.Firmware, info.Boot, info.ObjectID, webmgmt.VerifiedOnly(ctx))
	if err != nil {
		return Info{}, err
	}
	if s.client.profile != nil && s.client.profile != p || s.profile != nil && s.profile != p {
		return Info{}, ErrUnsupportedProfile
	}
	s.profile = p
	return Info{
		Model: p.model, Firmware: p.firmware, Hardware: p.hardware, Boot: info.Boot,
		PortCount: p.ports, Draft: p.draft, Diagnostics: p.diagnostics, Backup: p.backup,
	}, nil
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
		Port        number          `json:"phyInfIndex"`
		Description *string         `json:"phyInfportDescription"`
		Enabled     number          `json:"phyInfAdminStatus"`
		Link        number          `json:"phyInfLinkStatus"`
		Media       json.RawMessage `json:"phyInfMediaType"`
		Mode        json.RawMessage `json:"phyInfMode"`
		Speed       json.RawMessage `json:"phyInfSpeed"`
	}
	// The interface page is a separate authenticated lookup, not an RPC.
	if err := s.fields(ctx, "/iss/specific/phyInfEntry.js", &rows); err != nil {
		return State{}, err
	}
	p := s.profile
	wantRows := p.ports
	if p.combo {
		wantRows += p.ports - p.copper
	}
	if len(rows) != wantRows {
		return State{}, errors.New("incomplete TRENDnet physical interface table")
	}
	ports := make(map[int]Interface, p.ports)
	comboMedia := make(map[int]uint8)
	for _, row := range rows {
		index := int(row.Port)
		combo := p.combo && index > p.copper
		var id number
		if !p.validPort(index) || !combo && ports[index].Port != 0 || row.Description == nil ||
			row.Enabled != 1 && row.Enabled != 2 || json.Unmarshal(pvids[index]["dot1qPvid"], &id) != nil {
			return State{}, errors.New("invalid TRENDnet physical interface row")
		}
		if _, present := vlans[int(id)]; !present {
			return State{}, errors.New("TRENDnet PVID refers to an unknown VLAN")
		}
		var media number
		if p.draft && (json.Unmarshal(row.Media, &media) != nil || media != 1 && media != 2) {
			return State{}, errors.New("unexpected TRENDnet physical port media")
		}
		if combo {
			if comboMedia[index]&uint8(media) != 0 {
				return State{}, errors.New("duplicate TRENDnet combo port media")
			}
			previous := ports[index]
			linkUp := row.Link == 1 || previous.LinkUp
			linkKnown := linkUp || row.Link == linkDown && (previous.Port == 0 || previous.LinkKnown)
			comboMedia[index] |= uint8(media)
			ports[index] = Interface{Port: index, PVID: int(id), LinkUp: linkUp, LinkKnown: linkKnown, Combo: true}
			continue
		}
		if p.draft && (index <= p.copper && media != 1 || index > p.copper && media != 2) {
			return State{}, errors.New("unexpected TRENDnet physical port media")
		}
		// Unknown link codes must never qualify a port as safe to edit.
		port := Interface{
			Port: index, PVID: int(id), Description: *row.Description, Enabled: row.Enabled == 1,
			LinkUp: row.Link != linkDown, LinkKnown: row.Link == 1 || row.Link == linkDown,
		}
		if p == &stock && row.Link == 1 {
			port.Negotiated = autoLinkSpeed(row.Mode, row.Speed)
		}
		ports[index] = port
	}
	if len(ports) != p.ports {
		return State{}, errors.New("incomplete TRENDnet physical interface table")
	}
	lags, err := s.lags(ctx)
	if err != nil {
		return State{}, err
	}
	return State{Model: p.model, Firmware: p.firmware, VLANs: vlans, Interfaces: ports, LAGs: lags}, nil
}

func autoLinkSpeed(mode, speed json.RawMessage) string {
	// The qualified UI displays phyInfSpeed as the current rate when
	// the link is up in Auto mode. In forced mode it is a setting.
	var modeCode, speedCode number
	if json.Unmarshal(mode, &modeCode) != nil || modeCode != 1 || json.Unmarshal(speed, &speedCode) != nil {
		return ""
	}
	rates := [...]string{"", "10M", "100M", "1G", "10G", "2.5G"}
	if speedCode < 1 || int(speedCode) >= len(rates) {
		return ""
	}
	return rates[speedCode]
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
			untagged, untErr := decodePorts(row.Untagged, s.profile.ports, s.profile.vlanBitmapBytes)
			egress, egErr := decodePorts(row.Egress, s.profile.ports, s.profile.vlanBitmapBytes)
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
	p := s.profile
	out := make(map[int]map[string]json.RawMessage, p.ports)
	for _, row := range rows {
		var index number
		if json.Unmarshal(row["dot1qPortIndex"], &index) != nil || !p.validPort(int(index)) || out[int(index)] != nil {
			return nil, errors.New("invalid TRENDnet PVID row")
		}
		out[int(index)] = row
	}
	if len(out) != p.ports {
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
	p := s.profile
	if len(rows) != p.lags {
		return nil, errors.New("incomplete TRENDnet LAG table")
	}
	lags := make([]LAG, p.lags)
	for _, row := range rows {
		id := int(row.Index) - p.ports
		members, err := decodePorts(row.Members, p.ports, 8)
		if id < 1 || id > len(lags) || lags[id-1].ID != 0 || err != nil {
			return nil, errors.New("invalid TRENDnet LAG row")
		}
		lags[id-1] = LAG{ID: id, Members: members}
	}
	return lags, nil
}

// Native reads use colon-delimited octets with physical port 1 at the
// leading bit. The width is qualified independently of the physical range.
func decodePorts(value string, portCount, width int) ([]int, error) {
	parts := strings.Split(value, ":")
	if len(parts) != width {
		return nil, errors.New("invalid native port bitmap")
	}
	bitmap, err := hex.DecodeString(strings.Join(parts, ""))
	if err != nil || len(bitmap) != width {
		return nil, errors.New("invalid native physical port bitmap")
	}
	for _, p := range parts {
		if len(p) != 2 {
			return nil, errors.New("invalid native port bitmap")
		}
	}
	var ports []int
	for i := range width * 8 {
		if bitmap[i/8]&(0x80>>(i%8)) != 0 {
			if i >= portCount {
				return nil, errors.New("invalid native physical port bitmap")
			}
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

func validVID(id int) bool { return id >= 1 && id <= 4094 }
