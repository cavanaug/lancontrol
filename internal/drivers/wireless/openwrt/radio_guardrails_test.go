package openwrt

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/cavanaug/lancontrol/internal/wireless"
)

const radio0All2GChannels = `	* 2412 MHz [1] (20.0 dBm)
	* 2417 MHz [2] (20.0 dBm)
	* 2422 MHz [3] (20.0 dBm)
	* 2427 MHz [4] (20.0 dBm)
	* 2432 MHz [5] (20.0 dBm)
	* 2437 MHz [6] (20.0 dBm)
	* 2442 MHz [7] (20.0 dBm)
	* 2447 MHz [8] (20.0 dBm)
	* 2452 MHz [9] (20.0 dBm)
	* 2457 MHz [10] (20.0 dBm)
	* 2462 MHz [11] (20.0 dBm)
	* 2467 MHz [12] (20.0 dBm) (no IR)
	* 2472 MHz [13] (20.0 dBm) (no IR)`

const radio1Full160AndDFSChannels = `	* 5180 MHz [36] (23.0 dBm)
	* 5200 MHz [40] (23.0 dBm)
	* 5220 MHz [44] (23.0 dBm)
	* 5240 MHz [48] (23.0 dBm)
	* 5260 MHz [52] (20.0 dBm) (radar detection)
	  DFS state: usable
	* 5280 MHz [56] (20.0 dBm) (radar detection)
	  DFS state: usable
	* 5300 MHz [60] (20.0 dBm) (radar detection)
	  DFS state: usable
	* 5320 MHz [64] (20.0 dBm) (radar detection)
	  DFS state: usable
	* 5500 MHz [100] (20.0 dBm) (radar detection)
	  DFS state: available
	* 5520 MHz [104] (20.0 dBm) (radar detection)
	  DFS state: available
	* 5540 MHz [108] (20.0 dBm) (radar detection)
	  DFS state: available
	* 5560 MHz [112] (20.0 dBm) (radar detection)
	  DFS state: available
	* 5660 MHz [132] (20.0 dBm) (radar detection)
	  DFS state: usable
	* 5680 MHz [136] (20.0 dBm) (radar detection)
	  DFS state: usable
	* 5700 MHz [140] (20.0 dBm) (radar detection)
	  DFS state: usable
	* 5720 MHz [144] (20.0 dBm) (radar detection)
	  DFS state: usable`

func fixtureUpdateRadio0(channel, width, power *int) wireless.Mutation {
	req := fixtureUpdateRadio(channel, width, power)
	req.Radio.ID = qualified2GHzRadio
	return req
}

func TestRadio0TwoPointFourGHzGuardrails(t *testing.T) {
	t.Run("rejects unsupported channels, widths, and out-of-band 40 MHz pairings", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			htmode   string
			channels string
			req      wireless.Mutation
		}{
			{
				name: "channel 14 rejected",
				req:  fixtureUpdateRadio0(new(14), nil, nil),
			},
			{
				name: "80 MHz on 2.4 GHz rejected",
				req:  fixtureUpdateRadio0(new(6), new(80), nil),
			},
			{
				name: "160 MHz on 2.4 GHz rejected",
				req:  fixtureUpdateRadio0(new(6), new(160), nil),
			},
			{
				name:   "HT40+ on channel 11 secondary out of band",
				htmode: "HT40+",
				req:    fixtureUpdateRadio0(new(11), new(40), nil),
			},
			{
				name:   "HT40- on channel 1 secondary out of band",
				htmode: "HT40-",
				req:    fixtureUpdateRadio0(new(1), new(40), nil),
			},
			{
				name:     "channel 6 HE40 rejects NoHT40+ on primary",
				channels: strings.Replace(radio0All2GChannels, "[6] (20.0 dBm)", "[6] (20.0 dBm) (no HT40+)", 1),
				req:      fixtureUpdateRadio0(new(6), new(40), nil),
			},
			{
				name:     "channel 6 HE40 rejects NoHT40- on upper secondary 10",
				channels: strings.Replace(radio0All2GChannels, "[10] (20.0 dBm)", "[10] (20.0 dBm) (no HT40-)", 1),
				req:      fixtureUpdateRadio0(new(6), new(40), nil),
			},
			{
				name:     "channel 7 HE40 rejects NoHT40- on primary",
				channels: strings.Replace(radio0All2GChannels, "[7] (20.0 dBm)", "[7] (20.0 dBm) (no HT40-)", 1),
				req:      fixtureUpdateRadio0(new(7), new(40), nil),
			},
			{
				name:     "channel 7 HE40 rejects NoHT40+ on lower secondary 3",
				channels: strings.Replace(radio0All2GChannels, "[3] (20.0 dBm)", "[3] (20.0 dBm) (no HT40+)", 1),
				req:      fixtureUpdateRadio0(new(7), new(40), nil),
			},
			{
				name: "channel 12 with no IR rejected",
				req:  fixtureUpdateRadio0(new(12), new(20), nil),
			},
			{
				name:     "disabled primary channel rejected",
				channels: strings.Replace(radio0All2GChannels, "[6] (20.0 dBm)", "[6] (disabled)", 1),
				req:      fixtureUpdateRadio0(new(6), new(20), nil),
			},
			{
				name: "txpower above driver limit rejected",
				req:  fixtureUpdateRadio0(new(6), new(20), new(21)),
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				d, f := newRadioFixture(t)
				f.channels = radio0All2GChannels
				if tc.channels != "" {
					f.channels = tc.channels
				}
				if tc.htmode != "" {
					f.config = strings.Replace(f.config, `"htmode":"HE20"`, `"htmode":"`+tc.htmode+`"`, 1)
					f.iw = strings.Replace(f.iw, "11 (2462 MHz), width: 20 MHz, center1: 2462 MHz",
						"6 (2437 MHz), width: 40 MHz, center1: 2447 MHz", 1)
					f.config = strings.Replace(f.config, `"channel":"11"`, `"channel":"6"`, 1)
				}
				_, err := d.Mutate(t.Context(), tc.req, true)
				assertMutationCode(t, err, "unsupported")
				if f.writeCommand != "" {
					t.Fatalf("%s reached write path", tc.name)
				}
			})
		}
	})

	t.Run("HE40 channel 7 selects lower secondary channel 3", func(t *testing.T) {
		d, f := newRadioFixture(t)
		f.channels = radio0All2GChannels
		f.saved = strings.Replace(f.config, `"channel":"11","htmode":"HE20"`, `"channel":"7","htmode":"HE40"`, 1)
		f.appliedIW = strings.Replace(f.iw, "11 (2462 MHz), width: 20 MHz, center1: 2462 MHz",
			"7 (2442 MHz), width: 40 MHz, center1: 2432 MHz", 1)
		got, err := d.Mutate(t.Context(), fixtureUpdateRadio0(new(7), new(40), nil), true)
		if err != nil || !got.Applied || !got.SavedConfigurationVerified ||
			got.OperatingAfter == nil || got.OperatingAfter.Channel != 7 || got.OperatingAfter.CenterFrequencyMHz != 2432 {
			t.Fatalf("HE40 channel 7 apply = %+v, %v", got, err)
		}
	})
}

func TestRadio0CoexistenceFallbackVerificationAndNoOp(t *testing.T) {
	t.Run("implicit 40 MHz channel change accepts 20 MHz coexistence fallback", func(t *testing.T) {
		d, f := newRadioFixture(t)
		f.channels = radio0All2GChannels
		f.config = strings.Replace(f.config, `"htmode":"HE20"`, `"htmode":"HE40"`, 1)
		f.saved = strings.Replace(f.config, `"channel":"11"`, `"channel":"6"`, 1)
		f.appliedIW = strings.Replace(f.iw, "11 (2462 MHz), width: 20 MHz, center1: 2462 MHz",
			"6 (2437 MHz), width: 20 MHz, center1: 2437 MHz", 1)
		// WidthMHz is nil (user only changed channel), so 20 MHz fallback is valid.
		got, err := d.Mutate(t.Context(), fixtureUpdateRadio0(new(6), nil, nil), true)
		if err != nil || !got.Applied || !got.SavedConfigurationVerified ||
			got.OperatingAfter == nil || got.OperatingAfter.Channel != 6 || got.OperatingAfter.WidthMHz != 20 {
			t.Fatalf("coexistence fallback apply = %+v, %v", got, err)
		}
	})

	t.Run("explicit 40 MHz width request reports uncertain on 20 MHz fallback", func(t *testing.T) {
		d, f := newRadioFixture(t)
		f.channels = radio0All2GChannels
		f.saved = strings.Replace(f.config, `"channel":"11","htmode":"HE20"`, `"channel":"6","htmode":"HE40"`, 1)
		f.appliedIW = strings.Replace(f.iw, "11 (2462 MHz), width: 20 MHz, center1: 2462 MHz",
			"6 (2437 MHz), width: 20 MHz, center1: 2437 MHz", 1)
		ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
		defer cancel()
		got, err := d.Mutate(ctx, fixtureUpdateRadio0(new(6), new(40), nil), true)
		assertMutationCode(t, err, "apply_uncertain")
		if got.Applied || !got.SavedConfigurationVerified || got.Verification != "uncertain" ||
			got.OperatingAfter == nil || got.OperatingAfter.WidthMHz != 20 {
			t.Fatalf("explicit 40 MHz fallback = %+v, %v", got, err)
		}
	})

	t.Run("no-op under coexistence fallback distinguishes nil vs explicit width", func(t *testing.T) {
		d, f := newRadioFixture(t)
		f.channels = radio0All2GChannels
		f.config = strings.Replace(f.config, `"htmode":"HE20"`, `"htmode":"HE40"`, 1)
		// Saved is HE40 on ch 11, live is 20 MHz on ch 11.
		implicit, err := d.Mutate(t.Context(), fixtureUpdateRadio0(new(11), nil, nil), true)
		if err != nil || implicit.Changed || implicit.Verification != radioMutationVerification || f.writeCommand != "" {
			t.Fatalf("implicit no-op = %+v, %v", implicit, err)
		}
		explicit, err := d.Mutate(t.Context(), fixtureUpdateRadio0(new(11), new(40), nil), true)
		if err != nil || explicit.Changed || explicit.Verification != "" || f.writeCommand != "" {
			t.Fatalf("explicit 40 MHz no-op under 20 MHz live = %+v, %v", explicit, err)
		}
	})
}

func TestRadio1DFS5GHzGuardrailsAndCACReadback(t *testing.T) {
	t.Run("rejects radar unavailable DFS and disallowed 80/160 MHz block flags", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			channels string
			req      wireless.Mutation
		}{
			{
				name:     "primary DFS unavailable",
				channels: strings.Replace(radio1Full160AndDFSChannels, "[52] (20.0 dBm) (radar detection)\n\t  DFS state: usable", "[52] (20.0 dBm) (radar detection)\n\t  DFS state: unavailable", 1),
				req:      fixtureUpdateRadio(new(52), new(20), nil),
			},
			{
				name:     "secondary slot DFS unavailable in 80 MHz block",
				channels: strings.Replace(radio1Full160AndDFSChannels, "[108] (20.0 dBm) (radar detection)\n\t  DFS state: available", "[108] (20.0 dBm) (radar detection)\n\t  DFS state: unavailable", 1),
				req:      fixtureUpdateRadio(new(100), new(80), nil),
			},
			{
				name:     "secondary DFS slot unavailable in 160 MHz block",
				channels: strings.Replace(radio1Full160AndDFSChannels, "[52] (20.0 dBm) (radar detection)\n\t  DFS state: usable", "[52] (20.0 dBm) (radar detection)\n\t  DFS state: unavailable", 1),
				req:      fixtureUpdateRadio(new(36), new(160), nil),
			},
			{
				name:     "No160MHz flag on block member",
				channels: strings.Replace(radio1Full160AndDFSChannels, "[48] (23.0 dBm)", "[48] (23.0 dBm) (no 160MHz)", 1),
				req:      fixtureUpdateRadio(new(36), new(160), nil),
			},
			{
				name: "unsupported 160 MHz center at channel 132",
				req:  fixtureUpdateRadio(new(132), new(160), nil),
			},
			{
				name:     "No80MHz flag on 80 MHz block member",
				channels: strings.Replace(radio1Full160AndDFSChannels, "[104] (20.0 dBm)", "[104] (20.0 dBm) (no 80MHz)", 1),
				req:      fixtureUpdateRadio(new(100), new(80), nil),
			},
			{
				name:     "NoHT40+ on even slot in 80 MHz block",
				channels: strings.Replace(radio1Full160AndDFSChannels, "[100] (20.0 dBm)", "[100] (20.0 dBm) (no HT40+)", 1),
				req:      fixtureUpdateRadio(new(100), new(80), nil),
			},
			{
				name:     "NoHT40- on odd slot in 80 MHz block",
				channels: strings.Replace(radio1Full160AndDFSChannels, "[104] (20.0 dBm)", "[104] (20.0 dBm) (no HT40-)", 1),
				req:      fixtureUpdateRadio(new(100), new(80), nil),
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				d, f := newRadioFixture(t)
				f.channels = radio1Full160AndDFSChannels
				if tc.channels != "" {
					f.channels = tc.channels
				}
				_, err := d.Mutate(t.Context(), tc.req, true)
				assertMutationCode(t, err, "unsupported")
				if f.writeCommand != "" {
					t.Fatalf("%s reached write path", tc.name)
				}
			})
		}
	})

	t.Run("160 MHz spanning UNII-1 and usable DFS previews DFSCACRequired", func(t *testing.T) {
		d, f := newRadioFixture(t)
		f.channels = radio1Full160AndDFSChannels
		got, err := d.Mutate(t.Context(), fixtureUpdateRadio(new(36), new(160), nil), false)
		if err != nil || !got.Changed || !got.DFSCACRequired || got.Applied || f.writeCommand != "" {
			t.Fatalf("160 MHz DFS preview = %+v, %v", got, err)
		}
	})

	t.Run("DFS available verifies immediately without CAC and escalates if CAC starts", func(t *testing.T) {
		d, f := newRadioFixture(t)
		f.channels = radio1Full160AndDFSChannels
		f.saved = strings.Replace(f.config, `"channel":"36"`, `"channel":"100"`, 1)
		f.appliedIW = strings.ReplaceAll(f.iw, "36 (5180 MHz), width: 80 MHz, center1: 5210 MHz",
			"100 (5500 MHz), width: 80 MHz, center1: 5530 MHz")

		preview, err := d.Mutate(t.Context(), fixtureUpdateRadio(new(100), nil, nil), false)
		if err != nil || !preview.Changed || preview.DFSCACRequired {
			t.Fatalf("DFS available preview = %+v, %v", preview, err)
		}
		applied, err := d.Mutate(t.Context(), fixtureUpdateRadio(new(100), nil, nil), true)
		if err != nil || !applied.Applied || !applied.SavedConfigurationVerified || applied.DFSCACRequired ||
			applied.Verification != radioMutationVerification {
			t.Fatalf("DFS available immediate apply = %+v, %v", applied, err)
		}

		// If hostapd enters CAC anyway during apply, report dfs_cac_pending with DFSCACRequired=true.
		d2, f2 := newRadioFixture(t)
		f2.channels = radio1Full160AndDFSChannels
		f2.saved = strings.Replace(f2.config, `"channel":"36"`, `"channel":"100"`, 1)
		f2.dfsStatus = `{"phy":"phy1","status":"DFS","channel":100,"freq":5500,"active":true}`
		cacResult, err := d2.Mutate(t.Context(), fixtureUpdateRadio(new(100), nil, nil), true)
		if err != nil || cacResult.Applied || !cacResult.SavedConfigurationVerified ||
			!cacResult.DFSCACRequired || cacResult.Verification != dfsCACPending {
			t.Fatalf("DFS runtime CAC escalation = %+v, %v", cacResult, err)
		}
	})

	t.Run("DFS CAC negative readback paths report apply_uncertain", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			dfsStatus string
			appliedIW string
		}{
			{
				name:      "CAC active on wrong channel",
				dfsStatus: `{"phy":"phy1","status":"DFS","channel":104,"freq":5520,"active":true}`,
			},
			{
				name:      "CAC active on wrong PHY",
				dfsStatus: `{"phy":"phy0","status":"DFS","channel":100,"freq":5500,"active":true}`,
			},
			{
				name:      "CAC inactive",
				dfsStatus: `{"phy":"phy1","status":"DFS","channel":100,"freq":5500,"active":false}`,
			},
			{
				name:      "hostapd status not DFS",
				dfsStatus: `{"phy":"phy1","status":"ENABLED","channel":100,"freq":5500,"active":true}`,
			},
			{
				name:      "unrelated radio0 interface drifted during DFS reload",
				dfsStatus: `{"phy":"phy1","status":"DFS","channel":100,"freq":5500,"active":true}`,
				appliedIW: strings.Replace(radioFixtureIW, "11 (2462 MHz)", "1 (2412 MHz)", 1),
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				d, f := newRadioFixture(t)
				f.channels = radio1Full160AndDFSChannels
				f.saved = strings.Replace(f.config, `"channel":"36"`, `"channel":"100"`, 1)
				f.dfsStatus = tc.dfsStatus
				if tc.appliedIW != "" {
					f.appliedIW = tc.appliedIW
				}
				ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
				defer cancel()
				got, err := d.Mutate(ctx, fixtureUpdateRadio(new(100), nil, nil), true)
				assertMutationCode(t, err, "apply_uncertain")
				if got.Applied || !got.SavedConfigurationVerified || got.Verification != "uncertain" {
					t.Fatalf("%s: got %+v, %v", tc.name, got, err)
				}
			})
		}
	})
}

func TestRadioSavedLiveChannelMismatchGuardrails(t *testing.T) {
	t.Run("rejects implicit channel edit when saved and operating channels disagree", func(t *testing.T) {
		d, f := newRadioFixture(t)
		f.iw = strings.ReplaceAll(f.iw, "36 (5180 MHz), width: 80 MHz, center1: 5210 MHz",
			"40 (5200 MHz), width: 80 MHz, center1: 5210 MHz")
		_, err := d.Mutate(t.Context(), fixtureUpdateRadio(nil, nil, new(18)), true)
		assertMutationCode(t, err, "conflict")
		if f.writeCommand != "" {
			t.Fatal("power-only edit under saved/live channel mismatch reached write path")
		}
	})

	t.Run("rejects no-op matching saved channel when radio operates elsewhere", func(t *testing.T) {
		d, f := newRadioFixture(t)
		f.iw = strings.ReplaceAll(f.iw, "36 (5180 MHz), width: 80 MHz, center1: 5210 MHz",
			"40 (5200 MHz), width: 80 MHz, center1: 5210 MHz")
		_, err := d.Mutate(t.Context(), fixtureUpdateRadio(new(36), nil, nil), true)
		assertMutationCode(t, err, "conflict")
		if f.writeCommand != "" {
			t.Fatal("no-op under saved/live channel mismatch reached write path")
		}
	})
}
