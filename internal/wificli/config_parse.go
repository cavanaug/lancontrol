package wificli

import (
	"bufio"
	"bytes"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/cavanaug/lancontrol/internal/wireless"
)

type wirelessBackup struct {
	Radios []wireless.RunningRadioConfig
	WLANs  []backupWLAN
}

type backupWLAN struct {
	wireless.RunningWLANConfig
	Bands []wireless.Band
}

type backupCredential struct {
	id, kind, value string
	vlan            *int
}

type backupStanza struct {
	radio      *wireless.RunningRadioConfig
	wlan       *backupWLAN
	fields     map[string]bool
	security   map[string]bool
	secrets    []backupCredential
	kind       string
	phy, width string
	ppskIndent int
}

func parseWirelessBackup(body []byte, cipher *configCipher) (wirelessBackup, error) {
	var config wirelessBackup
	bad := func(line int) error { return invalid(fmt.Sprintf("invalid wireless backup at line %d", line)) }
	if len(body) > maxRequest || !utf8.Valid(body) {
		return config, bad(1)
	}
	scanner := bufio.NewScanner(bytes.NewReader(body))
	if !scanner.Scan() || scanner.Text() != wifiBackupHeader {
		return config, invalid("expected a v3 lanctl backup created by copy running-config")
	}
	var stanza backupStanza
	bands, wlanIDs, ssids := map[wireless.Band]bool{}, map[int]bool{}, map[string]bool{}
	encoding := ""
	finish := func() error {
		if stanza.radio != nil {
			if stanza.phy != "" || stanza.width != "" {
				mode := joinRadioChannelMode(stanza.phy, stanza.width)
				if mode == "" || stanza.radio.ChannelMode != "" {
					return invalid("backup radio has incomplete or conflicting PHY mode and width commands")
				}
				stanza.radio.ChannelMode = mode
			}
			config.Radios = append(config.Radios, *stanza.radio)
		}
		if stanza.wlan != nil {
			if err := stanza.finishWLAN(cipher); err != nil {
				return err
			}
			config.WLANs = append(config.WLANs, *stanza.wlan)
		}
		stanza = backupStanza{}
		return nil
	}
	line := 1
	for scanner.Scan() {
		line++
		raw := scanner.Text()
		text := strings.TrimLeft(raw, " \t")
		indent := len(raw) - len(text)
		trimmed := strings.TrimRight(text, " \t")
		if trimmed == "!" && indent == 0 {
			if err := finish(); err != nil {
				return wirelessBackup{}, err
			}
			continue
		}
		if trimmed == "" || strings.HasPrefix(trimmed, "!") {
			continue
		}
		words, quotes, ok := splitBackupLine(trimmed)
		if !ok {
			return wirelessBackup{}, bad(line)
		}
		if indent != 0 {
			if !stanza.setting(words, quotes, indent) {
				return wirelessBackup{}, bad(line)
			}
			continue
		}
		if err := finish(); err != nil {
			return wirelessBackup{}, err
		}
		stanza.fields = make(map[string]bool)
		switch words[0] {
		case "radio":
			if len(words) != 2 || len(quotes) != 0 {
				return wirelessBackup{}, bad(line)
			}
			band := parseBackupBand(words[1])
			if band == "" || bands[band] {
				return wirelessBackup{}, bad(line)
			}
			bands[band] = true
			stanza.radio = &wireless.RunningRadioConfig{Band: band}
		case "wlan":
			stanza.kind = "0"
			switch {
			case len(words) == 2 && slices.Equal(quotes, []int{1}):
			case len(words) == 4 && slices.Equal(quotes, []int{1, 3}) && words[1] == words[3]:
				id := positiveBackupInt(words[2])
				if id < 1 || id > wlanIDLimit || wlanIDs[id] {
					return wirelessBackup{}, bad(line)
				}
				wlanIDs[id], stanza.kind = true, "7"
			default:
				return wirelessBackup{}, bad(line)
			}
			if !wireless.ValidSSID(words[1]) || ssids[words[1]] || encoding != "" && encoding != stanza.kind {
				return wirelessBackup{}, bad(line)
			}
			ssids[words[1]], encoding = true, stanza.kind
			stanza.wlan = &backupWLAN{RunningWLANConfig: wireless.RunningWLANConfig{SSID: words[1]}}
			stanza.security = make(map[string]bool)
		default:
			return wirelessBackup{}, bad(line)
		}
	}
	if scanner.Err() != nil {
		return wirelessBackup{}, bad(line + 1)
	}
	if err := finish(); err != nil {
		return wirelessBackup{}, err
	}
	if len(config.Radios) == 0 {
		return wirelessBackup{}, invalid("backup does not contain radio configuration")
	}
	for _, w := range config.WLANs {
		for _, band := range w.Bands {
			if !bands[band] {
				return wirelessBackup{}, invalid("backup WLAN references a band without a radio stanza")
			}
		}
	}
	return config, nil
}

func (s *backupStanza) setting(words []string, quotes []int, indent int) bool {
	name := words[0]
	if s.wlan != nil {
		if s.ppskIndent != 0 {
			if indent > s.ppskIndent {
				return s.ppskCredential(words, quotes)
			}
			s.ppskIndent = 0
		}
		switch name {
		case "security", "no":
			return s.securitySetting(words, quotes, indent)
		case "radio":
			if len(words) != 4 || len(quotes) != 0 || words[1] != "policy" || words[2] != "dot11" {
				return false
			}
			band := parseBackupBand(words[3])
			if band == "" || slices.Contains(s.wlan.Bands, band) {
				return false
			}
			s.wlan.Bands = append(s.wlan.Bands, band)
			return true
		case "network":
			if len(words) != 2 || !slices.Equal(quotes, []int{1}) || !validBackupID(words[1]) || slices.Contains(s.wlan.Networks, words[1]) {
				return false
			}
			s.wlan.Networks = append(s.wlan.Networks, words[1])
			return true
		case "vlan":
			if len(words) != 2 || len(quotes) != 0 || s.wlan.VLAN != nil || s.wlan.DefaultVLAN {
				return false
			}
			if words[1] == "default" {
				s.wlan.DefaultVLAN = true
				return true
			}
			s.wlan.VLAN = backupVLAN(words[1])
			return s.wlan.VLAN != nil
		default:
			return false
		}
	}
	r := s.radio
	if r == nil {
		return false
	}
	if name == "channel-mode" && len(words) == 2 {
		phy, _ := splitRadioChannelMode(words[1])
		if s.fields[name] || phy != "" || words[1] == "" || len(quotes) != 0 && !slices.Equal(quotes, []int{1}) {
			return false
		}
		s.fields[name], r.ChannelMode = true, words[1]
		return true
	}
	if len(quotes) != 0 {
		return false
	}
	if name == "channel" && len(words) == 3 && words[1] == "width" {
		if s.width != "" {
			return false
		}
		s.width = words[2]
		return true
	}
	if s.fields[name] {
		return false
	}
	s.fields[name] = true
	if name == "shutdown" && len(words) == 1 {
		r.Disabled = true
		return true
	}
	if len(words) != 2 {
		return false
	}
	value := words[1]
	switch name {
	case "channel":
		if n := positiveBackupInt(value); value != "auto" && (n < 1 || n > 233) {
			return false
		}
		r.Channel = value
	case "phy-mode":
		s.phy = value
	case "country":
		if value != "00" && !wireless.ValidCountry(value) {
			return false
		}
		r.Country = value
	case "tx-power":
		n, err := strconv.Atoi(value)
		if err != nil || strconv.Itoa(n) != value {
			return false
		}
		r.TxPowerDBm = &n
	default:
		return false
	}
	return true
}

func (s *backupStanza) securitySetting(words []string, quotes []int, indent int) bool {
	joined := strings.Join(words, " ")
	if len(quotes) == 0 {
		switch joined {
		case noDot1x, enableWPA2, disableWPA2, enableWPA3, enablePSK, enableSAE:
			if s.security[joined] {
				return false
			}
			s.security[joined] = true
			return true
		case ppskSubmode(wireless.WPA2):
			if s.wlan.PPSK || len(s.secrets) != 0 {
				return false
			}
			s.wlan.PPSK, s.ppskIndent = true, indent
			return true
		}
	}
	if len(words) != 7 || strings.Join(words[:4], " ") != sharedKey || s.wlan.PPSK || len(s.secrets) != 0 {
		return false
	}
	return s.credential(backupCredential{id: "shared"}, words, quotes)
}

func (s *backupStanza) ppskCredential(words []string, quotes []int) bool {
	if len(words) != 6 && len(words) != 8 || words[0] != "key" {
		return false
	}
	label := words[1]
	if label != strconv.Itoa(len(s.secrets)+1) {
		return false
	}
	c := backupCredential{id: label}
	if len(words) == 8 {
		c.vlan = backupVLAN(words[3])
		if words[2] != "vlan" || c.vlan == nil {
			return false
		}
	}
	if words[len(words)-4] != "set-key" {
		return false
	}
	return s.credential(c, words, quotes)
}

func (s *backupStanza) credential(c backupCredential, words []string, quotes []int) bool {
	last := len(words) - 1
	if words[last-2] != "ascii" || words[last-1] != s.kind ||
		s.kind == "0" && !slices.Equal(quotes, []int{last}) || s.kind == "7" && len(quotes) != 0 {
		return false
	}
	c.kind, c.value = words[last-1], words[last]
	s.secrets = append(s.secrets, c)
	return true
}

func (s *backupStanza) finishWLAN(cipher *configCipher) error {
	w := s.wlan
	if len(w.Bands) == 0 {
		return invalid("backup WLAN requires a supported band")
	}
	for _, mode := range []wireless.Security{wireless.WPA2, wireless.WPA3, wireless.Transition} {
		lines := personalSecurityLines(mode)
		if len(s.security) == len(lines) && !slices.ContainsFunc(lines, func(line string) bool { return !s.security[line] }) {
			w.Security = mode
			break
		}
	}
	if w.Security == "" && len(s.security) != 0 {
		return invalid("backup WLAN has incomplete or conflicting security commands")
	}
	for _, entry := range s.secrets {
		key := entry.value
		if entry.kind == "7" {
			if cipher == nil {
				return invalid("backup contains ascii 7 credentials; set backup_key or select a key with --key-profile")
			}
			var err error
			key, err = cipher.open(w.SSID, entry.id, entry.value)
			if err != nil {
				return err
			}
		}
		w.Credentials = append(w.Credentials, wireless.RunningCredential{ID: entry.id, Passphrase: key, VLAN: entry.vlan})
	}
	if !validBackupWLAN(w.RunningWLANConfig, w.Bands) {
		return invalid("backup WLAN is missing required credentials or has an invalid credential policy")
	}
	return nil
}

func validBackupWLAN(w wireless.RunningWLANConfig, bands []wireless.Band) bool {
	if w.VLAN != nil && (*w.VLAN < 1 || *w.VLAN > 4094) || slices.ContainsFunc(w.Networks, func(v string) bool { return !validBackupID(v) }) {
		return false
	}
	if w.DefaultVLAN {
		return w.VLAN == nil && len(w.Networks) == 0 && w.Security == wireless.WPA2 && !w.PPSK && len(w.Credentials) == 1 &&
			w.Credentials[0].VLAN == nil && validConfigPassphrase(w.Credentials[0].Passphrase) && wireless.ValidSSID(w.SSID) &&
			len(bands) > 0 && !slices.ContainsFunc(bands, func(b wireless.Band) bool { return b != wireless.Band2GHz && b != wireless.Band5GHz })
	}
	if len(w.Credentials) == 0 {
		return !w.PPSK && w.Security == ""
	}
	if w.PPSK != (len(w.Credentials) > 1) {
		return false
	}
	desired := backupDesiredWLAN(w, bands)
	return (wireless.Mutation{Version: 1, Operation: wireless.CreateWLAN, WLAN: &desired}).Validate() == nil
}

func splitBackupLine(line string) (words []string, quoted []int, ok bool) {
	for line != "" {
		if line[0] == '"' {
			token, err := strconv.QuotedPrefix(line)
			if err != nil {
				return nil, nil, false
			}
			value, err := strconv.Unquote(token)
			if err != nil {
				return nil, nil, false
			}
			words, quoted = append(words, value), append(quoted, len(words))
			line = line[len(token):]
		} else {
			end := strings.IndexAny(line, " \t")
			if end < 0 {
				end = len(line)
			}
			token := line[:end]
			if !validBackupAtom(token) {
				return nil, nil, false
			}
			words, line = append(words, token), line[end:]
		}
		if line != "" && line[0] != ' ' && line[0] != '\t' {
			return nil, nil, false
		}
		line = strings.TrimLeft(line, " \t")
	}
	return words, quoted, len(words) > 0
}

func validBackupAtom(token string) bool {
	return token != "" && !strings.ContainsAny(token, "\"'") && !strings.ContainsFunc(token, func(r rune) bool {
		return unicode.IsControl(r) || unicode.IsSpace(r)
	})
}

func positiveBackupInt(value string) int {
	n, err := strconv.Atoi(value)
	if err != nil || n <= 0 || strconv.Itoa(n) != value {
		return 0
	}
	return n
}

func backupVLAN(value string) *int {
	vlan := positiveBackupInt(value)
	if vlan < 1 || vlan > 4094 {
		return nil
	}
	return &vlan
}

func validBackupID(value string) bool {
	return value != "" && len(value) <= 255 && utf8.ValidString(value) && !strings.ContainsFunc(value, unicode.IsControl)
}

func parseBackupBand(value string) wireless.Band {
	for _, band := range []wireless.Band{wireless.Band2GHz, wireless.Band5GHz, wireless.Band6GHz} {
		if value == wifiBandName(band) {
			return band
		}
	}
	return ""
}
