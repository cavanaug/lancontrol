// Package inventory resolves shared CLI aliases and reads SOPS-protected credentials.
package inventory

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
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
	Type     string   `yaml:"type"` // Shorthand for a single type.
	Types    []string `yaml:"types"`
	Username string   `yaml:"username"`
	Password string   `yaml:"password"`
}

type document struct {
	Devices                 map[string]device    `yaml:"devices"`
	FirmwareBackupDirectory string               `yaml:"firmware_backup_directory"`
	SOPS                    map[string]yaml.Node `yaml:"sops"`
}

type source struct {
	document
	path string
	data []byte
}

// Target is an endpoint resolved from one inventory snapshot, or a direct
// target if the input did not name a configured alias.
type Target struct {
	Host, Username string
	Vendor, Model  string
	Types          []string
	alias          string
	config         *source
}

func Resolve(name string) (Target, error) {
	direct := Target{Host: name}
	alias := strings.ToLower(name)
	if !aliasName.MatchString(alias) {
		return direct, nil
	}
	config, err := load()
	if err != nil {
		return Target{}, err
	}
	row, found := config.Devices[alias]
	if !found {
		return direct, nil
	}
	return Target{
		Host: row.Host, Username: row.Username, Vendor: row.Vendor, Model: row.Model,
		Types: slices.Clone(row.Types), alias: alias, config: config,
	}, nil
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

// Password verifies the encrypted document from which the alias was resolved.
// It returns an empty password if the alias has no saved password. For a
// SOPS-managed inventory, verify that omission before falling back to another
// source of web credentials.
func (t Target) Password(ctx context.Context) (string, error) {
	if t.config == nil || t.config.SOPS == nil {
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
	decrypted, err := decode(data)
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

func load() (*source, error) {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if !filepath.IsAbs(dir) {
		home, err := os.UserHomeDir()
		if err != nil {
			return &source{}, nil
		}
		dir = filepath.Join(home, ".config")
	}
	path := filepath.Join(dir, "lancontrol", "config.yaml")
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return &source{}, nil
	}
	if err != nil {
		return nil, errors.New("could not open lancontrol config.yaml")
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxConfigBytes+1))
	if err != nil || len(data) > maxConfigBytes {
		return nil, errors.New("could not read lancontrol config.yaml or it exceeds 1 MiB")
	}
	doc, err := decode(data)
	if err != nil {
		return nil, err
	}
	for _, row := range doc.Devices {
		if row.Password != "" && (!encrypted(row.Password) || doc.SOPS == nil) {
			return nil, errors.New("password fields in lancontrol config.yaml must be encrypted with sops")
		}
	}
	return &source{document: doc, path: path, data: data}, nil
}

func decode(data []byte) (document, error) {
	var doc document
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&doc); err != nil || doc.Devices == nil {
		return document{}, errConfig
	}
	var extra yaml.Node
	if err := decoder.Decode(&extra); err != io.EOF {
		return document{}, errConfig
	}
	if path := doc.FirmwareBackupDirectory; path != "" &&
		(!filepath.IsAbs(path) || strings.ContainsFunc(path, unicode.IsControl)) {
		return document{}, errors.New("firmware_backup_directory in lancontrol config.yaml must be an absolute path without control characters")
	}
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
