package inventory

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
)

type hostStanza struct {
	patterns []string // raw patterns from `Host ...`
	concrete string   // primary alias for concrete stanzas; empty for wildcard-only stanzas
	uri      string
	scheme   string
	user     string
	auth     string
	vendor   string
	model    string
	wifi     *bool
}

type sshInventory struct {
	stanzas []hostStanza
	aliases []string // sorted unique primary aliases from concrete stanzas
}

func loadSSHInventory(path string, auth map[string]authProfile) (*sshInventory, error) {
	inv := &sshInventory{}
	seenFiles := map[string]bool{}
	if err := inv.parseFile(path, auth, seenFiles); err != nil {
		return nil, err
	}
	aliasSet := make(map[string]bool, len(inv.stanzas))
	for _, st := range inv.stanzas {
		if st.concrete != "" && !aliasSet[st.concrete] {
			aliasSet[st.concrete] = true
			inv.aliases = append(inv.aliases, st.concrete)
		}
	}
	slices.Sort(inv.aliases)
	return inv, nil
}

func (inv *sshInventory) parseFile(path string, auth map[string]authProfile, seen map[string]bool) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	if seen[abs] {
		return fmt.Errorf("%w: circular Include %q", errConfig, path)
	}
	seen[abs] = true
	defer delete(seen, abs)

	file, err := os.Open(abs)
	if err != nil {
		return err
	}
	raw, readErr := io.ReadAll(io.LimitReader(file, maxConfigBytes+1))
	file.Close()
	if readErr != nil || len(raw) > maxConfigBytes {
		return errors.New("could not read lancontrol inventory or it exceeds 1 MiB")
	}

	dir := filepath.Dir(abs)
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	var current *hostStanza
	lineNum := 0
	for scanner.Scan() {
		lineNum++
		line := strings.TrimSpace(stripComment(scanner.Text()))
		if line == "" {
			continue
		}
		key, val, ok := splitDirective(line)
		if !ok {
			return fmt.Errorf("%w: %s:%d: malformed directive", errConfig, filepath.Base(abs), lineNum)
		}
		switch strings.ToLower(key) {
		case "include":
			for _, pat := range strings.Fields(val) {
				full := expandPath(pat, dir)
				matches, err := filepath.Glob(full)
				if err != nil {
					return fmt.Errorf("%w: %s:%d: invalid Include pattern %q", errConfig, filepath.Base(abs), lineNum, pat)
				}
				slices.Sort(matches)
				for _, m := range matches {
					if err := inv.parseFile(m, auth, seen); err != nil {
						return err
					}
				}
			}
			continue
		case "host":
			patterns := strings.Fields(val)
			if len(patterns) == 0 {
				return fmt.Errorf("%w: %s:%d: Host requires at least one pattern", errConfig, filepath.Base(abs), lineNum)
			}
			st := hostStanza{patterns: patterns}
			// First positive non-wildcard token that is a valid alias becomes
			// the primary device alias shown by `switchctl devices` and completion.
			if first := patterns[0]; !isWildcardOrNegated(first) && aliasName.MatchString(strings.ToLower(first)) &&
				!isIPOrFQDN(first) {
				st.concrete = strings.ToLower(first)
			}
			for _, pat := range patterns {
				if !validHostPatternToken(pat) {
					return fmt.Errorf("%w: %s:%d: invalid Host pattern %q", errConfig, filepath.Base(abs), lineNum, pat)
				}
			}
			inv.stanzas = append(inv.stanzas, st)
			current = &inv.stanzas[len(inv.stanzas)-1]
			continue
		}
		if current == nil {
			return fmt.Errorf("%w: %s:%d: directive %q must appear inside a Host block", errConfig, filepath.Base(abs), lineNum, key)
		}
		switch strings.ToLower(key) {
		case "uri":
			if !validURIValue(val) {
				return fmt.Errorf("%w: %s:%d: invalid Uri %q", errConfig, filepath.Base(abs), lineNum, val)
			}
			if current.uri == "" {
				current.uri = val
			}
		case "scheme":
			s := strings.ToLower(val)
			if s != "http" && s != "https" && s != "ssh" {
				return fmt.Errorf("%w: %s:%d: Scheme must be http, https, or ssh", errConfig, filepath.Base(abs), lineNum)
			}
			if current.scheme == "" {
				current.scheme = s
			}
		case "user":
			if val == "" || strings.ContainsFunc(val, unsafeCharacter) {
				return fmt.Errorf("%w: %s:%d: invalid User", errConfig, filepath.Base(abs), lineNum)
			}
			if current.user == "" {
				current.user = val
			}
		case "auth":
			low := strings.ToLower(val)
			if low == "none" {
				if current.auth == "" {
					current.auth = "none"
				}
				continue
			}
			if !aliasName.MatchString(val) {
				return fmt.Errorf("%w: %s:%d: invalid Auth profile %q", errConfig, filepath.Base(abs), lineNum, val)
			}
			if auth != nil {
				if _, ok := auth[val]; !ok {
					return fmt.Errorf("%w: %s:%d: unknown Auth profile %q", errConfig, filepath.Base(abs), lineNum, val)
				}
			}
			if current.auth == "" {
				current.auth = val
			}
		case "vendor":
			if strings.ContainsFunc(val, unsafeHintCharacter) {
				return fmt.Errorf("%w: %s:%d: invalid Vendor", errConfig, filepath.Base(abs), lineNum)
			}
			if current.vendor == "" {
				current.vendor = val
			}
		case "model":
			if strings.ContainsFunc(val, unsafeHintCharacter) {
				return fmt.Errorf("%w: %s:%d: invalid Model", errConfig, filepath.Base(abs), lineNum)
			}
			if current.model == "" {
				current.model = val
			}
		case "wifi":
			b, ok := parseYesNo(val)
			if !ok {
				return fmt.Errorf("%w: %s:%d: WiFi must be yes or no", errConfig, filepath.Base(abs), lineNum)
			}
			if current.wifi == nil {
				current.wifi = &b
			}
		case "password":
			return fmt.Errorf("%s:%d: inventory must not contain passwords; reference an Auth profile from config.yaml instead", filepath.Base(abs), lineNum)
		default:
			return fmt.Errorf("%w: %s:%d: unknown directive %q", errConfig, filepath.Base(abs), lineNum, key)
		}
	}
	return scanner.Err()
}

func (inv *sshInventory) resolve(s *source, input string) (Target, bool) {
	trimmed := strings.TrimSpace(input)
	if trimmed == "" {
		return Target{}, false
	}

	explicitURL := ""
	matchKey := trimmed
	if strings.Contains(trimmed, "://") {
		u, err := url.Parse(trimmed)
		if err != nil || u.Hostname() == "" {
			return Target{}, false
		}
		explicitURL = trimmed
		matchKey = u.Hostname()
	}

	// Pass 1: apply all Host blocks matching the caller's target (first-match-wins).
	var eff resolvedHostOptions
	matched := inv.applyMatching(&eff, matchKey)

	// Pass 2: if Pass 1 resolved a Uri whose hostname differs from matchKey
	// (for example, alias `bench` -> `Uri http://192.0.2.7`), also apply
	// wildcard defaults matching that resolved hostname (first-match-wins),
	// while respecting any `!pattern` negation that excluded matchKey or alias.
	if eff.uri != "" {
		resolvedHost := extractHostname(expandURITokens(eff.uri, matchKey))
		if resolvedHost != "" && !strings.EqualFold(resolvedHost, matchKey) {
			if inv.applyMatching(&eff, resolvedHost, matchKey, eff.concrete) {
				matched = true
			}
		}
	}

	// Pass 3: if nothing matched yet, check if matchKey equals the hostname of
	// any concrete stanza's Uri (automatic reverse lookup without needing to
	// repeat the IP/hostname on the Host line).
	if !matched {
		for _, st := range inv.stanzas {
			if st.uri != "" && strings.EqualFold(extractHostname(st.uri), matchKey) {
				eff.merge(st)
				matched = true
				inv.applyMatching(&eff, matchKey)
				break
			}
		}
	}
	if !matched {
		return Target{}, false
	}

	dialHost := trimmed
	if explicitURL != "" {
		dialHost = explicitURL
	} else if eff.uri != "" {
		expanded := expandURITokens(eff.uri, matchKey)
		// If the user explicitly typed an IP or FQDN that differs from the
		// stanza's Uri hostname (e.g. `Host bench switch.example 192.0.2.7`
		// with `Uri http://switch.example` and caller typed `192.0.2.7`),
		// dial that IP/FQDN directly while inheriting Uri's scheme/port/user.
		if !strings.EqualFold(matchKey, eff.concrete) && isDialableAddressOrFQDN(matchKey) &&
			!strings.Contains(eff.uri, "%h") {
			dialHost = rewriteHost(expanded, matchKey)
		} else {
			dialHost = expanded
		}
	} else if eff.scheme != "" {
		dialHost = applyScheme(eff.scheme, matchKey)
	}

	authName := eff.auth
	if authName == "none" {
		authName = ""
	}
	username := eff.user
	if username == "" && authName != "" {
		if prof, ok := s.Auth[authName]; ok {
			username = prof.Username
		}
	}
	var types []string
	wifi := eff.wifi != nil && *eff.wifi
	if wifi {
		types = []string{"switch", "wifi"}
	}
	alias := eff.concrete
	if alias == "" {
		alias = strings.ToLower(matchKey)
	}
	return Target{
		Host: dialHost, Username: username, Vendor: eff.vendor, Model: eff.model,
		Types: types, WiFi: wifi, alias: alias, authName: authName, config: s,
	}, true
}

type resolvedHostOptions struct {
	concrete string
	uri      string
	scheme   string
	user     string
	auth     string
	vendor   string
	model    string
	wifi     *bool
}

func (o *resolvedHostOptions) merge(st hostStanza) {
	if o.concrete == "" && st.concrete != "" {
		o.concrete = st.concrete
	}
	if o.uri == "" && st.uri != "" {
		o.uri = st.uri
	}
	if o.scheme == "" && st.scheme != "" {
		o.scheme = st.scheme
	}
	if o.user == "" && st.user != "" {
		o.user = st.user
	}
	if o.auth == "" && st.auth != "" {
		o.auth = st.auth
	}
	if o.vendor == "" && st.vendor != "" {
		o.vendor = st.vendor
	}
	if o.model == "" && st.model != "" {
		o.model = st.model
	}
	if o.wifi == nil && st.wifi != nil {
		b := *st.wifi
		o.wifi = &b
	}
}

func (inv *sshInventory) applyMatching(eff *resolvedHostOptions, candidate string, negatedBy ...string) bool {
	matchedAny := false
	for _, st := range inv.stanzas {
		excluded := false
		for _, prev := range negatedBy {
			if prev != "" && stanzaNegates(st.patterns, prev) {
				excluded = true
				break
			}
		}
		if excluded {
			continue
		}
		if matchHostPatterns(st.patterns, candidate) {
			eff.merge(st)
			matchedAny = true
		}
	}
	return matchedAny
}

func stanzaNegates(patterns []string, target string) bool {
	low := strings.ToLower(target)
	for _, raw := range patterns {
		if strings.HasPrefix(raw, "!") && wildcardMatch(strings.ToLower(raw[1:]), low) {
			return true
		}
	}
	return false
}

// matchHostPatterns follows ssh_config(5): a target matches if at least one
// positive pattern matches AND no negated (`!pattern`) pattern matches.
func matchHostPatterns(patterns []string, target string) bool {
	low := strings.ToLower(target)
	positive := false
	for _, raw := range patterns {
		if strings.HasPrefix(raw, "!") {
			if wildcardMatch(strings.ToLower(raw[1:]), low) {
				return false
			}
			continue
		}
		if wildcardMatch(strings.ToLower(raw), low) {
			positive = true
		}
	}
	return positive
}

// wildcardMatch matches `*` (zero or more chars) and `?` (single char).
func wildcardMatch(pattern, s string) bool {
	pi, si := 0, 0
	starIdx, matchIdx := -1, 0
	for si < len(s) {
		if pi < len(pattern) && (pattern[pi] == '?' || pattern[pi] == s[si]) {
			pi++
			si++
		} else if pi < len(pattern) && pattern[pi] == '*' {
			starIdx = pi
			matchIdx = si
			pi++
		} else if starIdx != -1 {
			pi = starIdx + 1
			matchIdx++
			si = matchIdx
		} else {
			return false
		}
	}
	for pi < len(pattern) && pattern[pi] == '*' {
		pi++
	}
	return pi == len(pattern)
}

func stripComment(line string) string {
	inQuote := false
	for i := range len(line) {
		switch line[i] {
		case '"':
			inQuote = !inQuote
		case '#':
			if !inQuote {
				return line[:i]
			}
		}
	}
	return line
}

func splitDirective(line string) (string, string, bool) {
	i := 0
	for i < len(line) && !unicode.IsSpace(rune(line[i])) && line[i] != '=' {
		i++
	}
	if i == 0 {
		return "", "", false
	}
	key := line[:i]
	rest := strings.TrimSpace(line[i:])
	if strings.HasPrefix(rest, "=") {
		rest = strings.TrimSpace(rest[1:])
	}
	if rest == "" {
		return "", "", false
	}
	if len(rest) >= 2 && rest[0] == '"' && rest[len(rest)-1] == '"' {
		rest = rest[1 : len(rest)-1]
	}
	return key, rest, true
}

func isWildcardOrNegated(tok string) bool {
	return strings.HasPrefix(tok, "!") || strings.ContainsAny(tok, "*?")
}

func isIPOrFQDN(tok string) bool {
	if _, err := netip.ParseAddr(strings.Trim(tok, "[]")); err == nil {
		return true
	}
	return strings.Contains(tok, ".")
}

func validHostPatternToken(tok string) bool {
	raw := strings.TrimPrefix(tok, "!")
	return raw != "" && !strings.ContainsFunc(raw, unsafeCharacter) && !strings.ContainsAny(raw, "/@?#")
}

func validURIValue(val string) bool {
	if val == "" || strings.ContainsFunc(val, unsafeCharacter) {
		return false
	}
	return validHost(strings.ReplaceAll(val, "%h", "example.test"))
}

func expandURITokens(uri, host string) string {
	return strings.ReplaceAll(uri, "%h", host)
}

func applyScheme(scheme, host string) string {
	if strings.Contains(host, "://") {
		return host
	}
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		if _, err := netip.ParseAddr(host); err == nil {
			return scheme + "://[" + host + "]"
		}
	}
	return scheme + "://" + host
}

func parseYesNo(v string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "yes", "true", "on", "1":
		return true, true
	case "no", "false", "off", "0":
		return false, true
	default:
		return false, false
	}
}
