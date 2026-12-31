package wificli

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/inventory"
	"github.com/cavanaug/lancontrol/internal/lanconfig"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

// RunningConfigDomain binds the already-connected AP. Its base display is
// sanitized; keyProfile is used for export and restore.
func (s *LanConsole) RunningConfigDomain(keyProfile string) lanconfig.Domain {
	domain := lanconfig.Domain{Kind: lanconfig.Wireless}
	if s == nil {
		return domain
	}
	c := &s.state
	reader, ok := c.runningConfigReader()
	if !ok {
		return domain
	}
	domain.Show = func(ctx context.Context) (string, error) {
		config, err := reader.RunningConfig(ctx)
		if err != nil {
			return "", wirelessConfigDriverError(err, true, "could not read wireless configuration")
		}
		body, err := renderRunningConfigSection(config, nil, true, false, false)
		if body == "" && err == nil {
			body = "! No qualified wireless settings were reported.\n"
		}
		return body, err
	}
	if readBackup, ok := c.runningConfigBackupReader(); ok {
		domain.Export = func(ctx context.Context) (string, bool, error) {
			cipher, err := resolveConfigCipher(ctx, keyProfile)
			if err != nil {
				return "", false, err
			}
			defer cipher.close()
			config, err := readBackup(ctx)
			if err != nil {
				return "", false, wirelessConfigDriverError(err, true, "could not read wireless backup configuration")
			}
			body, err := renderRunningConfigSection(config, cipher, false, true, false)
			return body, cipher == nil, err
		}
	}
	if c.supportsConfigRestore() {
		domain.Preview = func(ctx context.Context, contents string) (lanconfig.Plan, error) {
			cipher, err := resolveConfigCipher(ctx, keyProfile)
			if err != nil {
				return lanconfig.Plan{}, err
			}
			defer cipher.close()
			// The existing wireless parser owns the WLAN and radio grammar.
			// Reinsert its fixed header only after the outer version is checked.
			body := []byte(wifiBackupHeader + "\n" + contents)
			defer clear(body)
			return c.previewWirelessConfig(ctx, body, cipher, true)
		}
	}
	return domain
}

func (s *console) runningConfigReader() (wireless.RunningConfigReader, bool) {
	if s.mode.restriction != "" {
		return nil, false
	}
	reader, ok := s.backend.(wireless.RunningConfigReader)
	return reader, ok && reader.SupportsRunningConfig()
}

// RunningConfigDisplayDomain retains the same credential display policy as
// the standalone console, without emitting a second document header.
func (s *LanConsole) RunningConfigDisplayDomain(args []string) lanconfig.Domain {
	return s.runningConfigDisplayDomain(args, nil)
}

// SupportsRunningWLANConfigSecrets reports a natively scoped read, not whole-AP key access.
func (s *LanConsole) SupportsRunningWLANConfigSecrets() bool {
	if _, ok := s.state.runningConfigReader(); !ok {
		return false
	}
	reader, ok := s.state.backend.(wireless.RunningWLANConfigSecretsReader)
	return ok && reader.SupportsRunningWLANConfigSecrets()
}

// RunningWLANConfigDisplayDomain restricts display to the named SSID, or to
// all WLAN stanzas when ssid is empty. Named credentials require a protected,
// natively scoped read; they never fall back to reading the whole device.
func (s *LanConsole) RunningWLANConfigDisplayDomain(args []string, ssid string) lanconfig.Domain {
	domain := s.runningConfigDisplayDomain(args, &ssid)
	return lanconfig.Domain{Kind: domain.Kind, Show: domain.Show}
}

func (s *LanConsole) runningConfigDisplayDomain(args []string, ssid *string) lanconfig.Domain {
	domain := s.RunningConfigDomain("")
	if domain.Show != nil && (ssid != nil || !slices.Equal(args, []string{"sanitized"})) {
		domain.Show = func(ctx context.Context) (string, error) {
			return s.state.runningConfigDisplay(ctx, args, false, ssid)
		}
	}
	return domain
}

func (s *console) showRunningConfig(ctx context.Context, args []string) error {
	text, err := s.runningConfigDisplay(ctx, args, true, nil)
	if err != nil {
		return err
	}
	_, err = io.WriteString(s.out, text)
	return err
}

func (s *console) runningConfigDisplay(ctx context.Context, args []string, heading bool, ssid *string) (string, error) {
	reader, ok := s.runningConfigReader()
	if !ok {
		return "", wireless.Unsupported("running configuration is not available on this access point")
	}
	scoped := ssid != nil && *ssid != ""
	scopedReader, hasScopedReader := s.backend.(wireless.RunningWLANConfigSecretsReader)
	_, hasSecrets := s.backend.(wireless.RunningConfigSecretsReader)
	hasSecrets = hasSecrets || scoped && hasScopedReader
	if !hasSecrets && len(args) > 0 && !slices.Equal(args, []string{"sanitized"}) {
		return "", wireless.Unsupported("running WLAN credentials are not available on this access point; use show running-config sanitized")
	}
	sanitized := !hasSecrets || slices.Equal(args, []string{"sanitized"})
	plaintext := slices.Equal(args, []string{"plaintext"})
	if scoped {
		if !wireless.ValidSSID(*ssid) {
			return "", invalid("expected an exact WLAN SSID")
		}
		if plaintext {
			return "", invalid("a named WLAN credential display requires protection; use --key-profile ALIAS or sanitized")
		}
		if !sanitized && (!hasScopedReader || !scopedReader.SupportsRunningWLANConfigSecrets()) {
			return "", wireless.Unsupported("this access point cannot read credentials for one WLAN; use show running-config wlan SSID sanitized")
		}
	}
	profile := ""
	if len(args) == 2 && args[0] == "--key-profile" {
		profile = args[1]
		if strings.TrimSpace(profile) == "" || strings.HasPrefix(profile, "-") {
			return "", invalid("--key-profile requires a key alias")
		}
	}
	var cipher *configCipher
	var err error
	if !sanitized && !plaintext {
		cipher, err = resolveConfigCipher(ctx, profile)
		if err != nil {
			return "", err
		}
		defer cipher.close()
	}
	if scoped && !sanitized && cipher == nil {
		return "", invalid("a named WLAN credential display requires a backup key; use --key-profile ALIAS or sanitized")
	}
	if !sanitized && cipher == nil && !s.interactive {
		return "", invalid("plaintext running configuration requires an interactive terminal; use show running-config sanitized or copy running-config")
	}
	if plaintext && !s.confirmPlaintext(ctx) {
		return "", invalid("plaintext configuration display canceled")
	}
	var config wireless.RunningConfig
	if sanitized {
		config, err = reader.RunningConfig(ctx)
	} else if scoped {
		config, err = scopedReader.RunningWLANConfigWithSecrets(ctx, *ssid)
	} else {
		config, err = s.runningConfigWithSecrets(ctx)
	}
	if err != nil {
		return "", err
	}
	if ssid != nil {
		if scoped {
			var selected []wireless.RunningWLANConfig
			for _, wlan := range config.WLANs {
				if wlan.SSID == *ssid {
					selected = append(selected, wlan)
				} else if !sanitized {
					return "", wireless.OperationFailed("invalid scoped WLAN credential response")
				}
			}
			if len(selected) == 0 {
				return "", invalid("no running WLAN matches the requested SSID")
			}
			config.WLANs = selected
		}
		if len(config.WLANs) == 0 {
			return "! No running WLANs were reported.\n", nil
		}
		return renderRunningConfigView(config, cipher, sanitized, false, heading, false)
	}
	return renderRunningConfigSection(config, cipher, sanitized, false, heading)
}

func resolveConfigCipher(ctx context.Context, profile string) (*configCipher, error) {
	key, err := inventory.BackupKey(ctx, profile)
	if err != nil {
		return nil, wireless.OperationFailed(err.Error())
	}
	if key == "" {
		return nil, nil
	}
	path, err := inventory.WLANRegistryPath()
	if err != nil {
		return nil, wireless.OperationFailed(err.Error())
	}
	cipher, err := newConfigCipher(key)
	if err != nil {
		return nil, err
	}
	cipher.registryPath = path
	return cipher, nil
}

func (s *console) runningConfigWithSecrets(ctx context.Context) (wireless.RunningConfig, error) {
	reader, ok := s.backend.(wireless.RunningConfigSecretsReader)
	if !ok {
		return wireless.RunningConfig{}, wireless.Unsupported("running WLAN credentials are not available on this access point")
	}
	return reader.RunningConfigWithSecrets(ctx)
}

func (s *console) runningConfigBackupReader() (func(context.Context) (wireless.RunningConfig, error), bool) {
	if reader, ok := s.backend.(wireless.RunningConfigBackupReader); ok {
		return reader.RunningConfigForBackup, true
	}
	reader, ok := s.backend.(wireless.RunningConfigSecretsReader)
	if !ok {
		return nil, false
	}
	return reader.RunningConfigWithSecrets, true
}

const wifiBackupHeader = "! lancontrol wireless backup v3"

const (
	noDot1x     = "no security wpa akm dot1x"
	enableWPA2  = "security wpa wpa2"
	disableWPA2 = "no security wpa wpa2"
	enableWPA3  = "security wpa wpa3"
	enablePSK   = "security wpa akm psk"
	enableSAE   = "security wpa akm sae"
	sharedKey   = "security wpa psk set-key"
)

func wifiBandName(band wireless.Band) string {
	switch band {
	case wireless.Band2GHz:
		return "24ghz"
	case wireless.Band5GHz, wireless.Band6GHz:
		return string(band)
	default:
		return ""
	}
}

func personalSecurityLines(mode wireless.Security) []string {
	switch mode {
	case wireless.WPA2:
		return []string{noDot1x, enableWPA2, enablePSK}
	case wireless.WPA3:
		return []string{noDot1x, disableWPA2, enableWPA3, enableSAE}
	case wireless.Transition:
		return []string{noDot1x, enableWPA2, enableWPA3, enablePSK, enableSAE}
	default:
		return nil
	}
}

func ppskSubmode(mode wireless.Security) string {
	switch mode {
	case wireless.WPA2:
		return "security wpa wpa2 ppsk"
	case wireless.WPA3:
		return "security wpa wpa3 ppsk"
	case wireless.Transition:
		return "security wpa wpa2-wpa3 ppsk"
	default:
		return ""
	}
}

func renderRunningConfig(config wireless.RunningConfig, cipher *configCipher, sanitized, backup bool) (string, error) {
	return renderRunningConfigSection(config, cipher, sanitized, backup, true)
}

func renderRunningConfigSection(config wireless.RunningConfig, cipher *configCipher, sanitized, backup, heading bool) (string, error) {
	return renderRunningConfigView(config, cipher, sanitized, backup, heading, true)
}

func renderRunningConfigView(config wireless.RunningConfig, cipher *configCipher, sanitized, backup, heading, includeRadios bool) (string, error) {
	bands := make(map[string]wireless.Band, len(config.Radios))
	seenBands := make(map[wireless.Band]bool, len(config.Radios))
	for _, radio := range config.Radios {
		if radio.ID == "" || bands[radio.ID] != "" || wifiBandName(radio.Band) == "" || seenBands[radio.Band] {
			return "", wireless.Unsupported("running configuration requires each radio to have a unique supported band")
		}
		bands[radio.ID], seenBands[radio.Band] = radio.Band, true
	}
	if backup && (sanitized || len(bands) == 0) {
		return "", wireless.Unsupported("wireless copy requires complete radio configuration and configured credentials")
	}
	wlans := slices.SortedStableFunc(slices.Values(config.WLANs), func(a, b wireless.RunningWLANConfig) int {
		return cmp.Or(cmp.Compare(a.SSID, b.SSID), cmp.Compare(bands[a.RadioID], bands[b.RadioID]))
	})
	type wlanStanza struct {
		wireless.RunningWLANConfig
		bands []wireless.Band
	}
	stanzas := make([]wlanStanza, 0, len(wlans))
	bySSID := make(map[string]int, len(wlans))
	for _, wlan := range wlans {
		band := bands[wlan.RadioID]
		if !wireless.ValidSSID(wlan.SSID) || band == "" {
			return "", wireless.Unsupported("running configuration cannot identify a WLAN SSID and band")
		}
		if backup && wlan.NativeSecurity != "" {
			return "", wireless.Unsupported(fmt.Sprintf("wireless copy cannot restore WLAN section %+q with security mode %+q", wlan.ID, wlan.NativeSecurity))
		}
		if !sanitized && !validRunningCredentials(wlan) {
			return "", wireless.Unsupported("a WLAN has unavailable or unsupported running credentials; use show running-config sanitized")
		}
		if previous, ok := bySSID[wlan.SSID]; ok {
			stanza := &stanzas[previous]
			if sameNativeWLAN(stanza.RunningWLANConfig, wlan) && !slices.Contains(stanza.bands, band) {
				stanza.bands = append(stanza.bands, band)
				continue
			}
			if backup {
				return "", wireless.Unsupported("wireless copy cannot restore an ambiguous SSID with multiple BSS configurations")
			}
		}
		bySSID[wlan.SSID] = len(stanzas)
		stanzas = append(stanzas, wlanStanza{wlan, []wireless.Band{band}})
	}
	if backup {
		for _, stanza := range stanzas {
			if !validBackupWLAN(stanza.RunningWLANConfig, stanza.bands) {
				return "", wireless.Unsupported("wireless copy requires a supported credential policy and known VLAN for each configured credential")
			}
		}
	}
	var ids []int
	if !sanitized && cipher != nil && len(stanzas) != 0 {
		profiles := make([]wireless.RunningWLANConfig, 0, len(stanzas))
		for _, stanza := range stanzas {
			profiles = append(profiles, stanza.RunningWLANConfig)
		}
		var err error
		if ids, err = cipher.wlanIDs(profiles); err != nil {
			return "", err
		}
	}

	var out strings.Builder
	if heading {
		switch {
		case backup:
			out.WriteString(wifiBackupHeader + "\n! Partial wireless running configuration; unmapped settings are omitted.\n!\n")
		case sanitized:
			out.WriteString("! Partial wireless running configuration; credentials and unmapped settings are omitted.\n")
			out.WriteString("! Display only; not a backup or an import file.\n!\n")
		default:
			out.WriteString("! Partial wireless running configuration; unmapped settings are omitted.\n")
			out.WriteString("! Display only; use copy running-config to create a backup.\n!\n")
		}
	}
	radios := config.Radios
	if !includeRadios {
		radios = nil
	}
	for _, radio := range slices.SortedFunc(slices.Values(radios), func(a, b wireless.RunningRadioConfig) int {
		return cmp.Compare(a.Band, b.Band)
	}) {
		fmt.Fprintf(&out, "radio %s\n", wifiBandName(radio.Band))
		runningConfigSetting(&out, "channel", radio.Channel)
		renderRadioChannelMode(&out, radio.ChannelMode)
		if radio.TxPowerDBm != nil {
			fmt.Fprintf(&out, "   tx-power %d\n", *radio.TxPowerDBm)
		}
		runningConfigSetting(&out, "country", radio.Country)
		if radio.Disabled {
			out.WriteString("   shutdown\n")
		}
		out.WriteString("!\n")
	}
	for i, wlan := range stanzas {
		if ids != nil {
			fmt.Fprintf(&out, "wlan %+q %d %+q\n", wlan.SSID, ids[i], wlan.SSID)
		} else {
			fmt.Fprintf(&out, "wlan %+q\n", wlan.SSID)
		}
		for _, band := range wlan.bands {
			fmt.Fprintf(&out, "   radio policy dot11 %s\n", wifiBandName(band))
		}
		if wlan.NativeSecurity == "psk-mixed" {
			out.WriteString("   security psk-mixed\n")
		} else {
			for _, line := range personalSecurityLines(wlan.Security) {
				fmt.Fprintf(&out, "   %s\n", line)
			}
		}
		for _, network := range slices.Compact(slices.Sorted(slices.Values(wlan.Networks))) {
			fmt.Fprintf(&out, "   network %+q\n", network)
		}
		if wlan.VLAN != nil {
			fmt.Fprintf(&out, "   vlan %d\n", *wlan.VLAN)
		} else if wlan.DefaultVLAN && backup {
			out.WriteString("   vlan default\n")
		}
		if err := renderRunningCredentials(&out, wlan.RunningWLANConfig, cipher, sanitized); err != nil {
			return "", err
		}
		out.WriteString("!\n")
	}
	return out.String(), nil
}

// Matching settings alone cannot prove independent BSSes are one profile.
func sameNativeWLAN(a, b wireless.RunningWLANConfig) bool {
	if a.ID == "" || a.ID != b.ID {
		return false
	}
	a.RadioID, b.RadioID = "", ""
	return reflect.DeepEqual(a, b)
}

func validRunningCredentials(wlan wireless.RunningWLANConfig) bool {
	if !wlan.CredentialPolicyKnown || wlan.CredentialCount == nil || *wlan.CredentialCount != len(wlan.Credentials) ||
		(!wlan.PPSK && len(wlan.Credentials) > 1) || (wlan.PPSK && len(wlan.Credentials) < 2) {
		return false
	}
	if wlan.PPSK && ppskSubmode(wlan.Security) == "" || len(wlan.Credentials) == 1 && wlan.Security == "" && wlan.NativeSecurity != "psk-mixed" {
		return false
	}
	secrets := make(map[string]bool, len(wlan.Credentials))
	for _, credential := range wlan.Credentials {
		if secrets[credential.Passphrase] || !validConfigPassphrase(credential.Passphrase) ||
			!wlan.PPSK && credential.VLAN != nil || credential.VLAN != nil && (*credential.VLAN < 1 || *credential.VLAN > 4094) {
			return false
		}
		secrets[credential.Passphrase] = true
	}
	return true
}

func renderRunningCredentials(out *strings.Builder, wlan wireless.RunningWLANConfig, cipher *configCipher, sanitized bool) error {
	if !wlan.CredentialPolicyKnown || wlan.CredentialCount == nil || *wlan.CredentialCount == 0 {
		return nil
	}
	if wlan.PPSK {
		if mode := ppskSubmode(wlan.Security); mode != "" {
			out.WriteString("   ! Lancontrol PPSK; key numbers follow device order.\n")
			fmt.Fprintf(out, "   %s\n", mode)
		} else {
			return nil
		}
	}
	if sanitized {
		if wlan.PPSK {
			fmt.Fprintf(out, "      credentials %d\n", *wlan.CredentialCount)
			for _, vlan := range slices.Sorted(slices.Values(wlan.CredentialVLANs)) {
				fmt.Fprintf(out, "      credential-vlan %d\n", vlan)
			}
		} else {
			fmt.Fprintf(out, "   %s <redacted>\n", sharedKey)
		}
		return nil
	}
	for i, credential := range wlan.Credentials {
		label := "shared"
		if wlan.PPSK {
			label = strconv.Itoa(i + 1)
			fmt.Fprintf(out, "      key %s", label)
			if credential.VLAN != nil {
				fmt.Fprintf(out, " vlan %d", *credential.VLAN)
			}
			out.WriteString(" set-key")
		} else {
			fmt.Fprintf(out, "   %s", sharedKey)
		}
		if cipher == nil {
			fmt.Fprintf(out, " ascii 0 %+q\n", credential.Passphrase)
			continue
		}
		token, err := cipher.seal(wlan.SSID, label, credential.Passphrase)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, " ascii 7 %s\n", token)
	}
	return nil
}

func validConfigPassphrase(s string) bool {
	return len(s) >= 8 && len(s) <= 63 && !strings.ContainsFunc(s, func(c rune) bool { return c < ' ' || c > '~' })
}

// Keep exact native encodings when the portable mode and width cannot
// express them, e.g. HT40+ (sideband) and VHT80+80 (noncontiguous).
func renderRadioChannelMode(out *strings.Builder, mode string) {
	if mode == "" {
		return
	}
	if phy, width := splitRadioChannelMode(mode); phy != "" {
		fmt.Fprintf(out, "   phy-mode %s\n   channel width %s\n", phy, width)
		return
	}
	if !validBackupAtom(mode) {
		mode = fmt.Sprintf("%+q", mode)
	}
	runningConfigSetting(out, "channel-mode", mode)
}

func splitRadioChannelMode(mode string) (phy, width string) {
	for _, p := range []string{"ht", "vht", "he", "eht"} {
		suffix, ok := strings.CutPrefix(mode, strings.ToUpper(p))
		if ok && joinRadioChannelMode(p, suffix) != "" {
			return p, suffix
		}
	}
	return "", ""
}

func joinRadioChannelMode(phy, width string) string {
	if phy != "ht" && phy != "vht" && phy != "he" && phy != "eht" {
		return ""
	}
	switch width {
	case "20", "40":
	case "80", "160":
		if phy == "ht" {
			return ""
		}
	case "320":
		if phy != "eht" {
			return ""
		}
	default:
		return ""
	}
	return strings.ToUpper(phy) + width
}

func runningConfigSetting(out *strings.Builder, name, value string) {
	if value != "" {
		fmt.Fprintf(out, "   %s %s\n", name, value)
	}
}
