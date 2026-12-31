package tplinkjetstream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
)

type fixtureDiagnostics struct {
	jumbo *switches.JumboFrameConfig
	tree  *switches.STPStatus
	rstp  *switches.RSTPConfig
	igmp  *switches.MulticastSnoopingGlobal
}

// These stores have matching response shapes in the eight qualified demos.
// Older captures contain only the inventory tables and remain usable.
func loadFixtureDiagnostics(ctx context.Context, root *os.Root, p profile) (fixtureDiagnostics, error) {
	var result fixtureDiagnostics
	var jumbo struct {
		Size int `json:"jumbo"`
	}
	var stp struct {
		Enabled *int `json:"enable"`
		Mode    int  `json:"mode"`
	}
	var timers struct {
		Priority *int `json:"citsPriority"`
		Hello    int  `json:"helloTime"`
		MaxAge   int  `json:"maxAge"`
		Forward  int  `json:"forwordDelay"`
		Hold     int  `json:"txholdCount"`
	}
	var topology stpSummary
	var igmp struct {
		Enabled  *int `json:"igmp_snooping"`
		Validate *int `json:"header_validation"`
	}
	for _, file := range []struct {
		name string
		data any
	}{
		{"swtPortCfgModel", &jumbo}, {"stpCfg", &stp}, {"stpCfgPara", &timers},
		{"stpSummary", &topology}, {"igmpGlobalCfg", &igmp},
	} {
		body, err := readFixtureFile(ctx, root, file.name+".json")
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fixtureDiagnostics{}, fmt.Errorf("read TP-Link fixture %s: %w", file.name, err)
		}
		if err := decodeEnvelope(file.name, body, file.data); err != nil {
			return fixtureDiagnostics{}, err
		}
		switch file.name {
		case "swtPortCfgModel":
			if jumbo.Size < 1518 || jumbo.Size > 9216 {
				return fixtureDiagnostics{}, fmt.Errorf("invalid TP-Link Ethernet frame size")
			}
			result.jumbo = &switches.JumboFrameConfig{FrameSizeBytes: jumbo.Size}
		case "stpCfg":
			if !fixtureFlag(stp.Enabled) || stp.Mode < 1 || stp.Mode > 3 {
				return fixtureDiagnostics{}, fmt.Errorf("invalid TP-Link spanning tree configuration")
			}
		case "stpCfgPara":
			if timers.Priority == nil || *timers.Priority < 0 || *timers.Priority > 61440 ||
				timers.Hello < 1 || timers.Hello > 10 || timers.MaxAge < 6 || timers.MaxAge > 40 ||
				timers.Forward < 4 || timers.Forward > 30 || timers.Hold < 1 || timers.Hold > 20 {
				return fixtureDiagnostics{}, fmt.Errorf("invalid TP-Link spanning tree bridge settings")
			}
		case "stpSummary":
			row, err := p.decodeSTPSummary(topology)
			if err != nil {
				return fixtureDiagnostics{}, err
			}
			result.tree = &row
		case "igmpGlobalCfg":
			if !fixtureFlag(igmp.Enabled) || !fixtureFlag(igmp.Validate) {
				return fixtureDiagnostics{}, fmt.Errorf("invalid TP-Link IGMP snooping configuration")
			}
			validate := *igmp.Validate == 1
			result.igmp = &switches.MulticastSnoopingGlobal{Enabled: *igmp.Enabled == 1, ValidateIPv4Headers: &validate}
		}
	}
	if stp.Enabled != nil {
		enabled := *stp.Enabled == 1
		protocol := [...]string{"", "stp", "rstp", "mstp"}[stp.Mode]
		if result.tree != nil {
			if result.tree.Enabled && (!enabled || result.tree.Version != protocol) {
				return fixtureDiagnostics{}, fmt.Errorf("TP-Link spanning tree configuration and summary disagree")
			}
			if enabled && !result.tree.Enabled {
				// An all-placeholder summary does not establish operational
				// state for a bridge with spanning tree configured on.
				result.tree = nil
			}
		}
		if timers.Priority != nil {
			result.rstp = &switches.RSTPConfig{
				Enabled: enabled, Protocol: protocol,
				Priority: *timers.Priority, HelloTimeSeconds: timers.Hello, MaxAgeSeconds: timers.MaxAge,
				ForwardDelaySeconds: timers.Forward, TransmitHoldCount: timers.Hold,
			}
		}
	}
	return result, nil
}

func fixtureFlag(value *int) bool {
	return value != nil && (*value == 0 || *value == 1)
}

type stpSummary struct {
	State      string          `json:"spanningTree"`
	Mode       string          `json:"spanningTreeMode"`
	Bridge     string          `json:"localBridge"`
	RootBridge string          `json:"rootBridge"`
	RootPort   string          `json:"rootPort"`
	PathCost   json.RawMessage `json:"externPathCost"`
}

func (p profile) decodeSTPSummary(data stpSummary) (switches.STPStatus, error) {
	row := switches.STPStatus{Ports: []switches.STPPort{}}
	if data.State == "---" && data.Mode == "---" && data.Bridge == "---" &&
		data.RootBridge == "---" && data.RootPort == "---" && string(data.PathCost) == `"---"` {
		return row, nil
	}
	mode := strings.ToLower(data.Mode)
	if data.State != "Enable" || (mode != "stp" && mode != "rstp" && mode != "mstp") ||
		!fixtureBridgeID(data.Bridge) || !fixtureBridgeID(data.RootBridge) {
		return switches.STPStatus{}, fmt.Errorf("invalid TP-Link spanning tree summary")
	}
	var cost *uint32
	if err := json.Unmarshal(data.PathCost, &cost); err != nil || cost == nil {
		return switches.STPStatus{}, fmt.Errorf("invalid TP-Link spanning tree path cost")
	}
	if data.RootPort != "---" {
		if _, ok := p.portNumber(data.RootPort); !ok {
			return switches.STPStatus{}, fmt.Errorf("invalid TP-Link spanning tree root port")
		}
		row.RootPort = data.RootPort
	}
	row.Enabled, row.Version, row.RootPathCost = true, mode, cost
	row.BridgeID, row.RootBridgeID = data.Bridge, data.RootBridge
	return row, nil
}

func fixtureBridgeID(value string) bool {
	priority, address, ok := strings.Cut(value, "---")
	if !ok {
		return false
	}
	_, priorityErr := strconv.ParseUint(priority, 10, 16)
	mac, macErr := net.ParseMAC(address)
	return priorityErr == nil && macErr == nil && len(mac) == 6
}

func (s *fixtureSession) bindDiagnostics(conn *switches.Connection) {
	if s.diagnostics.jumbo != nil {
		conn.JumboFrames = s
	}
	if s.diagnostics.rstp != nil {
		conn.RSTPConfigRead = s
	}
	if s.diagnostics.tree != nil {
		conn.STP = s
	}
	if s.diagnostics.igmp != nil {
		conn.IGMPConfigRead, conn.IGMP = s, s
	}
}

func (s *fixtureSession) readDiagnostics(ctx context.Context) (fixtureDiagnostics, error) {
	s.replay.mu.Lock()
	defer s.replay.mu.Unlock()
	if s.closed {
		return fixtureDiagnostics{}, switches.ErrSessionExpired
	}
	return s.diagnostics, ctx.Err()
}

func (s *fixtureSession) JumboFrames(ctx context.Context) (switches.JumboFrameConfig, error) {
	config, err := s.readDiagnostics(ctx)
	if err != nil {
		return switches.JumboFrameConfig{}, err
	}
	return *config.jumbo, nil
}

func (s *fixtureSession) RSTPConfig(ctx context.Context) (switches.RSTPConfig, error) {
	config, err := s.readDiagnostics(ctx)
	if err != nil {
		return switches.RSTPConfig{}, err
	}
	return *config.rstp, nil
}

func (s *fixtureSession) SpanningTree(ctx context.Context) (switches.STPStatus, error) {
	config, err := s.readDiagnostics(ctx)
	if err != nil {
		return switches.STPStatus{}, err
	}
	row := *config.tree
	if row.RootPathCost != nil {
		cost := *row.RootPathCost
		row.RootPathCost = &cost
	}
	return row, nil
}

func (s *fixtureSession) IGMPConfig(ctx context.Context) (switches.MulticastSnoopingConfig, error) {
	config, err := s.readDiagnostics(ctx)
	if err != nil {
		return switches.MulticastSnoopingConfig{}, err
	}
	global := *config.igmp
	validate := *global.ValidateIPv4Headers
	global.ValidateIPv4Headers = &validate
	return switches.MulticastSnoopingConfig{Global: global, VLANs: []switches.MulticastSnoopingVLAN{}, VLANsUnavailable: true}, nil
}

func (s *fixtureSession) IGMPSnooping(ctx context.Context) (switches.IGMPStatus, error) {
	config, err := s.IGMPConfig(ctx)
	if err != nil {
		return switches.IGMPStatus{}, err
	}
	return switches.IGMPStatus{Enabled: config.Global.Enabled, Groups: []switches.MulticastGroup{}, GroupsUnavailable: true}, nil
}
