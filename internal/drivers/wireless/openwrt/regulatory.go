package openwrt

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/cavanaug/lancontrol/internal/wireless"
)

const regulatoryCommand = "LC_ALL=C iw reg get"

func (d *Device) Regulatory(ctx context.Context) (wireless.Regulatory, error) {
	settings, err := d.readRadioMutationConfig(ctx)
	if err != nil {
		return wireless.Regulatory{}, err
	}
	result, _, err := d.effectiveRegulatory(ctx)
	if err != nil {
		return wireless.Regulatory{}, err
	}
	result.ConfiguredCountries = make(map[string]string, len(settings.radios))
	for id, radio := range settings.radios {
		if radio.Country != "" && radio.Country != "00" && !wireless.ValidCountry(radio.Country) {
			return wireless.Regulatory{}, wireless.OperationFailed("OpenWrt reported an invalid saved country")
		}
		result.ConfiguredCountries[id] = radio.Country
	}
	return result, nil
}

func (d *Device) effectiveRegulatory(ctx context.Context) (wireless.Regulatory, [sha256.Size]byte, error) {
	text, err := d.read(ctx, "Read regulatory domain", regulatoryCommand)
	if err != nil {
		return wireless.Regulatory{}, [sha256.Size]byte{}, err
	}
	var result wireless.Regulatory
	phy := ""
	for line := range strings.SplitSeq(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if fields[0] == "global" {
			phy = ""
		}
		if index, ok := strings.CutPrefix(fields[0], "phy#"); ok && phyNamePattern.MatchString("phy"+index) {
			phy = "phy" + index
		}
		if fields[0] != "country" || len(fields) < 2 {
			continue
		}
		country, ok := strings.CutSuffix(fields[1], ":")
		if !ok || country != "00" && !wireless.ValidCountry(country) {
			return wireless.Regulatory{}, [sha256.Size]byte{}, wireless.OperationFailed("OpenWrt reported an invalid regulatory domain")
		}
		if phy == "" && result.EffectiveCountry == "" {
			result.EffectiveCountry = country
		} else if phy != "" && result.PHYCountries[phy] == "" {
			if result.PHYCountries == nil {
				result.PHYCountries = make(map[string]string)
			}
			result.PHYCountries[phy] = country
		} else {
			return wireless.Regulatory{}, [sha256.Size]byte{}, wireless.OperationFailed("OpenWrt reported ambiguous regulatory domains")
		}
	}
	if result.EffectiveCountry == "" && len(result.PHYCountries) == 0 {
		return wireless.Regulatory{}, [sha256.Size]byte{}, wireless.OperationFailed("OpenWrt did not report a regulatory domain")
	}
	return result, sha256.Sum256([]byte(strings.TrimRight(text, "\n"))), nil
}

func effectiveCountryMatches(state wireless.Regulatory, phys []string, country string) bool {
	for _, phy := range phys {
		effective := state.PHYCountries[phy]
		if effective == "" {
			effective = state.EffectiveCountry
		}
		if effective != country {
			return false
		}
	}
	return len(phys) != 0
}

func (d *Device) countryListContains(ctx context.Context, name, country string) error {
	if !interfaceNamePattern.MatchString(name) {
		return wireless.OperationFailed("could not identify an active interface for country validation")
	}
	text, err := d.read(ctx, "List supported countries", `ubus call iwinfo countrylist '{"device":"`+name+`"}'`)
	if err != nil {
		return err
	}
	var reply struct {
		Results []struct {
			Code string `json:"code"`
		} `json:"results"`
	}
	if json.Unmarshal([]byte(text), &reply) != nil || len(reply.Results) == 0 {
		return wireless.OperationFailed("OpenWrt did not return the available regulatory countries")
	}
	for _, entry := range reply.Results {
		if entry.Code == country {
			return nil
		}
	}
	return wireless.Unsupported("the requested country is not in the radio's country list")
}

func (d *Device) mutateRegulatory(ctx context.Context, request wireless.RegulatoryUpdate, apply bool) (wireless.Change, error) {
	config, err := d.readRadioMutationConfig(ctx)
	if err != nil {
		return wireless.Change{}, err
	}
	if len(config.radios) != 2 {
		return wireless.Change{}, wireless.Unsupported("AP-wide regulatory changes require both GL-MT6000 radios")
	}
	desired := maps.Clone(config.radios)
	var edits []radioMutationEdit
	for _, id := range []string{qualified2GHzRadio, qualified5GHzRadio} {
		radio := config.radios[id]
		if radio.Driver != "mac80211" || radio.Band != radioMutationBand(id) ||
			radio.Type != "wifi-device" || radio.Anonymous == nil || *radio.Anonymous {
			return wireless.Change{}, wireless.Unsupported("the saved OpenWrt radio layout does not match the GL-MT6000 profile")
		}
		if radio.Country != request.Country {
			radio.Country = request.Country
			desired[id] = radio
			edits = append(edits, radioMutationEdit{id: id, option: "country", value: request.Country})
		}
	}
	runtime, runtimeDigest, err := d.readMutationRuntime(ctx)
	if err != nil {
		return wireless.Change{}, err
	}
	interfaces, err := d.interfaceInfo(ctx)
	if err != nil {
		return wireless.Change{}, err
	}
	var phys []string
	for _, id := range slices.Sorted(maps.Keys(desired)) {
		radio := runtime[id]
		if radio.Up == nil || radio.Pending == nil || *radio.Pending {
			return wireless.Change{}, wlanConflict("OpenWrt is not reporting stable state for both radios")
		}
		if !*radio.Up {
			continue
		}
		if len(radio.Interfaces) == 0 {
			return wireless.Change{}, wireless.OperationFailed("OpenWrt has no interface for an active radio")
		}
		iface := radio.Interfaces[0]
		live := interfaces[iface.IfName]
		if !phyNamePattern.MatchString(live.phy) || slices.Contains(phys, live.phy) {
			return wireless.Change{}, wlanConflict("OpenWrt did not report distinct active PHYs")
		}
		phys = append(phys, live.phy)
		if len(edits) != 0 {
			if err := d.countryListContains(ctx, iface.IfName, request.Country); err != nil {
				return wireless.Change{}, err
			}
		}
	}
	if len(phys) == 0 {
		return wireless.Change{}, wireless.OperationFailed("an active radio is needed to confirm the regulatory country")
	}
	effective, regDigest, err := d.effectiveRegulatory(ctx)
	if err != nil {
		return wireless.Change{}, err
	}
	change := wireless.Change{Resource: "regulatory", Changed: len(edits) != 0, ProposedCountry: request.Country}
	if !change.Changed {
		if !effectiveCountryMatches(effective, phys, request.Country) {
			return wireless.Change{}, wlanConflict("saved country and effective kernel country disagree")
		}
		change.Verification = radioMutationVerification
		return change, nil
	}
	change.Steps = []string{"Set the saved regulatory country on both radios", "Reload wireless; associated clients may briefly disconnect and reassociate"}
	if !apply {
		return change, nil
	}
	if err := ctx.Err(); err != nil {
		return wireless.Change{}, err
	}
	runner := d.session.(sensitiveMutationRunner) // checked by the write capability
	var script strings.Builder
	script.WriteString(radioSettingsGuard(config) + `
  live=$(
` + wlanMutationRuntimeCommand + `
  ) || return 1
  h=$(printf '%s' "$live" | sha256sum) || return 1
  [ "${h%% *}" = "` + runtimeDigest + `" ] || return 1
  reg=$(` + regulatoryCommand + `) || return 1
  h=$(printf '%s' "$reg" | sha256sum) || return 1
  [ "${h%% *}" = "` + fmt.Sprintf("%x", regDigest) + `" ]
}
`)
	appendRadioSettingsCommit(&script, edits)
	verified := false
	defer d.snapshots.Invalidate("wireless")
	status, err := runner.RunTransaction(ctx, "Apply country code", config.baseline[2], script.String(), func(ctx context.Context, status string) {
		if status != "committed" && status != "reload_failed" {
			return
		}
		saved, err := d.readRadioMutationConfig(ctx)
		change.SavedConfigurationVerified = err == nil && saved.baseline[1] == config.baseline[1] &&
			saved.baseline[2] == config.baseline[2] && reflect.DeepEqual(saved.radios, desired)
		verified = status == "committed" && change.SavedConfigurationVerified && d.waitForCountry(ctx, phys, request.Country)
	})
	if status == "not_started" {
		return wireless.Change{}, wireless.OperationFailed("could not open a verified OpenWrt regulatory write channel")
	}
	if err == nil {
		switch status {
		case "busy":
			return wireless.Change{}, wireless.Conflict("apply_in_progress", "another lanctl apply holds the device lock")
		case "stale":
			return wireless.Change{}, wlanConflict("OpenWrt configuration or regulatory state changed before staging")
		case "committed":
			if verified {
				change.Applied, change.Verification = true, radioMutationVerification
				return change, nil
			}
		}
	}
	change.Verification = "uncertain"
	return change, &wireless.Failure{Code: "apply_uncertain", Message: "OpenWrt regulatory apply was attempted; saved or effective country could not be verified"}
}

func (d *Device) waitForCountry(ctx context.Context, phys []string, country string) bool {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	ticker := time.NewTicker(400 * time.Millisecond)
	defer ticker.Stop()
	for ctx.Err() == nil {
		state, _, err := d.effectiveRegulatory(ctx)
		if err != nil {
			return false
		}
		if effectiveCountryMatches(state, phys, country) {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-ticker.C:
		}
	}
	return false
}
