// Package config loads the offline configuration for lanctl-snmpd.
package config

import (
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/cavanaug/lancontrol/internal/drivers/switching/openwrt"
	"github.com/cavanaug/lancontrol/internal/snmpadapter"
	"github.com/cavanaug/lancontrol/internal/switchclient"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

type Config struct {
	StateDir               string
	EngineEnterprise       uint32 // Zero when omitted; required for SNMPv3 users.
	AllowNativeSNMPTargets bool
	Targets                []Target
}

type Target struct {
	ID      string
	Listen  netip.AddrPort
	Switch  switchclient.Config
	Refresh snmpadapter.RefreshOptions
	SNMP    SNMP
}

type fileConfig struct {
	StateDir               string       `json:"state_dir"`
	EngineEnterprise       *uint32      `json:"engine_enterprise"`
	AllowNativeSNMPTargets bool         `json:"allow_native_snmp_targets"`
	Poll                   pollConfig   `json:"poll"`
	Targets                []fileTarget `json:"targets"`
}

type fileTarget struct {
	ID     string       `json:"id"`
	Listen string       `json:"listen"`
	Switch switchConfig `json:"switch"`
	SNMP   snmpConfig   `json:"snmp"`
}

type switchConfig struct {
	Host         string `json:"host"`
	Username     string `json:"username"`
	PasswordEnv  string `json:"password_env"`
	AllowHTTP    bool   `json:"allow_http"`
	VerifiedOnly *bool  `json:"verified_only"`
}

type pollConfig struct {
	PortInterval   *string `json:"port_interval"`
	PortMaxAge     *string `json:"port_max_age"`
	SystemInterval *string `json:"system_interval"`
	SystemMaxAge   *string `json:"system_max_age"`
	Timeout        *string `json:"timeout"`
}

var targetIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
var reservedFilename = regexp.MustCompile(`^(con|prn|aux|nul|com[1-9]|lpt[1-9])$`)
var envNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Load validates a JSON configuration and resolves its environment secrets.
// It does not modify state, resolve backend addresses, or open connections.
func Load(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read snmpd config: %w", err)
	}
	raw, err := decodeConfig(data)
	if err != nil {
		return Config{}, err
	}
	if strings.TrimSpace(raw.StateDir) == "" {
		return Config{}, fmt.Errorf("state_dir is required")
	}
	// Match the durable engine's treatment of the final state directory path.
	info, err := os.Lstat(filepath.Clean(raw.StateDir))
	if err != nil || !info.IsDir() {
		return Config{}, fmt.Errorf("state_dir must be an existing directory, not a symlink")
	}
	if len(raw.Targets) == 0 {
		return Config{}, fmt.Errorf("targets must contain at least one target")
	}
	refresh, err := raw.Poll.resolve()
	if err != nil {
		return Config{}, err
	}
	cfg := Config{
		StateDir: raw.StateDir, AllowNativeSNMPTargets: raw.AllowNativeSNMPTargets,
		Targets: make([]Target, 0, len(raw.Targets)),
	}
	if raw.EngineEnterprise != nil {
		cfg.EngineEnterprise = *raw.EngineEnterprise
		if cfg.EngineEnterprise == 0 || cfg.EngineEnterprise > (1<<31)-1 {
			return Config{}, fmt.Errorf("engine_enterprise must be an integer from 1 to 2147483647")
		}
	}
	ids := make(map[string]int, len(raw.Targets))
	hosts := make(map[string]int, len(raw.Targets))
	endpoints := make(map[string]int, len(raw.Targets))
	for i, target := range raw.Targets {
		id := strings.ToLower(target.ID)
		if !targetIDPattern.MatchString(target.ID) || reservedFilename.MatchString(id) {
			return Config{}, fmt.Errorf("targets[%d].id must be a safe filename identifier", i)
		}
		if previous, exists := ids[id]; exists {
			return Config{}, fmt.Errorf("targets[%d].id duplicates targets[%d].id (case-insensitive)", i, previous)
		}
		ids[id] = i

		listen, err := netip.ParseAddrPort(target.Listen)
		if err != nil || listen.Port() == 0 {
			return Config{}, fmt.Errorf("targets[%d].listen must be a literal IP address with a nonzero UDP port", i)
		}
		listen = netip.AddrPortFrom(listen.Addr().Unmap(), listen.Port())
		for j, previous := range cfg.Targets {
			if listenersOverlap(listen, previous.Listen) {
				return Config{}, fmt.Errorf("targets[%d].listen overlaps targets[%d].listen", i, j)
			}
		}

		hostPath := fmt.Sprintf("targets[%d].switch.host", i)
		endpoint, err := target.Switch.endpoint()
		if err != nil {
			return Config{}, fmt.Errorf("%s: %w", hostPath, err)
		}
		if previous, exists := hosts[target.Switch.Host]; exists {
			return Config{}, fmt.Errorf("%s duplicates targets[%d].switch.host", hostPath, previous)
		}
		if previous, exists := endpoints[endpoint]; exists {
			return Config{}, fmt.Errorf("%s points to the same backend endpoint as targets[%d].switch.host", hostPath, previous)
		}
		hosts[target.Switch.Host] = i
		endpoints[endpoint] = i

		password, err := target.Switch.password()
		if err != nil {
			return Config{}, fmt.Errorf("targets[%d].switch.password_env: %w", i, err)
		}
		snmp, err := target.SNMP.resolve()
		if err != nil {
			return Config{}, fmt.Errorf("targets[%d].snmp.%w", i, err)
		}
		if len(snmp.Users) > 0 && cfg.EngineEnterprise == 0 {
			return Config{}, fmt.Errorf("engine_enterprise is required for targets[%d] with SNMPv3 users", i)
		}
		cfg.Targets = append(cfg.Targets, Target{
			ID: target.ID, Listen: listen, Refresh: refresh, SNMP: snmp,
			Switch: switchclient.Config{
				Host: target.Switch.Host, Username: target.Switch.Username, Password: password,
				AllowHTTP: target.Switch.AllowHTTP, VerifiedOnly: target.Switch.VerifiedOnly == nil || *target.Switch.VerifiedOnly,
			},
		})
	}
	return cfg, nil
}

func listenersOverlap(a, b netip.AddrPort) bool {
	// An unspecified socket can be dual-stack. Ignore IPv6 zones when comparing
	// addresses because a zone's name and numeric index may refer to the same interface.
	return a.Port() == b.Port() &&
		(a.Addr().IsUnspecified() || b.Addr().IsUnspecified() || a.Addr().WithZone("") == b.Addr().WithZone(""))
}

func (s switchConfig) endpoint() (string, error) {
	if s.ssh() {
		if s.VerifiedOnly == nil || *s.VerifiedOnly {
			return "", fmt.Errorf("OpenWrt SSH requires verified_only: false because the driver admits generic OpenWrt profiles")
		}
		address, err := openwrt.SSHAddress(s.Host, s.Username)
		if err != nil {
			return "", err
		}
		return "ssh://" + address, nil
	}
	origin, err := webmgmt.Origin(s.Host, s.AllowHTTP)
	if err != nil {
		return "", fmt.Errorf("use a switch hostname, IP address, or HTTP(S) origin; explicit HTTP requires allow_http")
	}
	port := uint64(443)
	if origin.Scheme == "http" {
		port = 80
	}
	if raw := origin.Port(); raw != "" {
		port, err = strconv.ParseUint(raw, 10, 16)
		if err != nil || port == 0 {
			return "", fmt.Errorf("backend port must be between 1 and 65535")
		}
	} else if strings.HasSuffix(origin.Host, ":") {
		return "", fmt.Errorf("backend port is empty")
	}
	host := origin.Hostname()
	if addr, err := netip.ParseAddr(host); err == nil {
		host = addr.Unmap().String()
	} else {
		if strings.ContainsAny(host, ":[]%") {
			return "", fmt.Errorf("invalid backend IP address")
		}
		host = strings.ToLower(strings.TrimSuffix(host, "."))
		if host == "" {
			return "", fmt.Errorf("backend hostname is empty")
		}
	}
	return net.JoinHostPort(host, strconv.FormatUint(port, 10)), nil
}

func (s switchConfig) ssh() bool {
	scheme, _, explicit := strings.Cut(s.Host, "://")
	return explicit && strings.EqualFold(scheme, "ssh")
}

func (s switchConfig) password() (string, error) {
	if s.ssh() {
		if s.PasswordEnv != "" {
			return "", fmt.Errorf("must be omitted for OpenWrt SSH public-key authentication")
		}
		return "", nil
	}
	return resolveSecret(s.PasswordEnv, 1)
}

func (p pollConfig) resolve() (snmpadapter.RefreshOptions, error) {
	options := snmpadapter.DefaultRefreshOptions()
	for _, field := range []struct {
		name     string
		raw      *string
		duration *time.Duration
	}{
		{"port_interval", p.PortInterval, &options.PortInterval},
		{"port_max_age", p.PortMaxAge, &options.PortMaxAge},
		{"system_interval", p.SystemInterval, &options.SystemInterval},
		{"system_max_age", p.SystemMaxAge, &options.SystemMaxAge},
		{"timeout", p.Timeout, &options.Timeout},
	} {
		if field.raw == nil {
			continue
		}
		parsed, err := time.ParseDuration(*field.raw)
		if err != nil || parsed <= 0 {
			return snmpadapter.RefreshOptions{}, fmt.Errorf("poll.%s must be a positive duration string (for example, \"15s\")", field.name)
		}
		*field.duration = parsed
	}
	const minRefreshInterval = 6 * time.Second
	if options.PortInterval < minRefreshInterval {
		return snmpadapter.RefreshOptions{}, fmt.Errorf("poll.port_interval must be at least %s", minRefreshInterval)
	}
	if options.SystemInterval < minRefreshInterval {
		return snmpadapter.RefreshOptions{}, fmt.Errorf("poll.system_interval must be at least %s", minRefreshInterval)
	}
	if options.PortMaxAge < options.PortInterval {
		return snmpadapter.RefreshOptions{}, fmt.Errorf("poll.port_max_age must be at least poll.port_interval")
	}
	if options.SystemMaxAge < options.SystemInterval {
		return snmpadapter.RefreshOptions{}, fmt.Errorf("poll.system_max_age must be at least poll.system_interval")
	}
	return options, nil
}

func resolveSecret(envName string, minBytes int) (string, error) {
	if !envNamePattern.MatchString(envName) {
		return "", fmt.Errorf("a valid environment variable name is required")
	}
	value := os.Getenv(envName)
	if value == "" {
		return "", fmt.Errorf("the referenced environment variable is unset or empty")
	}
	if len(value) < minBytes {
		return "", fmt.Errorf("the referenced secret must contain at least %d bytes", minBytes)
	}
	return value, nil
}
