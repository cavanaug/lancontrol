// Package inventory resolves shared CLI aliases, device inventory, and credentials.
package inventory

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"go.yaml.in/yaml/v3"
)

const maxConfigBytes = 1 << 20

var (
	aliasName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
	errConfig = errors.New("invalid lancontrol device inventory")
)

type device struct {
	Host     string   `yaml:"host"`
	Vendor   string   `yaml:"vendor"`
	Model    string   `yaml:"model"`
	Type     string   `yaml:"type"` // Legacy shorthand for a single type.
	Types    []string `yaml:"types"`
	Username string   `yaml:"username"`
	Password string   `yaml:"password"`
}

// document models both the split client config.yaml (with Inventory + Auth +
// preferences) and the legacy single-file config.yaml (with Devices + SOPS).
type document struct {
	Inventory               string                    `yaml:"inventory"`
	Devices                 map[string]device         `yaml:"devices"`
	Auth                    map[string]authProfile    `yaml:"auth"`
	Secrets                 map[string]secretProvider `yaml:"-"` // Populated after validating the YAML keys.
	BackupKeyAlias          string                    `yaml:"-"`
	BackupKeys              map[string]secretProvider `yaml:"-"`                  // Legacy backup-only providers.
	BackupKeyProfile        string                    `yaml:"backup_key_profile"` // Legacy selector.
	FirmwareBackupDirectory string                    `yaml:"firmware_backup_directory"`
	SOPS                    map[string]yaml.Node      `yaml:"sops"`
}

type source struct {
	document
	path      string
	configDir string
	data      []byte
	sshInv    *sshInventory
}

// Target is an endpoint resolved from one inventory snapshot, or a direct
// target if the input did not name a configured alias or host.
type Target struct {
	Host, Username string
	Vendor, Model  string
	Types          []string
	WiFi           bool
	alias          string
	authName       string
	config         *source
}

func Resolve(name string) (Target, error) {
	direct := Target{Host: name}
	config, err := load()
	if err != nil {
		return Target{}, err
	}
	if config.sshInv != nil {
		if target, ok := config.sshInv.resolve(config, name); ok {
			return target, nil
		}
		return direct, nil
	}
	alias := strings.ToLower(name)
	if !aliasName.MatchString(alias) {
		return direct, nil
	}
	row, found := config.Devices[alias]
	if !found {
		return direct, nil
	}
	return Target{
		Host: row.Host, Username: row.Username, Vendor: row.Vendor, Model: row.Model,
		Types: slices.Clone(row.Types), WiFi: slices.Contains(row.Types, "wifi"),
		alias: alias, config: config,
	}, nil
}

func isDialableAddressOrFQDN(token string) bool {
	if _, err := netip.ParseAddr(strings.Trim(token, "[]")); err == nil {
		return true
	}
	return strings.Contains(token, ".")
}

func rewriteHost(baseHost, newHostname string) string {
	if !strings.Contains(baseHost, "://") {
		return newHostname
	}
	u, err := url.Parse(baseHost)
	if err != nil {
		return baseHost
	}
	port := u.Port()
	if port != "" {
		u.Host = net.JoinHostPort(newHostname, port)
	} else if strings.Contains(newHostname, ":") {
		u.Host = "[" + newHostname + "]"
	} else {
		u.Host = newHostname
	}
	return u.String()
}

// Endpoint applies an explicit username override to an alias, including one
// whose SSH URL embeds a different default username.
func (t Target) Endpoint(username string) (string, string) {
	if t.config == nil {
		return t.Host, username
	}
	if endpoint, err := url.Parse(t.Host); err == nil && endpoint.Scheme == "ssh" && endpoint.User != nil {
		if username == "" {
			return t.Host, endpoint.User.Username()
		}
		endpoint.User = url.User(username)
		return endpoint.String(), username
	}
	if username == "" {
		username = t.Username
	}
	return t.Host, username
}

// Password resolves credentials via either a configured pluggable auth profile
// (command, sops, or env) or a legacy inline SOPS password.
func (t Target) Password(ctx context.Context) (string, error) {
	if t.config == nil {
		return "", nil
	}
	if t.authName != "" {
		prof, ok := t.config.Auth[t.authName]
		if !ok {
			return "", fmt.Errorf("unknown lancontrol auth profile %q for device %q", t.authName, t.alias)
		}
		return resolveAuthPassword(ctx, t.config.configDir, t.authName, prof, t.Host)
	}
	if t.config.SOPS == nil {
		return "", nil
	}
	if err := t.config.checkAuthentication(); err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, "sops", "decrypt", "--input-type", "yaml", "--output-type", "yaml",
		"--filename-override", t.config.path)
	cmd.Stdin = bytes.NewReader(t.config.data)
	cmd.Stderr = io.Discard
	data, err := cmd.Output()
	if errors.Is(err, exec.ErrNotFound) {
		return "", errors.New("install sops to use the saved switch password")
	}
	if err != nil {
		return "", errors.New("could not verify and decrypt the saved switch password with sops")
	}
	defer clear(data)
	decrypted, err := decodeLegacyDocument(data)
	if err != nil || decrypted.SOPS != nil {
		return "", errors.New("sops did not return a verified device inventory")
	}
	row, found := decrypted.Devices[t.alias]
	original := t.config.Devices[t.alias]
	hasPassword := original.Password != ""
	if !found || row.Host != t.Host || row.Username != t.Username ||
		row.Vendor != t.Vendor || row.Model != t.Model || !slices.Equal(row.Types, original.Types) ||
		hasPassword != (row.Password != "") || encrypted(row.Password) {
		return "", errors.New("the decrypted inventory does not match the selected device alias")
	}
	return row.Password, nil
}

func Aliases() ([]string, error) {
	config, err := load()
	if err != nil {
		return nil, err
	}
	if config.sshInv != nil {
		return slices.Clone(config.sshInv.aliases), nil
	}
	return slices.Sorted(maps.Keys(config.Devices)), nil
}

// FirmwareBackupDirectory reads the optional client-side backup root.
func FirmwareBackupDirectory() (string, error) {
	config, err := load()
	if err != nil {
		return "", err
	}
	return config.FirmwareBackupDirectory, nil
}

func List(w io.Writer) error {
	aliases, err := Aliases()
	if err != nil {
		return err
	}
	for _, alias := range aliases {
		if _, err := fmt.Fprintln(w, alias); err != nil {
			return err
		}
	}
	return nil
}

// CompleteConnect adds device aliases only when completing a connect command.
func CompleteConnect(commands []string, line []rune, cursor int) []string {
	if cursor < 0 || cursor > len(line) {
		return commands
	}
	prefix := strings.TrimLeftFunc(string(line[:cursor]), unicode.IsSpace)
	split := strings.IndexFunc(prefix, unicode.IsSpace)
	if split < 0 || !strings.EqualFold(prefix[:split], "connect") || len(strings.Fields(prefix[split:])) > 1 {
		return commands
	}
	aliases, err := Aliases()
	if err == nil {
		for _, alias := range aliases {
			commands = append(commands, "connect "+alias)
		}
	}
	return commands
}

func defaultConfigDir() (string, error) {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if !filepath.IsAbs(dir) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "lancontrol"), nil
}

func resolveConfigPath(envPath string) (string, string, error) {
	if envPath != "" {
		expanded := expandPath(envPath, "")
		if !filepath.IsAbs(expanded) {
			return "", "", errors.New("LANCONTROL_CONFIG must be an absolute path")
		}
		return expanded, filepath.Dir(expanded), nil
	}
	dir, err := defaultConfigDir()
	if err != nil {
		return "", "", nil
	}
	return filepath.Join(dir, "config.yaml"), dir, nil
}

// WLANRegistryPath returns the reservation file beside the selected client
// config. Every AP queried with that config uses the same registry.
func WLANRegistryPath() (string, error) {
	path, _, err := resolveConfigPath(strings.TrimSpace(os.Getenv("LANCONTROL_CONFIG")))
	if err != nil {
		return "", err
	}
	if path == "" {
		return "", errors.New("could not locate the lancontrol WLAN ID registry")
	}
	return path + ".wlan-ids.v1", nil
}

func loadClientConfig(requireExplicitConfig bool) (*source, error) {
	envPath := strings.TrimSpace(os.Getenv("LANCONTROL_CONFIG"))
	cfgPath, cfgDir, err := resolveConfigPath(envPath)
	if err != nil {
		return nil, err
	}
	src := &source{path: cfgPath, configDir: cfgDir}

	if cfgPath != "" {
		file, err := os.Open(cfgPath)
		if err == nil {
			rawCfg, readErr := io.ReadAll(io.LimitReader(file, maxConfigBytes+1))
			file.Close()
			if readErr != nil || len(rawCfg) > maxConfigBytes {
				return nil, errors.New("could not read lancontrol config.yaml or it exceeds 1 MiB")
			}
			doc, decErr := decodeConfigDocument(rawCfg)
			if decErr != nil {
				return nil, decErr
			}
			src.document = doc
			src.data = rawCfg
		} else if !errors.Is(err, os.ErrNotExist) || (requireExplicitConfig && envPath != "") {
			return nil, errors.New("could not open lancontrol config.yaml")
		}
	}
	return src, nil
}

func load() (*source, error) {
	src, err := loadClientConfig(false)
	if err != nil {
		return nil, err
	}
	cfgDir := src.configDir

	// Determine inventory path: LANCONTROL_INVENTORY > config.yaml inventory > sibling `inventory`.
	invPath := ""
	explicitInv := false
	if envInv := strings.TrimSpace(os.Getenv("LANCONTROL_INVENTORY")); envInv != "" {
		invPath = expandPath(envInv, "")
		if !filepath.IsAbs(invPath) {
			return nil, errors.New("LANCONTROL_INVENTORY must be an absolute path")
		}
		explicitInv = true
	} else if src.Inventory != "" {
		invPath = expandPath(src.Inventory, cfgDir)
		explicitInv = true
	} else if cfgDir != "" {
		invPath = filepath.Join(cfgDir, "inventory")
	}

	if invPath != "" {
		sshInv, invErr := loadSSHInventory(invPath, src.Auth)
		if invErr == nil {
			src.sshInv = sshInv
			return src, nil
		}
		if explicitInv || !errors.Is(invErr, os.ErrNotExist) {
			return nil, invErr
		}
	}

	// Legacy single-file fallback: devices: embedded inside config.yaml.
	if src.Devices != nil {
		for _, row := range src.Devices {
			if row.Password != "" && (!encrypted(row.Password) || src.SOPS == nil) {
				return nil, errors.New("password fields in lancontrol config.yaml must be encrypted with sops")
			}
		}
	}

	return src, nil
}

func decodeConfigDocument(data []byte) (document, error) {
	var parsed struct {
		document `yaml:",inline"`
		// Untyped YAML keys let validation reject null and non-string names
		// rather than allowing the decoder to discard or coerce them.
		Secrets    map[any]secretProvider `yaml:"secrets"`
		BackupKey  yaml.Node              `yaml:"backup_key"`
		BackupKeys map[any]secretProvider `yaml:"backup_keys"`
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&parsed); err != nil {
		if errors.Is(err, io.EOF) {
			return document{}, nil
		}
		return document{}, errConfig
	}
	var extra yaml.Node
	if err := decoder.Decode(&extra); err != io.EOF {
		return document{}, errConfig
	}
	doc := parsed.document
	if path := doc.FirmwareBackupDirectory; path != "" &&
		(!filepath.IsAbs(expandPath(path, "")) || strings.ContainsFunc(path, unicode.IsControl)) {
		return document{}, errors.New("firmware_backup_directory in lancontrol config.yaml must be an absolute path without control characters")
	}
	if doc.Inventory != "" && strings.ContainsFunc(doc.Inventory, unicode.IsControl) {
		return document{}, errors.New("inventory path in lancontrol config.yaml must not contain control characters")
	}
	for name, prof := range doc.Auth {
		if err := validateAuthProfile(name, prof); err != nil {
			return document{}, err
		}
	}
	if parsed.Secrets != nil || parsed.BackupKey.Kind != 0 {
		if parsed.BackupKeys != nil || doc.BackupKeyProfile != "" {
			return document{}, fmt.Errorf("%w: use secrets and backup_key or legacy backup_keys and backup_key_profile, not both", errConfig)
		}
		secrets, err := decodeSecretProviders(parsed.Secrets, "secrets")
		if err != nil {
			return document{}, err
		}
		doc.Secrets = secrets
		if node := parsed.BackupKey; node.Kind != 0 {
			if node.Kind != yaml.ScalarNode || node.ShortTag() != "!!str" || !aliasName.MatchString(node.Value) {
				return document{}, fmt.Errorf("%w: backup_key must be a secret alias", errConfig)
			}
			if _, ok := secrets[node.Value]; !ok {
				return document{}, fmt.Errorf("%w: backup_key must name an alias under secrets", errConfig)
			}
			doc.BackupKeyAlias = node.Value
		}
	}
	profiles, err := decodeSecretProviders(parsed.BackupKeys, "backup_keys")
	if err != nil {
		return document{}, err
	}
	if _, ok := profiles[doc.BackupKeyProfile]; !ok && doc.BackupKeyProfile != "" {
		return document{}, fmt.Errorf("%w: backup_key_profile must name a configured backup_keys profile", errConfig)
	}
	doc.BackupKeys = profiles
	if doc.Devices != nil {
		for name, row := range doc.Devices {
			if !aliasName.MatchString(name) || !validHost(row.Host) || strings.ContainsFunc(row.Username, unsafeCharacter) ||
				strings.ContainsFunc(row.Vendor, unsafeHintCharacter) || strings.ContainsFunc(row.Model, unsafeHintCharacter) ||
				(row.Type != "" && row.Types != nil) {
				return document{}, errConfig
			}
			if row.Type != "" {
				row.Types = []string{row.Type}
			}
			slices.Sort(row.Types)
			for i, kind := range row.Types {
				if !aliasName.MatchString(kind) || (i > 0 && row.Types[i-1] == kind) {
					return document{}, errConfig
				}
			}
			doc.Devices[name] = row
		}
	}
	return doc, nil
}

func decodeLegacyDocument(data []byte) (document, error) {
	doc, err := decodeConfigDocument(data)
	if err != nil || doc.Devices == nil {
		return document{}, errConfig
	}
	return doc, nil
}

func unsafeCharacter(r rune) bool {
	return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
}

func unsafeHintCharacter(r rune) bool {
	return r != ' ' && unsafeCharacter(r)
}

func validHost(host string) bool {
	if host == "" || strings.ContainsFunc(host, unsafeCharacter) {
		return false
	}
	if !strings.Contains(host, "://") {
		return !strings.ContainsAny(host, "/@?#")
	}
	endpoint, err := url.Parse(host)
	if err != nil || endpoint.Hostname() == "" || endpoint.RawQuery != "" || endpoint.Fragment != "" {
		return false
	}
	switch endpoint.Scheme {
	case "ssh":
		if endpoint.User != nil {
			_, hasPassword := endpoint.User.Password()
			return !hasPassword && endpoint.User.Username() != ""
		}
		return true
	case "http", "https":
		return endpoint.User == nil
	default:
		return false
	}
}

func encrypted(value string) bool {
	return strings.HasPrefix(value, "ENC[") && strings.HasSuffix(value, "]")
}

func (s *source) checkAuthentication() error {
	if mac := s.SOPS["mac"]; !encrypted(mac.Value) {
		return errors.New("the lancontrol inventory lacks a sops authentication code")
	}
	if option, found := s.SOPS["mac_only_encrypted"]; found {
		var enabled bool
		if option.Decode(&enabled) != nil || enabled {
			return errors.New("sops must authenticate the whole inventory, including hosts, usernames, and discovery hints")
		}
	}
	return nil
}
