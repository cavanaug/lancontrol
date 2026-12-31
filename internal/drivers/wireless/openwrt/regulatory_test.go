package openwrt

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/cavanaug/lancontrol/internal/wireless"
)

func TestUSRadio1CanRestoreChannelAfterSavedLiveMismatch(t *testing.T) {
	d, f := usUpperRadioFixture(t)
	f.config = strings.Replace(f.config, `"channel":"36"`, `"channel":"157"`, 1)
	f.iw = strings.ReplaceAll(f.iw, "36 (5180 MHz), width: 80 MHz, center1: 5210 MHz",
		"161 (5805 MHz), width: 80 MHz, center1: 5775 MHz")
	f.saved = strings.Replace(f.config, `"channel":"157"`, `"channel":"149"`, 1)
	f.appliedIW = strings.ReplaceAll(f.iw, "161 (5805 MHz)", "149 (5745 MHz)")
	request := fixtureUpdateRadio(new(149), nil, nil)
	preview, err := d.Mutate(t.Context(), request, false)
	if err != nil || !preview.Changed || preview.Applied || f.writeCommand != "" ||
		preview.OperatingBefore == nil || preview.OperatingBefore.Channel != 161 || preview.OperatingBefore.CenterFrequencyMHz != 5775 {
		t.Fatalf("restore preview = %+v, %v", preview, err)
	}
	change, err := d.Mutate(t.Context(), request, true)
	if err != nil || !change.Applied || !change.SavedConfigurationVerified || change.OperatingAfter == nil || change.OperatingAfter.Channel != 149 ||
		!strings.Contains(f.writeCommand, "-v channel='161'") || !strings.Contains(f.writeCommand, `"radio1", "channel", "149"`) {
		t.Fatalf("restore apply = %+v, %v", change, err)
	}
}

func TestUSRadio1DoesNotVerifyOtherPrimaryInSameBlock(t *testing.T) {
	d, f := usUpperRadioFixture(t)
	f.saved = strings.Replace(f.config, `"channel":"36"`, `"channel":"157"`, 1)
	f.appliedIW = strings.ReplaceAll(f.iw, "36 (5180 MHz), width: 80 MHz, center1: 5210 MHz",
		"161 (5805 MHz), width: 80 MHz, center1: 5775 MHz")
	ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
	defer cancel()
	change, err := d.Mutate(ctx, fixtureUpdateRadio(new(157), nil, nil), true)
	assertMutationCode(t, err, "apply_uncertain")
	if change.Applied || !change.SavedConfigurationVerified || change.Verification != "uncertain" ||
		change.OperatingAfter == nil || change.OperatingAfter.Channel != 161 || !strings.Contains(err.Error(), "saved channel 157") {
		t.Fatalf("mismatched primary = %+v, %v", change, err)
	}
}

func TestRegulatoryChangeWritesBothCountriesAndConfirmsKernel(t *testing.T) {
	d, f := newRadioFixture(t)
	f.regulatory = "global\ncountry 00: DFS-UNSET\n"
	f.appliedRegulatory = "global\ncountry US: DFS-FCC\nphy#1 (self-managed)\ncountry US: DFS-FCC\n"
	f.saved = strings.ReplaceAll(f.config, `"anonymous":false`, `"anonymous":false,"country":"US"`)

	before, err := d.Regulatory(t.Context())
	if err != nil || before.EffectiveCountry != "00" || len(before.ConfiguredCountries) != 2 ||
		before.ConfiguredCountries["radio0"] != "" {
		t.Fatalf("regulatory baseline = %+v, %v", before, err)
	}
	request := wireless.Mutation{Version: 1, Operation: wireless.UpdateRegulatory, Regulatory: &wireless.RegulatoryUpdate{Country: "US"}}
	for _, apply := range []bool{false, true} {
		change, err := d.Mutate(t.Context(), request, apply)
		if err != nil || !change.Changed || change.Applied != apply || change.ProposedCountry != "US" ||
			change.SavedConfigurationVerified != apply || (f.writeCommand != "") != apply {
			t.Fatalf("apply %t: %+v, %v", apply, change, err)
		}
	}
	if !strings.Contains(f.writeCommand, `"radio0", "country", "US"`) ||
		!strings.Contains(f.writeCommand, `"radio1", "country", "US"`) ||
		strings.Contains(f.writeCommand, `"channel",`) {
		t.Fatalf("country apply did not preserve unrelated radio settings: %s", f.writeCommand)
	}
	after, err := d.Regulatory(t.Context())
	if err != nil || after.EffectiveCountry != "US" || after.PHYCountries["phy1"] != "US" ||
		after.ConfiguredCountries["radio0"] != "US" || after.ConfiguredCountries["radio1"] != "US" {
		t.Fatalf("regulatory readback = %+v, %v", after, err)
	}
}

func TestRegulatoryUnknownCountryIsRejectedBeforeWrite(t *testing.T) {
	d, f := newRadioFixture(t)
	request := wireless.Mutation{Version: 1, Operation: wireless.UpdateRegulatory, Regulatory: &wireless.RegulatoryUpdate{Country: "ZZ"}}
	_, err := d.Mutate(t.Context(), request, true)
	assertMutationCode(t, err, "unsupported")
	if f.writeCommand != "" {
		t.Fatal("country absent from the driver list reached the write path")
	}
}

func usUpperRadioFixture(t *testing.T) (*Device, *radioFixture) {
	t.Helper()
	d, f := newRadioFixture(t)
	f.config = strings.Replace(f.config, `"band":"5g"`, `"band":"5g","country":"US"`, 1)
	f.channels = `	* 5745 MHz [149] (23.0 dBm)
	* 5765 MHz [153] (23.0 dBm)
	* 5785 MHz [157] (23.0 dBm)
	* 5805 MHz [161] (23.0 dBm)`
	return d, f
}

func TestUSRadio1AppliesUpper80MHzBlock(t *testing.T) {
	d, f := usUpperRadioFixture(t)
	f.saved = strings.Replace(f.config, `"channel":"36"`, `"channel":"149"`, 1)
	f.appliedIW = strings.ReplaceAll(f.iw, "36 (5180 MHz), width: 80 MHz, center1: 5210 MHz", "149 (5745 MHz), width: 80 MHz, center1: 5775 MHz")
	change, err := d.Mutate(t.Context(), fixtureUpdateRadio(new(149), nil, nil), true)
	if err != nil || !change.Applied || !change.SavedConfigurationVerified ||
		change.Verification != radioMutationVerification {
		t.Fatalf("upper 80 MHz apply = %+v, %v", change, err)
	}
}

func TestUSRadio1AllowsUpperBlockAndReportsDFSReadiness(t *testing.T) {
	d, f := newRadioFixture(t)
	f.config = strings.Replace(f.config, `"band":"5g"`, `"band":"5g","country":"US"`, 1)
	f.channels = radioFixtureChannels + `
	* 5500 MHz [100] (20.0 dBm) (radar detection)
	  DFS state: usable
	* 5745 MHz [149] (23.0 dBm)
	* 5765 MHz [153] (23.0 dBm)
	* 5785 MHz [157] (23.0 dBm)
	* 5805 MHz [161] (23.0 dBm)
	* 5825 MHz [165] (23.0 dBm)`
	upper := fixtureUpdateRadio(new(149), nil, nil)
	got, err := d.Mutate(t.Context(), upper, false)
	if err != nil || !got.Changed || got.DFSCACRequired {
		t.Fatalf("upper-channel preview = %+v, %v", got, err)
	}
	_, err = d.Mutate(t.Context(), fixtureUpdateRadio(new(165), nil, nil), false)
	assertMutationCode(t, err, "unsupported") // There is no full upper 80 MHz block starting at 165.

	dfs := fixtureUpdateRadio(new(100), new(20), nil)
	got, err = d.Mutate(t.Context(), dfs, false)
	if err != nil || !got.Changed || !got.DFSCACRequired {
		t.Fatalf("DFS preview = %+v, %v", got, err)
	}
	f.saved = strings.Replace(strings.Replace(f.config, `"channel":"36"`, `"channel":"100"`, 1), `"HE80"`, `"HE20"`, 1)
	f.dfsStatus = `{"phy":"phy1","status":"DFS","channel":100,"freq":5500,"active":true}`
	got, err = d.Mutate(t.Context(), dfs, true)
	if err != nil || !got.SavedConfigurationVerified || got.Applied || got.Verification != "dfs_cac_pending" {
		t.Fatalf("DFS apply = %+v, %v", got, err)
	}
}
