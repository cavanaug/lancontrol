package wificli

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/wireless"
)

type wlanEditor struct {
	ssid     string
	baseline *wireless.WLANState
	security wlanSecurity
}

type wlanSecurity struct {
	no8021x, wpa2, wpa3, psk, sae bool
}

func personalSecurity(mode wireless.Security) wlanSecurity {
	return wlanSecurity{
		no8021x: true,
		wpa2:    mode == wireless.WPA2 || mode == wireless.Transition,
		wpa3:    mode == wireless.WPA3 || mode == wireless.Transition,
		psk:     mode == wireless.WPA2 || mode == wireless.Transition,
		sae:     mode == wireless.WPA3 || mode == wireless.Transition,
	}
}

func (rule wlanSecurity) mode() wireless.Security {
	for _, mode := range []wireless.Security{wireless.WPA2, wireless.WPA3, wireless.Transition} {
		if rule == personalSecurity(mode) {
			return mode
		}
	}
	return ""
}

func (s *console) canEditWLAN() bool {
	if policy, ok := s.backend.(interface{ SupportsWLANEditor() bool }); ok && !policy.SupportsWLANEditor() {
		return false
	}
	_, ok := s.backend.(wireless.WLANReader)
	return s.caps.WLANs && s.caps.WLANWrite && ok
}

func (s *console) selectWLAN(ctx context.Context, ssid string) (*wireless.WLANState, error) {
	reader, ok := s.backend.(wireless.WLANReader)
	if !ok {
		return nil, wireless.Unsupported("WLAN inventory is not available on this access point")
	}
	wlans, err := reader.WLANs(ctx)
	if err != nil {
		return nil, err
	}
	var selected *wireless.WLANState
	for _, wlan := range wlans {
		if wlan.SSID != ssid {
			continue
		}
		if selected != nil || wlan.Inconsistent || len(wlan.Instances) > 1 || len(wlan.Bands) > 1 {
			return nil, wireless.Conflict("ambiguous_ssid", "the exact SSID must identify one WLAN on one band")
		}
		// Retain only the configuration used to build or guard the draft,
		// never runtime telemetry or credentials themselves.
		state := wireless.WLANState{SSID: ssid, Security: wlan.Security, NativeSecurity: wlan.NativeSecurity, Bands: slices.Clone(wlan.Bands)}
		if wlan.VLAN != nil {
			state.VLAN = new(*wlan.VLAN)
		}
		if wlan.CredentialCount != nil {
			state.CredentialCount = new(*wlan.CredentialCount)
		}
		selected = &state
	}
	return selected, nil
}

func (s *console) enterWLAN(ctx context.Context, ssid string, deleteWLAN bool) error {
	if !wireless.ValidSSID(ssid) {
		return invalid("SSID must contain 1 to 32 UTF-8 bytes")
	}
	if !s.canEditWLAN() {
		return wireless.Unsupported("WLAN editing requires qualified WLAN inventory and writes")
	}
	if s.draft != nil {
		if deleteWLAN || s.draft.WLAN == nil || s.draft.WLAN.SSID != ssid {
			return oneDraftError()
		}
		s.editMode = editWLAN
		return nil
	}
	baseline, err := s.selectWLAN(ctx, ssid)
	if err != nil {
		return err
	}
	if deleteWLAN {
		if baseline == nil {
			return &wireless.Failure{Code: "not_found", Message: "no WLAN has this exact SSID"}
		}
		s.wlanTarget = wlanEditor{ssid: ssid, baseline: baseline}
		s.setDraft(wireless.Mutation{Version: 1, Operation: wireless.DeleteWLAN, SSID: ssid})
		return nil
	}
	editor := wlanEditor{ssid: ssid, baseline: baseline}
	if baseline != nil {
		if len(baseline.Bands) != 1 || personalSecurity(baseline.Security).mode() == "" {
			return wireless.Unsupported("the WLAN's band or security is outside the qualified personal edit scope")
		}
		if baseline.CredentialCount != nil && *baseline.CredentialCount > 1 {
			return ppskEditorUnsupported()
		}
		editor.security = personalSecurity(baseline.Security)
	} else {
		s.setDraft(wireless.Mutation{Version: 1, Operation: wireless.CreateWLAN, WLAN: &wireless.WLAN{SSID: ssid}})
	}
	s.wlanTarget, s.editMode = editor, editWLAN
	return nil
}

func ppskEditorUnsupported() error {
	return wireless.Unsupported("PPSK is not editable here; use the typed API or configuration copy with a complete replacement credential set")
}

func (s *console) editWLAN(args []string) error {
	m := wireless.Mutation{Version: 1, Operation: wireless.UpdateWLAN, SSID: s.wlanTarget.ssid}
	var wlan wireless.WLAN
	if s.draft != nil {
		m = *s.draft
		wlan = *m.WLAN
	} else {
		base := s.wlanTarget.baseline
		wlan = wireless.WLAN{SSID: base.SSID, Security: base.Security, Bands: base.Bands, VLAN: base.VLAN}
	}
	m.WLAN = &wlan
	security := s.wlanTarget.security
	switch command := strings.Join(args, " "); {
	case slices.Equal(args, []string{"no", "security", "wpa", "akm", "dot1x"}):
		security.no8021x = true
	case slices.Equal(args, []string{"security", "wpa", "wpa2"}):
		security.wpa2 = true
	case slices.Equal(args, []string{"no", "security", "wpa", "wpa2"}):
		security.wpa2, security.psk = false, false
	case slices.Equal(args, []string{"security", "wpa", "wpa3"}):
		security.wpa3 = true
	case slices.Equal(args, []string{"no", "security", "wpa", "wpa3"}):
		security.wpa3, security.sae = false, false
	case slices.Equal(args, []string{"security", "wpa", "akm", "psk"}):
		security.psk = true
	case slices.Equal(args, []string{"security", "wpa", "akm", "sae"}):
		security.sae = true
	case len(args) == 4 && slices.Equal(args[:3], []string{"radio", "policy", "dot11"}):
		band := parseBackupBand(args[3])
		if band == "" {
			return invalid("usage: radio policy dot11 {24ghz|5ghz|6ghz}")
		}
		if !slices.Contains(s.caps.Bands, band) {
			return wireless.Unsupported("requested band is not available")
		}
		wlan.Bands = []wireless.Band{band}
	case len(args) == 2 && args[0] == "vlan":
		vlan, err := strconv.Atoi(args[1])
		if err != nil || vlan < 1 || vlan > 4094 {
			return invalid("VLAN ID must be between 1 and 4094")
		}
		wlan.VLAN = &vlan
	case len(args) >= 4 && slices.Equal(args[:4], []string{"security", "wpa", "psk", "set-key"}):
		if len(args) != 4 {
			return invalid("use security wpa psk set-key without arguments; inline keys are not accepted")
		}
		if err := s.promptWLANKey(&m); err != nil {
			return err
		}
	case args[0] == "key", slices.Contains(args, "ppsk"):
		return ppskEditorUnsupported()
	case command == "shutdown" || args[0] == "network":
		return wireless.Unsupported("this WLAN setting is comparison-only")
	default:
		return invalid("unknown WLAN configuration command; enter ? for commands")
	}
	wlan.Security = security.mode()
	s.wlanTarget.security = security
	s.setDraft(m)
	return nil
}

func (s *console) promptWLANKey(m *wireless.Mutation) error {
	if s.readKey == nil {
		return invalid("a passphrase requires an interactive terminal; use the JSON API for automation")
	}
	if base := s.wlanTarget.baseline; base != nil && (base.CredentialCount == nil || *base.CredentialCount != 1) {
		return wireless.Unsupported("cannot replace a key unless the WLAN is confirmed to have a single shared credential")
	}
	if m.WLAN.VLAN == nil {
		return invalid("set a valid VLAN before entering the passphrase")
	}
	check := *m
	wlan := *m.WLAN
	check.Operation, check.SSID, check.WLAN, wlan.Credentials = wireless.UpdateWLAN, wlan.SSID, &wlan, nil
	if err := check.Validate(); err != nil {
		return err
	}
	if err := check.CheckCapabilities(s.caps); err != nil {
		return err
	}
	passphrase, err := s.readKey()
	if err != nil {
		return invalid("passphrase input canceled")
	}
	wlan.Credentials = []wireless.Credential{{Passphrase: passphrase}}
	if err := check.Validate(); err != nil {
		return err
	}
	m.WLAN.Credentials = wlan.Credentials
	return nil
}

type radioSelection struct {
	band wireless.Band
	id   string
}

func (s *console) canEditRadio() bool {
	_, ok := s.backend.(wireless.RadioReader)
	return s.caps.Radios && s.caps.RadioWrite && ok
}

func (s *console) selectRadio(ctx context.Context, band wireless.Band) (radioSelection, error) {
	reader, ok := s.backend.(wireless.RadioReader)
	if !ok {
		return radioSelection{}, wireless.Unsupported("radio inventory is not available on this access point")
	}
	radios, err := reader.Radios(ctx)
	if err != nil {
		return radioSelection{}, err
	}
	var matches []wireless.Radio
	for _, radio := range radios {
		if radio.Band == band {
			matches = append(matches, radio)
		}
	}
	if len(matches) == 0 {
		return radioSelection{}, wireless.Unsupported("no radio reports the requested band")
	}
	if len(matches) != 1 || matches[0].ID == "" {
		return radioSelection{}, wireless.Conflict("ambiguous_radio", "the requested band must identify exactly one radio with a native ID")
	}
	id := matches[0].ID
	for _, radio := range radios {
		if radio.Band != band && radio.ID == id {
			return radioSelection{}, wireless.Conflict("ambiguous_radio", "the requested radio's native ID is not unique")
		}
	}
	return radioSelection{band: band, id: id}, nil
}

func (s *console) enterRadio(ctx context.Context, name string) error {
	band := parseBackupBand(name)
	if band == "" {
		return invalid("usage: radio {24ghz|5ghz|6ghz}")
	}
	if !s.canEditRadio() {
		return wireless.Unsupported("radio editing requires qualified radio inventory and writes")
	}
	if s.draft != nil {
		if s.draft.Radio == nil || s.radioTarget.band != band {
			return oneDraftError()
		}
		s.editMode = editRadio
		return nil
	}
	target, err := s.selectRadio(ctx, band)
	if err != nil {
		return err
	}
	if capability, ok := s.caps.RadioCapabilities[target.id]; ok && !capability.RadioWrite {
		return wireless.Unsupported("radio changes are not qualified for this radio")
	}
	s.radioTarget, s.editMode = target, editRadio
	return nil
}

func (s *console) editRadio(args []string) error {
	radio := wireless.RadioUpdate{ID: s.radioTarget.id}
	if s.draft != nil {
		radio = *s.draft.Radio
	}
	var field **int
	var text string
	switch {
	case len(args) == 2 && args[0] == "channel":
		field, text = &radio.Channel, args[1]
	case len(args) == 3 && slices.Equal(args[:2], []string{"channel", "width"}):
		field, text = &radio.WidthMHz, args[2]
	case len(args) == 2 && args[0] == "tx-power":
		field, text = &radio.TxPowerDBm, args[1]
	case slices.Contains([]string{"phy-mode", "country", "shutdown"}, args[0]), slices.Equal(args, []string{"no", "shutdown"}):
		return wireless.Unsupported("this radio setting is comparison-only")
	default:
		return invalid("unknown radio configuration command; enter ? for commands")
	}
	var value int
	if field != &radio.Channel || text != "auto" {
		var err error
		value, err = strconv.Atoi(text)
		if err != nil || field == &radio.Channel && value < 1 {
			return invalid("radio settings require integers or channel auto")
		}
	}
	*field = &value
	m := wireless.Mutation{Version: 1, Operation: wireless.UpdateRadio, Radio: &radio}
	if err := m.Validate(); err != nil {
		return err
	}
	if err := m.CheckCapabilities(s.caps); err != nil {
		return err
	}
	s.setDraft(m)
	return nil
}

func (s *console) validateDraft(ctx context.Context) error {
	if err := s.draft.Validate(); err != nil {
		return err
	}
	if s.draft.Radio != nil {
		current, err := s.selectRadio(ctx, s.radioTarget.band)
		if err != nil {
			return err
		}
		if current != s.radioTarget {
			return wireless.Conflict("radio_selection_changed", "the radio selected by this band changed; abort and restage")
		}
		return nil
	}
	current, err := s.selectWLAN(ctx, s.wlanTarget.ssid)
	if err != nil {
		return err
	}
	base := s.wlanTarget.baseline
	if current == nil && base == nil {
		return nil
	}
	if current == nil || base == nil || current.Security != base.Security || current.NativeSecurity != base.NativeSecurity ||
		!slices.Equal(current.Bands, base.Bands) || !sameOptionalInt(current.VLAN, base.VLAN) || !sameOptionalInt(current.CredentialCount, base.CredentialCount) {
		return wireless.Conflict("wlan_selection_changed", "the WLAN's observed settings changed; abort and restage")
	}
	if s.draft.WLAN != nil && base.Security == wireless.WPA2 && base.CredentialCount == nil && s.draft.WLAN.Security != base.Security {
		return wireless.Unsupported("cannot change security on a WLAN with an unknown shared or PPSK credential policy")
	}
	return nil
}

func sameOptionalInt(a, b *int) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}
