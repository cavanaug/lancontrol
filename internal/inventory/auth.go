package inventory

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unicode"

	"go.yaml.in/yaml/v3"
)

type authProfile struct {
	Username       string   `yaml:"username"`
	AllowedHosts   []string `yaml:"allowed_hosts"`
	secretProvider `yaml:",inline"`
}

type secretProvider struct {
	Command []string  `yaml:"command"`
	SOPS    *sopsAuth `yaml:"sops"`
	Env     string    `yaml:"env"`
}

type sopsAuth struct {
	File string `yaml:"file"`
	Key  string `yaml:"key"`
}

func validateAuthProfile(name string, p authProfile) error {
	if !aliasName.MatchString(name) {
		return fmt.Errorf("%w: invalid auth profile name %q", errConfig, name)
	}
	if strings.ContainsFunc(p.Username, unsafeCharacter) {
		return fmt.Errorf("%w: invalid username in auth profile %q", errConfig, name)
	}
	if err := validateSecretProvider(p.secretProvider); err != nil {
		return fmt.Errorf("%w: auth profile %q: %v", errConfig, name, err)
	}
	for _, pattern := range p.AllowedHosts {
		if !validHostPattern(pattern) {
			return fmt.Errorf("%w: invalid allowed_hosts entry %q in auth profile %q", errConfig, pattern, name)
		}
	}
	return nil
}

func validateSecretProvider(p secretProvider) error {
	providers := 0
	if len(p.Command) > 0 {
		providers++
		for _, arg := range p.Command {
			if arg == "" || strings.ContainsFunc(arg, unicode.IsControl) {
				return errors.New("invalid command argument")
			}
		}
	}
	if p.SOPS != nil {
		providers++
		if strings.TrimSpace(p.SOPS.File) == "" || strings.TrimSpace(p.SOPS.Key) == "" ||
			strings.ContainsFunc(p.SOPS.File, unicode.IsControl) || strings.ContainsFunc(p.SOPS.Key, unsafeCharacter) {
			return errors.New("sops provider requires file and key")
		}
	}
	if p.Env != "" {
		providers++
		if strings.ContainsFunc(p.Env, unsafeCharacter) {
			return errors.New("invalid env var")
		}
	}
	if providers != 1 {
		return errors.New("must specify exactly one provider (command, sops, or env)")
	}
	return nil
}

func validHostPattern(pattern string) bool {
	if pattern == "" || strings.ContainsFunc(pattern, unsafeCharacter) {
		return false
	}
	if strings.HasPrefix(pattern, "*.") {
		rest := pattern[2:]
		return rest != "" && !strings.ContainsAny(rest, "*:/")
	}
	if strings.Contains(pattern, "/") {
		_, err := netip.ParsePrefix(pattern)
		return err == nil
	}
	if _, err := netip.ParseAddr(pattern); err == nil {
		return true
	}
	return !strings.ContainsAny(pattern, "*/:@?#")
}

func hostAllowed(targetHost string, allowed []string) bool {
	if len(allowed) == 0 {
		return true
	}
	hostname := extractHostname(targetHost)
	if hostname == "" {
		return false
	}
	addr, err := netip.ParseAddr(hostname)
	isIP := err == nil
	lower := strings.ToLower(hostname)
	for _, pattern := range allowed {
		if strings.HasPrefix(pattern, "*.") {
			suffix := strings.ToLower(pattern[1:]) // ".lan"
			if !isIP && strings.HasSuffix(lower, suffix) && len(lower) > len(suffix) {
				return true
			}
			continue
		}
		if strings.Contains(pattern, "/") {
			if pfx, err := netip.ParsePrefix(pattern); err == nil && isIP && pfx.Contains(addr) {
				return true
			}
			continue
		}
		if pAddr, err := netip.ParseAddr(pattern); err == nil {
			if isIP && pAddr == addr {
				return true
			}
			continue
		}
		if lower == strings.ToLower(pattern) {
			return true
		}
	}
	return false
}

func extractHostname(raw string) string {
	if strings.Contains(raw, "://") {
		if u, err := url.Parse(raw); err == nil {
			return u.Hostname()
		}
		return ""
	}
	if addr, err := netip.ParseAddr(strings.Trim(raw, "[]")); err == nil {
		return addr.String()
	}
	if u, err := url.Parse("http://" + raw); err == nil {
		return u.Hostname()
	}
	return ""
}

func resolveAuthPassword(ctx context.Context, configDir string, profileName string, p authProfile, targetHost string) (string, error) {
	if !hostAllowed(targetHost, p.AllowedHosts) {
		return "", fmt.Errorf("auth profile %q does not allow authenticating to host %q", profileName, extractHostname(targetHost))
	}
	return resolveSecret(ctx, configDir, profileName, p.secretProvider)
}

func resolveSecret(ctx context.Context, configDir, profileName string, p secretProvider) (string, error) {
	switch {
	case len(p.Command) > 0:
		cmd := exec.CommandContext(ctx, p.Command[0], p.Command[1:]...)
		cmd.Stdin = nil
		cmd.Stderr = io.Discard
		out, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("auth profile %q command failed", profileName)
		}
		defer clear(out)
		text := strings.TrimSuffix(string(out), "\n")
		text = strings.TrimSuffix(text, "\r")
		if text == "" {
			return "", fmt.Errorf("auth profile %q command returned an empty password", profileName)
		}
		return text, nil
	case p.Env != "":
		val := os.Getenv(p.Env)
		if val == "" {
			return "", fmt.Errorf("auth profile %q environment variable %s is not set", profileName, p.Env)
		}
		return val, nil
	case p.SOPS != nil:
		return resolveSOPSSecret(ctx, configDir, profileName, *p.SOPS)
	default:
		return "", fmt.Errorf("auth profile %q has no configured provider", profileName)
	}
}

func resolveSOPSSecret(ctx context.Context, configDir, profileName string, ref sopsAuth) (string, error) {
	path := expandPath(ref.File, configDir)
	file, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("could not open SOPS credentials file for auth profile %q", profileName)
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, maxConfigBytes+1))
	if err != nil || len(raw) > maxConfigBytes {
		return "", fmt.Errorf("could not read SOPS credentials file for auth profile %q", profileName)
	}
	var meta struct {
		SOPS map[string]yaml.Node `yaml:"sops"`
	}
	if err := yaml.Unmarshal(raw, &meta); err != nil || meta.SOPS == nil {
		return "", fmt.Errorf("credentials file for auth profile %q must be encrypted with sops", profileName)
	}
	check := &source{document: document{SOPS: meta.SOPS}}
	if err := check.checkAuthentication(); err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, "sops", "decrypt", "--input-type", "yaml", "--output-type", "yaml",
		"--filename-override", path)
	cmd.Stdin = bytes.NewReader(raw)
	cmd.Stderr = io.Discard
	plain, err := cmd.Output()
	if errors.Is(err, exec.ErrNotFound) {
		return "", errors.New("install sops to use SOPS auth profiles")
	}
	if err != nil {
		return "", fmt.Errorf("could not verify and decrypt SOPS credentials for auth profile %q", profileName)
	}
	defer clear(plain)
	var tree map[string]any
	if err := yaml.Unmarshal(plain, &tree); err != nil {
		return "", fmt.Errorf("invalid decrypted SOPS YAML for auth profile %q", profileName)
	}
	val, err := lookupDotKey(tree, ref.Key)
	if err != nil || val == "" || encrypted(val) {
		return "", fmt.Errorf("could not resolve key %q in SOPS file for auth profile %q", ref.Key, profileName)
	}
	return val, nil
}

func lookupDotKey(tree map[string]any, dotted string) (string, error) {
	parts := strings.Split(dotted, ".")
	var cur any = tree
	for _, part := range parts {
		m, ok := cur.(map[string]any)
		if !ok {
			return "", errors.New("missing key")
		}
		cur, ok = m[part]
		if !ok {
			return "", errors.New("missing key")
		}
	}
	s, ok := cur.(string)
	if !ok {
		return "", errors.New("key is not a string")
	}
	return s, nil
}

func expandPath(path, baseDir string) string {
	if strings.HasPrefix(path, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, path[2:])
		}
	}
	if !filepath.IsAbs(path) && baseDir != "" {
		return filepath.Join(baseDir, path)
	}
	return path
}
