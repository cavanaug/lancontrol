package switches

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

type STPPortRole string

const (
	STPPortRoleRoot       STPPortRole = "root"
	STPPortRoleDesignated STPPortRole = "designated"
	STPPortRoleAlternate  STPPortRole = "alternate"
	STPPortRoleBackup     STPPortRole = "backup"
	STPPortRoleDisabled   STPPortRole = "disabled"
	STPPortRoleMaster     STPPortRole = "master"
	STPPortRoleUnknown    STPPortRole = "unknown"
)

// WithTopologyKinds classifies standard STP labels at the driver boundary.
// Drivers can supply either kind explicitly when the native labels differ.
func (p STPPort) WithTopologyKinds(protocol string) STPPort {
	if p.RoleKind == "" {
		p.RoleKind = stpRoleKind(p.Role)
	}
	if p.StateKind == "" {
		p.StateKind = stpStateKind(p.State, protocol)
	}
	return p
}

func stpRoleKind(label string) STPPortRole {
	role := STPPortRole(strings.ToLower(strings.TrimSpace(label)))
	switch role {
	case "", STPPortRoleRoot, STPPortRoleDesignated, STPPortRoleAlternate, STPPortRoleBackup,
		STPPortRoleDisabled, STPPortRoleMaster:
		return role
	default:
		return STPPortRoleUnknown
	}
}

type STPPortState string

const (
	STPPortStateForwarding STPPortState = "forwarding"
	STPPortStateLearning   STPPortState = "learning"
	STPPortStateDiscarding STPPortState = "discarding"
	STPPortStateBlocking   STPPortState = "blocking"
	STPPortStateListening  STPPortState = "listening"
	STPPortStateDisabled   STPPortState = "disabled"
	STPPortStateLinkDown   STPPortState = "link down"
	STPPortStateUnknown    STPPortState = "unknown"
)

func stpStateKind(label, protocol string) STPPortState {
	state := STPPortState(strings.ToLower(strings.TrimSpace(label)))
	switch state {
	case STPPortStateBlocking, STPPortStateListening:
		// Rapid STP combines these legacy states into discarding.
		switch strings.ToLower(strings.TrimSpace(protocol)) {
		case "rstp", "mstp", "rapid-pvst", "ieee 802.1w":
			return STPPortStateDiscarding
		}
		return state
	case "", STPPortStateForwarding, STPPortStateLearning, STPPortStateDiscarding, STPPortStateDisabled, STPPortStateLinkDown:
		return state
	default:
		return STPPortStateUnknown
	}
}

// RSTPConfig describes the configured bridge settings, without root-election state.
// Protocol identifies the current global mode, including MSTP when a driver reports it.
type RSTPConfig struct {
	Enabled             bool   `json:"enabled"`
	Protocol            string `json:"protocol"`
	Priority            int    `json:"priority"`
	ForwardDelaySeconds int    `json:"forward_delay_seconds"`
	MaxAgeSeconds       int    `json:"max_age_seconds"`
	TransmitHoldCount   int    `json:"transmit_hold_count"`
	HelloTimeSeconds    int    `json:"hello_time_seconds"`
}

type RSTPIntent struct {
	Enabled             *bool       `json:"enabled,omitempty"`
	Protocol            *string     `json:"protocol,omitempty"`
	Priority            *int        `json:"priority,omitempty"`
	ForwardDelaySeconds *int        `json:"forward_delay_seconds,omitempty"`
	MaxAgeSeconds       *int        `json:"max_age_seconds,omitempty"`
	TransmitHoldCount   *int        `json:"transmit_hold_count,omitempty"`
	HelloTimeSeconds    *int        `json:"hello_time_seconds,omitempty"`
	ExpectedLivePorts   *[]string   `json:"expected_live_ports,omitempty"`
	Expected            *RSTPConfig `json:"-"`
}

func (i RSTPIntent) Validate() error {
	if i.Enabled == nil && i.Protocol == nil && !i.EditsBridgeSettings() {
		return ErrInvalidRequest
	}
	if i.Protocol != nil && *i.Protocol != "rstp" && *i.Protocol != "mstp" {
		return ErrInvalidRequest
	}
	if i.ExpectedLivePorts != nil && (i.Enabled == nil || i.EditsBridgeSettings()) {
		return ErrInvalidRequest
	}
	if err := validateExpectedLivePorts(i.ExpectedLivePorts); err != nil {
		return err
	}
	for _, setting := range []*int{i.Priority, i.ForwardDelaySeconds, i.MaxAgeSeconds, i.TransmitHoldCount, i.HelloTimeSeconds} {
		if setting != nil && *setting < 0 {
			return ErrInvalidRequest
		}
	}
	return nil
}

func (i RSTPIntent) EditsBridgeSettings() bool {
	return i.Priority != nil || i.ForwardDelaySeconds != nil || i.MaxAgeSeconds != nil ||
		i.TransmitHoldCount != nil || i.HelloTimeSeconds != nil
}

func (i RSTPIntent) Overlay(before RSTPConfig) RSTPConfig {
	topologySet(&before.Enabled, i.Enabled)
	topologySet(&before.Protocol, i.Protocol)
	topologySet(&before.Priority, i.Priority)
	topologySet(&before.ForwardDelaySeconds, i.ForwardDelaySeconds)
	topologySet(&before.MaxAgeSeconds, i.MaxAgeSeconds)
	topologySet(&before.TransmitHoldCount, i.TransmitHoldCount)
	topologySet(&before.HelloTimeSeconds, i.HelloTimeSeconds)
	return before
}

type RSTPReader interface {
	RSTPConfig(context.Context) (RSTPConfig, error)
}

type RSTPWriter interface {
	MutateRSTP(context.Context, RSTPIntent, bool) (Result, error)
}

type BPDUPassthroughPort struct {
	Port    string `json:"port"`
	Enabled bool   `json:"enabled"`
}

type BPDUPassthroughIntent struct {
	Enabled           *bool                 `json:"enabled"`
	Port              *string               `json:"port,omitempty"`
	ExpectedLivePorts *[]string             `json:"expected_live_ports,omitempty"`
	Expected          []BPDUPassthroughPort `json:"-"`
}

func (i BPDUPassthroughIntent) Validate() error {
	if i.Enabled == nil || i.Port != nil && (*i.Port == "" || strings.TrimSpace(*i.Port) != *i.Port) {
		return ErrInvalidRequest
	}
	return validateExpectedLivePorts(i.ExpectedLivePorts)
}

func (i BPDUPassthroughIntent) Overlay(before []BPDUPassthroughPort) []BPDUPassthroughPort {
	after := slices.Clone(before)
	for index := range after {
		if i.Port == nil || after[index].Port == *i.Port {
			after[index].Enabled = *i.Enabled
		}
	}
	return after
}

type BPDUPassthroughReader interface {
	BPDUPassthrough(context.Context) ([]BPDUPassthroughPort, error)
}

type BPDUPassthroughWriter interface {
	MutateBPDUPassthrough(context.Context, BPDUPassthroughIntent, bool) (Result, error)
}

func validateExpectedLivePorts(expected *[]string) error {
	if expected == nil {
		return nil
	}
	if len(*expected) == 0 {
		return ErrInvalidRequest
	}
	seen := make(map[string]bool, len(*expected))
	for _, port := range *expected {
		if port == "" || strings.TrimSpace(port) != port || seen[port] {
			return ErrInvalidRequest
		}
		seen[port] = true
	}
	return nil
}

// CheckExpectedLivePorts compares a complete physical-link read against the
// operator's explicit live-port set. With no set, require every link down.
func CheckExpectedLivePorts(expected *[]string, live []string) error {
	if expected == nil {
		if len(live) > 0 {
			return fmt.Errorf("%w: physical links must be down; live ports: %v", ErrConflict, live)
		}
		return nil
	}
	want := slices.Clone(*expected)
	got := slices.Clone(live)
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(want, got) {
		return fmt.Errorf("%w: expected live ports %v, found %v", ErrConflict, want, got)
	}
	return nil
}

type RSTPPointToPoint string

const (
	RSTPPointToPointAuto RSTPPointToPoint = "auto"
	RSTPPointToPointYes  RSTPPointToPoint = "yes"
	RSTPPointToPointNo   RSTPPointToPoint = "no"
)

// RSTPPortConfig holds administrator settings rather than operational role/state.
type RSTPPortConfig struct {
	Port         string           `json:"port"`
	Enabled      *bool            `json:"enabled,omitempty"` // Nil when firmware does not report administrative state.
	Priority     int              `json:"priority"`
	PathCost     int              `json:"path_cost"`
	Edge         bool             `json:"edge"`
	PointToPoint RSTPPointToPoint `json:"point_to_point"`
}

type RSTPPortIntent struct {
	Port         string            `json:"port"`
	Enabled      *bool             `json:"enabled,omitempty"`
	Priority     *int              `json:"priority,omitempty"`
	PathCost     *int              `json:"path_cost,omitempty"`
	Edge         *bool             `json:"edge,omitempty"`
	PointToPoint *RSTPPointToPoint `json:"point_to_point,omitempty"`
	Expected     *RSTPPortConfig   `json:"-"`
}

func (i RSTPPortIntent) Validate() error {
	if strings.TrimSpace(i.Port) == "" ||
		i.Enabled == nil && i.Priority == nil && i.PathCost == nil && i.Edge == nil && i.PointToPoint == nil {
		return ErrInvalidRequest
	}
	if i.Priority != nil && *i.Priority < 0 || i.PathCost != nil && *i.PathCost < 0 {
		return ErrInvalidRequest
	}
	if i.PointToPoint != nil {
		switch *i.PointToPoint {
		case RSTPPointToPointAuto, RSTPPointToPointYes, RSTPPointToPointNo:
		default:
			return ErrInvalidRequest
		}
	}
	return nil
}

func (i RSTPPortIntent) Overlay(before RSTPPortConfig) RSTPPortConfig {
	if i.Enabled != nil {
		before.Enabled = new(*i.Enabled)
	}
	topologySet(&before.Priority, i.Priority)
	topologySet(&before.PathCost, i.PathCost)
	topologySet(&before.Edge, i.Edge)
	topologySet(&before.PointToPoint, i.PointToPoint)
	return before
}

type RSTPPortReader interface {
	RSTPPorts(context.Context) ([]RSTPPortConfig, error)
}

type RSTPPortWriter interface {
	MutateRSTPPort(context.Context, RSTPPortIntent, bool) (Result, error)
}

type LoopDetectionMode string

const (
	LoopDetectionDisabled LoopDetectionMode = "disabled"
	LoopDetectionDetect   LoopDetectionMode = "detection"
	LoopDetectionPrevent  LoopDetectionMode = "prevention"
)

type LoopDetectionConfig struct {
	Enabled bool              `json:"enabled"`
	Mode    LoopDetectionMode `json:"mode,omitempty"`
}

type LoopDetectionPortStatus struct {
	Port   string `json:"port"`
	Status string `json:"status"`
}

type LoopDetectionIntent struct {
	Enabled  *bool                `json:"enabled,omitempty"`
	Mode     *LoopDetectionMode   `json:"mode,omitempty"`
	Expected *LoopDetectionConfig `json:"-"`
}

func (i LoopDetectionIntent) Validate() error {
	if i.Mode == nil {
		if i.Enabled != nil {
			return nil
		}
	} else if i.Enabled == nil {
		switch *i.Mode {
		case LoopDetectionDisabled, LoopDetectionDetect, LoopDetectionPrevent:
			return nil
		}
	}
	return ErrInvalidRequest
}

// ValidateEnabled rejects a mode selection on a firmware with a single toggle.
func (i LoopDetectionIntent) ValidateEnabled() error {
	if err := i.Validate(); err != nil {
		return err
	}
	if i.Mode != nil {
		return ErrUnsupported
	}
	return nil
}

type LoopDetectionReader interface {
	LoopDetectionConfig(context.Context) (LoopDetectionConfig, error)
}

type LoopDetectionPortsReader interface {
	LoopDetectionPorts(context.Context) ([]LoopDetectionPortStatus, error)
}

type LoopDetectionPortReader interface {
	LoopDetectionPorts(context.Context) ([]LoopDetectionPortStatus, error)
}

type LoopDetectionWriter interface {
	MutateLoopDetection(context.Context, LoopDetectionIntent, bool) (Result, error)
}

type LAGMode string

const (
	LAGModeDisabled LAGMode = "disabled"
	LAGModeStatic   LAGMode = "static"
	LAGModeLACP     LAGMode = "lacp"
)

type LACPRole string

const (
	LACPRoleActive  LACPRole = "active"
	LACPRolePassive LACPRole = "passive"
)

// LAGSlot contains configured membership, including available disabled slots.
type LAGSlot struct {
	ID      string   `json:"id"`
	Mode    LAGMode  `json:"mode"`
	Members []string `json:"members"`
}

type LAGIntent struct {
	ID       string    `json:"id"`
	Mode     *LAGMode  `json:"mode,omitempty"`
	Members  *[]string `json:"members,omitempty"`
	Expected *LAGSlot  `json:"-"`
}

func (i LAGIntent) Validate() error {
	if strings.TrimSpace(i.ID) == "" || i.Mode == nil && i.Members == nil {
		return ErrInvalidRequest
	}
	if i.Mode != nil && *i.Mode != LAGModeDisabled && *i.Mode != LAGModeStatic && *i.Mode != LAGModeLACP {
		return ErrInvalidRequest
	}
	return nil
}

type LACPSettings struct {
	SystemPriority       int    `json:"system_priority"`
	LoadBalanceAlgorithm string `json:"load_balance_algorithm"`
}

type LACPIntent struct {
	SystemPriority       *int          `json:"system_priority,omitempty"`
	LoadBalanceAlgorithm *string       `json:"load_balance_algorithm,omitempty"`
	Expected             *LACPSettings `json:"-"`
}

func (i LACPIntent) Validate() error {
	if i.SystemPriority == nil && i.LoadBalanceAlgorithm == nil ||
		i.SystemPriority != nil && (*i.SystemPriority < 0 || *i.SystemPriority > 65535) ||
		i.LoadBalanceAlgorithm != nil && strings.TrimSpace(*i.LoadBalanceAlgorithm) == "" {
		return ErrInvalidRequest
	}
	return nil
}

func (i LACPIntent) Overlay(before LACPSettings) LACPSettings {
	topologySet(&before.SystemPriority, i.SystemPriority)
	topologySet(&before.LoadBalanceAlgorithm, i.LoadBalanceAlgorithm)
	return before
}

type LACPPortTimeout string

const (
	LACPTimeoutLong  LACPPortTimeout = "long"
	LACPTimeoutShort LACPPortTimeout = "short"
)

type LACPPortConfig struct {
	Port    string          `json:"port"`
	Timeout LACPPortTimeout `json:"timeout"`
}

type LACPPortIntent struct {
	Port     string           `json:"port"`
	Timeout  *LACPPortTimeout `json:"timeout,omitempty"`
	Expected *LACPPortConfig  `json:"-"`
}

func (i LACPPortIntent) Validate() error {
	if strings.TrimSpace(i.Port) == "" || i.Timeout == nil ||
		(*i.Timeout != LACPTimeoutLong && *i.Timeout != LACPTimeoutShort) {
		return ErrInvalidRequest
	}
	return nil
}

type LinkAggregationConfig struct {
	Slots    []LAGSlot        `json:"slots"`
	LACP     LACPSettings     `json:"lacp"`
	PortLACP []LACPPortConfig `json:"port_lacp"`
}

type LinkAggregationConfigReader interface {
	LinkAggregationConfig(context.Context) (LinkAggregationConfig, error)
}

type LAGWriter interface {
	MutateLAG(context.Context, LAGIntent, bool) (Result, error)
}

type LACPWriter interface {
	MutateLACP(context.Context, LACPIntent, bool) (Result, error)
}

type LACPPortWriter interface {
	MutateLACPPort(context.Context, LACPPortIntent, bool) (Result, error)
}

func topologySet[T any](value *T, patch *T) {
	if patch != nil {
		*value = *patch
	}
}
