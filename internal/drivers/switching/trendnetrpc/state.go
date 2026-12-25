package trendnetrpc

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/switchctl/internal/switches"
	"github.com/cavanaug/switchctl/internal/transport/webmgmt"
)

const (
	PortCount     = 28
	stockLAGCount = 8
)

const linkDown = 2

type VLAN struct {
	ID               int
	Name             string
	Tagged, Untagged []int
}

type Interface struct {
	Port, PVID                 int
	Description                string
	Admission                  string
	Negotiated                 string
	Enabled, LinkUp, LinkKnown bool
	// Combo ports have two native media rows, without a single qualified
	// admin status or description. Link status covers both media.
	Combo            bool
	ingressFiltering number
}

type LAG struct {
	ID            int
	Mode          string
	LACPRole      switches.LACPRole
	Members       []int
	ActiveMembers []int
	modeCode      number

	unqualifiedDescriptionShape bool
}

type State struct {
	Model, Firmware string
	VLANs           map[int]VLAN
	Interfaces      map[int]Interface
	LAGs            []LAG
	topology        *topologyProtection
}

type Info struct {
	Boot                                        string
	Model, Firmware, Hardware                   string
	PortCount                                   int
	Draft                                       bool
	Diagnostics, Backup                         bool
	TrafficCounters                             bool
	ManagementIPv4                              bool
	ManagementIPv4Plan, ManagementIPv4Write     bool
	ManagementWebRead, ManagementWebWrite       bool
	NTPRead, NTPWrite                           bool
	SystemInfo, SystemSettingsWrite             bool
	LLDPConfig, LoopPorts, LoopWrite, MLDConfig bool
	LLDPWrite                                   bool
	IGMPGroups, DHCPBindings, MSTP              bool
	RSTPConfig, RSTPConfigWrite                 bool
	BPDUPassthroughRead, BPDUPassthroughWrite   bool
	MACTable                                    bool
	MemberLAGDescriptions                       bool
	MemberLAGDescriptionWrite                   bool
	MirroringRead, MirroringWrite               bool
	CableTest                                   bool
	SyslogRead                                  bool
	VLANChangeSet                               bool // Fixture-qualified, not enabled by --verified-only.
	DualBoot                                    bool
	Reboot                                      bool
	// WriteUIError is nil for the qualified web UI, wraps ErrUnsupportedProfile
	// for an unrecognized revision, or holds the error that prevented the probe.
	WriteUIError error
	// NTPWriteProbeError holds a failure to read the System Time UI.
	NTPWriteProbeError error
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

// PhysicalStatus reads the qualified physical interface table without VLAN policy.
func (c *Client) PhysicalStatus(ctx context.Context) (map[int]Interface, error) {
	return readQualified(ctx, c, func(s *session) (map[int]Interface, error) {
		return s.physicalInterfaces(ctx, nil)
	})
}

// StaticVLANs reads the configured membership from dot1qVlanStaticEntry.
func (c *Client) StaticVLANs(ctx context.Context) (map[int]VLAN, error) {
	return readQualified(ctx, c, func(s *session) (map[int]VLAN, error) {
		return s.vlans(ctx)
	})
}

// PortVLANs reads the native port VLAN policy table independently of inventory.
func (c *Client) PortVLANs(ctx context.Context) (map[int]Interface, error) {
	return readQualified(ctx, c, func(s *session) (map[int]Interface, error) {
		return s.portVLANs(ctx)
	})
}

type nativeIdentity struct {
	Description string `json:"sysInfoDescr"`
	Firmware    string `json:"sysInfoFirmwareVersion"`
	Boot        string `json:"sysInfoBootloaderVersion"`
	ObjectID    string `json:"sysInfoObjectID"`
}

func (s *session) identify(ctx context.Context) (Info, error) {
	info, _, err := s.identifyWithUptime(ctx)
	return info, err
}

func (s *session) identifyWithUptime(ctx context.Context) (Info, json.RawMessage, error) {
	var native struct {
		nativeIdentity
		Uptime json.RawMessage `json:"sysInfoUpTime"`
	}
	if err := s.get(ctx, "sysSystemInfo", &native); err != nil {
		return Info{}, nil, err
	}
	info, err := s.qualifyIdentity(ctx, native.nativeIdentity)
	return info, native.Uptime, err
}

func (s *session) qualifyIdentity(ctx context.Context, info nativeIdentity) (Info, error) {
	p, err := matchProfile(info.Description, info.Firmware, info.ObjectID, webmgmt.VerifiedOnly(ctx))
	if err != nil {
		return Info{}, err
	}
	if s.client.profile != nil && s.client.profile != p || s.profile != nil && s.profile != p {
		return Info{}, ErrUnsupportedProfile
	}
	s.profile = p
	s.stock3284 = p == &stock &&
		info.ObjectID == "1.3.6.1.4.1.28866.3.8" &&
		(info.Description == Model || info.Description == "TRENDnet "+Model)
	s.dualBoot = s.stock3284 && info.Boot == dualBootLoader
	return Info{
		Model: p.model, Firmware: p.firmware, Hardware: p.hardware, Boot: info.Boot,
		PortCount: p.ports, Draft: p.draft, Diagnostics: p.diagnostics, Backup: p.backup,
		TrafficCounters: s.hasMultiGigLayer2(),
		NTPRead:         s.dualBoot,
		RSTPConfig:      s.stock3284, SystemInfo: s.hasMultiGigLayer2(),
		MemberLAGDescriptions: s.stock3284,
		MirroringRead:         s.dualBoot,
	}, nil
}

func (s *session) read(ctx context.Context) (State, error) {
	vlans, err := s.vlans(ctx)
	if err != nil {
		return State{}, err
	}
	pvids, err := s.portVLANs(ctx)
	if err != nil {
		return State{}, err
	}
	var protection *topologyProtection
	if s.hasMultiGigLayer2() {
		protection = &topologyProtection{copper: s.profile.copper}
	}
	ports, err := s.physicalInterfaces(ctx, protection)
	if err != nil {
		return State{}, err
	}
	p := s.profile
	for index := 1; index <= p.ports; index++ {
		port := ports[index]
		policy := pvids[index]
		if _, present := vlans[policy.PVID]; !present {
			return State{}, errors.New("TRENDnet PVID refers to an unknown VLAN")
		}
		port.PVID, port.Admission, port.ingressFiltering = policy.PVID, policy.Admission, policy.ingressFiltering
		ports[index] = port
	}
	lags, err := s.lags(ctx, protection)
	if err != nil {
		return State{}, err
	}
	return State{Model: p.model, Firmware: p.firmware, VLANs: vlans, Interfaces: ports,
		LAGs: lags, topology: protection}, nil
}

func (s *session) physicalInterfaces(ctx context.Context, protection *topologyProtection) (map[int]Interface, error) {
	var rows []struct {
		Port        json.RawMessage `json:"phyInfIndex"`
		Description *string         `json:"phyInfportDescription"`
		Enabled     number          `json:"phyInfAdminStatus"`
		Link        number          `json:"phyInfLinkStatus"`
		Media       json.RawMessage `json:"phyInfMediaType"`
		BPDU        json.RawMessage `json:"phyInfBPDUPassThrough"`
		Mode        json.RawMessage `json:"phyInfMode"`
		Speed       json.RawMessage `json:"phyInfSpeed"`
		Duplex      json.RawMessage `json:"phyInfDuplex"`
		Flow        json.RawMessage `json:"phyInfFlowCtrl"`
		EAP         json.RawMessage `json:"phyInfEAPPassThrough"`
		Jumbo       json.RawMessage `json:"phyInfJumboFrameEnable"`
	}
	// The interface page is a separate authenticated lookup, not an RPC.
	if err := s.fields(ctx, "/iss/specific/phyInfEntry.js", &rows); err != nil {
		return nil, err
	}
	p := s.profile
	wantRows := p.ports
	if p.combo {
		wantRows += p.ports - p.copper
	}
	if len(rows) != wantRows {
		return nil, errors.New("incomplete TRENDnet physical interface table")
	}
	ports := make(map[int]Interface, p.ports)
	comboMedia := make(map[int]uint8)
	for _, row := range rows {
		var nativeIndex number
		if err := json.Unmarshal(row.Port, &nativeIndex); err != nil {
			return nil, errors.New("invalid TRENDnet physical interface index")
		}
		index := int(nativeIndex)
		combo := p.combo && index > p.copper
		if !p.validPort(index) || !combo && ports[index].Port != 0 || row.Description == nil ||
			row.Enabled != 1 && row.Enabled != 2 {
			return nil, errors.New("invalid TRENDnet physical interface row")
		}
		var media number
		if p.draft && (json.Unmarshal(row.Media, &media) != nil || media != 1 && media != 2) {
			return nil, errors.New("unexpected TRENDnet physical port media")
		}
		if combo {
			if comboMedia[index]&uint8(media) != 0 {
				return nil, errors.New("duplicate TRENDnet combo port media")
			}
			previous := ports[index]
			linkUp := row.Link == 1 || previous.LinkUp
			linkKnown := linkUp || row.Link == linkDown && (previous.Port == 0 || previous.LinkKnown)
			comboMedia[index] |= uint8(media)
			ports[index] = Interface{Port: index, LinkUp: linkUp, LinkKnown: linkKnown, Combo: true}
			continue
		}
		if p.draft && (index <= p.copper && media != 1 || index > p.copper && media != 2) {
			return nil, errors.New("unexpected TRENDnet physical port media")
		}
		// Unknown link codes must never qualify a port as safe to edit.
		port := Interface{
			Port: index, Description: *row.Description, Enabled: row.Enabled == 1,
			LinkUp: row.Link != linkDown, LinkKnown: row.Link == 1 || row.Link == linkDown,
		}
		if protection != nil {
			physical := &protection.ports[index-1]
			physical.indexWire, physical.mediaWire = string(row.Port), string(row.Media)
			physical.mode, physical.speed, physical.duplex = string(row.Mode), string(row.Speed), string(row.Duplex)
			physical.flow, physical.eap, physical.jumbo = string(row.Flow), string(row.EAP), string(row.Jumbo)
			// A missing or unknown value stays unqualified for a topology write.
			_ = json.Unmarshal(row.Media, &physical.media)
			_ = json.Unmarshal(row.BPDU, &physical.bpduPassthrough)
		}
		if p == &stock && row.Link == 1 {
			port.Negotiated = autoLinkSpeed(row.Mode, row.Speed)
		}
		ports[index] = port
	}
	if len(ports) != p.ports {
		return nil, errors.New("incomplete TRENDnet physical interface table")
	}
	return ports, nil
}

var frameAdmission = [...]string{"", "all", "tagged-only", "untagged-only"}

func (p *Interface) readVLANPolicy(row map[string]json.RawMessage) error {
	// Some captures of the PVID table omit these optional fields.
	if raw, exists := row["dot1qPortAcceptableFrameTypes"]; exists {
		var mode number
		if json.Unmarshal(raw, &mode) != nil || mode < 1 || int(mode) >= len(frameAdmission) {
			return errors.New("invalid TRENDnet frame admission mode")
		}
		p.Admission = frameAdmission[mode]
	}
	if raw, exists := row["dot1qPortIngressFiltering"]; exists {
		if json.Unmarshal(raw, &p.ingressFiltering) != nil || p.ingressFiltering != 1 && p.ingressFiltering != 2 {
			return errors.New("invalid TRENDnet ingress filtering mode")
		}
	}
	return nil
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

func (s *session) portVLANs(ctx context.Context) (map[int]Interface, error) {
	rows, err := s.pvids(ctx)
	if err != nil {
		return nil, err
	}
	ports := make(map[int]Interface, len(rows))
	for index, row := range rows {
		var id number
		if json.Unmarshal(row["dot1qPvid"], &id) != nil || !validVID(int(id)) {
			return nil, errors.New("invalid TRENDnet PVID")
		}
		port := Interface{Port: index, PVID: int(id)}
		if err := port.readVLANPolicy(row); err != nil {
			return nil, err
		}
		ports[index] = port
	}
	return ports, nil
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

func (s *session) lags(ctx context.Context, protection *topologyProtection) ([]LAG, error) {
	var rows []json.RawMessage
	if err := s.get(ctx, "laPortChannelEntry", &rows); err != nil {
		return nil, err
	}
	p := s.profile
	if len(rows) != p.lags {
		return nil, errors.New("incomplete TRENDnet LAG table")
	}
	lags := make([]LAG, p.lags)
	for _, raw := range rows {
		var row struct {
			Index   number          `json:"laPortChannelIfIndex"`
			Members string          `json:"laPortChannelMemberList"`
			Mode    json.RawMessage `json:"laPortChannelMode"`
			Active  *string         `json:"laPortChannelActivePortList"`
		}
		if err := json.Unmarshal(raw, &row); err != nil {
			return nil, errors.New("invalid TRENDnet LAG row")
		}
		id := int(row.Index) - p.ports
		members, err := decodePorts(row.Members, p.ports, 8)
		if id < 1 || id > len(lags) || lags[id-1].ID != 0 || err != nil {
			return nil, errors.New("invalid TRENDnet LAG row")
		}
		lag := LAG{ID: id, Members: members}
		if len(row.Mode) != 0 {
			var code number
			modes := [...]string{"", "lacp", "lacp", "static", "disabled"}
			if json.Unmarshal(row.Mode, &code) == nil && code >= 1 && int(code) < len(modes) {
				lag.Mode = modes[code]
				lag.modeCode = code
				// The exact TEG-3182WS and TEG-3284WS MIBs distinguish
				// active and passive on this firmware.
				if p.firmware == "1.00.003" {
					switch code {
					case 1:
						lag.LACPRole = switches.LACPRoleActive
					case 2:
						lag.LACPRole = switches.LACPRolePassive
					}
				}
				if protection != nil {
					protection.lagModes[id-1] = code
				}
			}
			// The Trunk Status UI uses the active bitmap for LACP only.
			if lag.Mode == "lacp" && row.Active != nil {
				active, err := decodePorts(*row.Active, p.ports, 8)
				if err != nil || !subset(active, members) {
					return nil, errors.New("invalid TRENDnet active LACP membership")
				}
				lag.ActiveMembers = append([]int{}, active...)
			}
		}
		if p.guardMemberLAGDescriptions {
			lag.unqualifiedDescriptionShape = lag.modeCode == 0 || !hasMemberOnlyLAGFields(raw)
		}
		lags[id-1] = lag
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
	return portsFromBitmap(bitmap, portCount)
}

func portsFromBitmap(bitmap []byte, portCount int) ([]int, error) {
	var ports []int
	for i := range len(bitmap) * 8 {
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
