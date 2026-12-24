package openwrt

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cavanaug/switchctl/internal/wireless"
)

const radioFixtureConfig = `{"radio0":{"type":"wifi-device","driver":"mac80211","band":"2g","anonymous":false,"channel":"11","htmode":"HE20"},
"radio1":{"type":"wifi-device","driver":"mac80211","band":"5g","anonymous":false,"channel":"36","htmode":"HE80"}}`

const radioFixtureRuntime = `{"radio0":{"up":true,"pending":false,"interfaces":[{"section":"main0","ifname":"phy0-ap0","mode":"ap"}]},
"radio1":{"up":true,"pending":false,"interfaces":[{"section":"main1","ifname":"phy1-ap0","mode":"ap"},{"section":"guest","ifname":"phy1-ap1","mode":"ap"}]}}`

const radioFixtureIW = `phy#1
	Interface phy1-ap0
		type AP
		channel 36 (5180 MHz), width: 80 MHz, center1: 5210 MHz
		txpower 23.00 dBm
	Interface phy1-ap1
		type AP
		channel 36 (5180 MHz), width: 80 MHz, center1: 5210 MHz
		txpower 23.00 dBm
phy#0
	Interface phy0-ap0
		type AP
		channel 11 (2462 MHz), width: 20 MHz, center1: 2462 MHz
		txpower 20.00 dBm`

const radioFixtureChannels = `		* 5180 MHz [36] (23.0 dBm)
		* 5200 MHz [40] (23.0 dBm)
		* 5220 MHz [44] (20.0 dBm)
		* 5240 MHz [48] (23.0 dBm)`

type radioFixture struct {
	t                   *testing.T
	config, saved       string
	runtime, iw, actual string
	channels            string
	appliedIW           string
	dfsStatus           string
	regulatory          string
	appliedRegulatory   string
	stations            map[string]string
	stationError        error
	commands            []string
	stationChecks       int
	beforeRead          func(*radioFixture)
	writeCommand        string
	writeStatus         string
	writeError          error
}

func newRadioFixture(t *testing.T) (*Device, *radioFixture) {
	t.Helper()
	f := &radioFixture{
		t: t, config: radioFixtureConfig, runtime: radioFixtureRuntime,
		iw: radioFixtureIW, channels: radioFixtureChannels, stations: make(map[string]string),
		writeStatus: "committed",
	}
	return &Device{
		session:          f,
		identity:         wireless.Device{Board: "glinet,gl-mt6000", Firmware: "25.12.6 r33311-981c978eff"},
		radioWriteRadios: map[string]bool{"radio0": true, "radio1": true},
	}, f
}

func (f *radioFixture) Read(_ context.Context, label, command string) (string, error) {
	f.commands = append(f.commands, command)
	switch label {
	case "radio mutation configuration":
		if f.beforeRead != nil {
			f.beforeRead(f)
		}
		config := f.config
		if f.writeCommand != "" && f.saved != "" {
			config = f.saved
		}
		if config == "stale" {
			return config, nil
		}
		return wifiFixtureHash + " " + networkFixtureHash + " " + mutationBootID + "\n" + config, nil
	case "WLAN mutation runtime":
		return f.runtime, nil
	case "wireless interface state":
		return f.iw, nil
	case "regulatory channel restrictions":
		return f.channels, nil
	case "effective regulatory domain":
		return f.regulatory, nil
	case "regulatory country list":
		return `{"results":[{"code":"US"}]}`, nil
	case "radio radar check":
		return f.dfsStatus, nil
	case "radio mutation station count":
		f.stationChecks++
		return f.stations[command], f.stationError
	case "radio mutation transmit power":
		if f.actual == "" {
			return "\ttxpower 23.00 dBm\n", nil
		}
		return f.actual, nil
	default:
		f.t.Fatalf("unexpected radio read: %q", label)
		return "", nil
	}
}

func (f *radioFixture) RunTransaction(ctx context.Context, label, bootID, command string, verify func(context.Context, string)) (string, error) {
	if (label != "radio mutation apply" && label != "regulatory apply") || bootID != mutationBootID {
		f.t.Fatalf("unexpected private operation: %q", label)
	}
	f.writeCommand = command
	if f.writeStatus == "committed" && f.appliedRegulatory != "" {
		f.regulatory = f.appliedRegulatory
	}
	if f.writeStatus == "committed" && f.appliedIW != "" {
		f.iw = f.appliedIW
	} else if f.writeStatus == "committed" {
		if strings.Contains(command, `"radio1", "channel", "40"`) {
			f.iw = strings.ReplaceAll(f.iw, "36 (5180 MHz)", "40 (5200 MHz)")
		}
		if strings.Contains(command, `"radio1", "htmode", "HE40"`) {
			f.iw = strings.ReplaceAll(f.iw, "width: 80 MHz, center1: 5210", "width: 40 MHz, center1: 5190")
		}
	}
	if f.writeError == nil {
		verify(ctx, f.writeStatus)
	}
	return f.writeStatus, f.writeError
}

func (*radioFixture) Close() {}

func fixtureUpdateRadio(channel, width, power *int) wireless.Mutation {
	return wireless.Mutation{
		Version: 1, Operation: wireless.UpdateRadio,
		Radio: &wireless.RadioUpdate{ID: "radio1", Channel: channel, WidthMHz: width, TxPowerDBm: power},
	}
}

func TestRadio0ChangesChannelWidthAndPowerWithClients(t *testing.T) {
	d, f := newRadioFixture(t)
	f.config = strings.Replace(f.config, `"htmode":"HE20"`, `"htmode":"HT20","country":"US"`, 1)
	f.channels = `	* 2432 MHz [5] (20.0 dBm)
	* 2452 MHz [9] (18.0 dBm)
	* 2462 MHz [11] (20.0 dBm)`
	f.saved = strings.Replace(f.config, `"channel":"11","htmode":"HT20"`, `"channel":"5","htmode":"HT40","txpower":"17"`, 1)
	f.appliedIW = strings.Replace(f.iw, "11 (2462 MHz), width: 20 MHz, center1: 2462 MHz", "5 (2432 MHz), width: 40 MHz, center1: 2442 MHz", 1)
	f.actual = "\ttxpower 17.00 dBm\n"
	f.stations["LC_ALL=C iw dev phy0-ap0 station dump"] = "Station 02:00:00:00:00:01 (on phy0-ap0)"
	request := fixtureUpdateRadio(new(5), new(40), new(17))
	request.Radio.ID = "radio0"
	for _, apply := range []bool{false, true} {
		got, err := d.Mutate(t.Context(), request, apply)
		if err != nil || !got.Changed || got.Applied != apply || got.Proposed == nil || got.Proposed.ID != "radio0" ||
			got.AssociatedStations == nil || *got.AssociatedStations != 1 || (f.writeCommand != "") != apply {
			t.Fatalf("apply=%t: %+v, %v", apply, got, err)
		}
	}
	if !strings.Contains(f.writeCommand, `"radio0", "htmode", "HT40"`) || strings.Contains(f.writeCommand, `c.set("wireless", "radio1"`) {
		t.Fatal("the transaction must preserve HT mode and edit only radio0")
	}
}

func TestRadio0RejectsInvalid40MHzCombination(t *testing.T) {
	for _, flag := range []string{"(no IR)", "(no HT40-)", ""} {
		t.Run("secondary "+flag, func(t *testing.T) {
			d, f := newRadioFixture(t)
			f.channels = `	* 2432 MHz [5] (20.0 dBm)
	* 2452 MHz [9] (18.0 dBm) ` + flag
			request := fixtureUpdateRadio(new(5), new(40), new(17))
			if flag == "" {
				request.Radio.TxPowerDBm = new(19)
			}
			request.Radio.ID = "radio0"
			_, err := d.Mutate(t.Context(), request, true)
			assertMutationCode(t, err, "unsupported")
			if f.writeCommand != "" {
				t.Fatal("disallowed 40 MHz block reached the write path")
			}
		})
	}
}

func TestRadio0CanWriteWidthAfterCoexistenceFallback(t *testing.T) {
	d, f := newRadioFixture(t)
	f.config = strings.Replace(f.config, `"htmode":"HE20"`, `"htmode":"HE40"`, 1)
	f.saved = radioFixtureConfig
	f.channels = `	* 2442 MHz [7] (20.0 dBm)
	* 2462 MHz [11] (20.0 dBm)`
	request := fixtureUpdateRadio(nil, new(20), nil)
	request.Radio.ID = "radio0"
	got, err := d.Mutate(t.Context(), request, true)
	if err != nil || !got.Changed || !got.Applied || !strings.Contains(f.writeCommand, `"radio0", "htmode", "HE20"`) {
		t.Fatalf("change from coexistence fallback = %+v, %v", got, err)
	}
}

func TestRadioMutationPreviewAndNoOp(t *testing.T) {
	d, f := newRadioFixture(t)
	change, err := d.Mutate(t.Context(), fixtureUpdateRadio(new(40), new(20), new(19)), false)
	if err != nil || change.Resource != "radio" || !change.Changed || change.Applied || f.writeCommand != "" || f.stationChecks != 2 {
		t.Fatalf("preview = %+v, %v; station checks = %d", change, err, f.stationChecks)
	}
	change, err = d.Mutate(t.Context(), fixtureUpdateRadio(new(36), new(80), nil), true)
	if err != nil || change.Changed || change.Applied || change.Verification == "" || f.writeCommand != "" {
		t.Fatalf("no-op = %+v, %v", change, err)
	}
}

func TestRadioMutationNoOpWhileStationsAreAssociated(t *testing.T) {
	d, f := newRadioFixture(t)
	f.stations["LC_ALL=C iw dev phy1-ap1 station dump"] = "Station 02:00:00:00:00:01 (on phy1-ap1)"
	for _, apply := range []bool{false, true} {
		change, err := d.Mutate(t.Context(), fixtureUpdateRadio(new(36), new(80), nil), apply)
		if err != nil || change.Changed || change.Applied || change.Verification == "" ||
			f.writeCommand != "" || f.stationChecks != 0 {
			t.Fatalf("apply=%t, no-op = %+v, %v; station checks = %d", apply, change, err, f.stationChecks)
		}
	}
}

func TestRadioMutationPreviewsAndAppliesWithStations(t *testing.T) {
	for _, tc := range []struct {
		name, proposed string
		request        wireless.Mutation
		old, saved     string
	}{
		{
			name: "channel only", proposed: `{"id":"radio1","channel":40,"width_mhz":80,"tx_power_dbm":18}`,
			request: fixtureUpdateRadio(new(40), nil, nil), old: `"channel":"36"`, saved: `"channel":"40"`,
		},
		{
			name: "power only", proposed: `{"id":"radio1","channel":36,"width_mhz":80,"tx_power_dbm":17}`,
			request: fixtureUpdateRadio(nil, nil, new(17)), old: `"txpower":"18"`, saved: `"txpower":"17"`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, f := newRadioFixture(t)
			f.config = strings.Replace(f.config, `"htmode":"HE80"`, `"htmode":"HE80","txpower":"18"`, 1)
			f.saved = strings.Replace(f.config, tc.old, tc.saved, 1)
			f.actual = "\ttxpower 17.00 dBm\n"
			f.stations["LC_ALL=C iw dev phy1-ap0 station dump"] = "Station 02:00:00:00:00:01 (on phy1-ap0)\n\tinactive time:\t0 ms"
			change, err := d.Mutate(t.Context(), tc.request, false)
			if err != nil || !change.Changed || change.Applied || f.writeCommand != "" || f.stationChecks != 2 {
				t.Fatalf("busy preview = %+v, %v; station checks = %d", change, err, f.stationChecks)
			}
			body, err := json.Marshal(change)
			if err != nil || !strings.Contains(string(body), `"proposed":`+tc.proposed) ||
				!strings.Contains(string(body), `"associated_stations":1`) ||
				strings.Contains(string(body), "02:00:00:00:00:01") {
				t.Fatalf("preview response = %s, %v", body, err)
			}
			change, err = d.Mutate(t.Context(), tc.request, true)
			if err != nil || !change.Changed || !change.Applied || !change.SavedConfigurationVerified || change.Verification == "" ||
				change.AssociatedStations == nil || *change.AssociatedStations != 1 || f.writeCommand == "" {
				t.Fatalf("apply with stations = %+v, %v", change, err)
			}
		})
	}
}

func TestRadioMutationOmitsUnavailableAdvisoryCount(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"unrecognized output", nil},
		{"station dump failed", errors.New("fixture station read failure")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, f := newRadioFixture(t)
			f.stations["LC_ALL=C iw dev phy1-ap0 station dump"] = "Station 02:00:00:00:00:01 (on phy1-ap0)"
			f.stations["LC_ALL=C iw dev phy1-ap1 station dump"] = "unexpected output"
			f.stationError = tc.err
			f.saved = strings.ReplaceAll(strings.ReplaceAll(f.config, `"channel":"36"`, `"channel":"40"`), `"HE80"`, `"HE40"`)
			for _, apply := range []bool{false, true} {
				change, err := d.Mutate(t.Context(), fixtureUpdateRadio(new(40), new(40), nil), apply)
				if err != nil || !change.Changed || change.Applied != apply || change.AssociatedStations != nil ||
					(f.writeCommand != "") != apply {
					t.Fatalf("apply=%t: change = %+v, %v", apply, change, err)
				}
			}
		})
	}
}

func TestRadioMutationRejectsUnqualifiedStateAndRequests(t *testing.T) {
	for _, tt := range []struct {
		name, code string
		modify     func(*Device, *radioFixture, *wireless.RadioUpdate)
	}{
		{"unlisted firmware with verified-only", "unsupported", func(d *Device, _ *radioFixture, _ *wireless.RadioUpdate) {
			d.identity.Firmware += " modified"
			d.verifiedOnly = true
		}},
		{"unqualified radio", "unsupported", func(_ *Device, _ *radioFixture, req *wireless.RadioUpdate) { req.ID = "radio2" }},
		{"auto target", "unsupported", func(_ *Device, _ *radioFixture, req *wireless.RadioUpdate) { req.Channel = new(0) }},
		{"DFS target", "unsupported", func(_ *Device, _ *radioFixture, req *wireless.RadioUpdate) { req.Channel = new(52) }},
		{"160 MHz target", "unsupported", func(_ *Device, _ *radioFixture, req *wireless.RadioUpdate) { req.WidthMHz = new(160) }},
		{"zero-power target", "unsupported", func(_ *Device, _ *radioFixture, req *wireless.RadioUpdate) { req.TxPowerDBm = new(0) }},
		{"auto saved", "unsupported", func(_ *Device, f *radioFixture, _ *wireless.RadioUpdate) {
			f.config = strings.Replace(f.config, `"channel":"36"`, `"channel":"auto"`, 1)
		}},
		{"VHT mode", "unsupported", func(_ *Device, f *radioFixture, _ *wireless.RadioUpdate) {
			f.config = strings.Replace(f.config, `"HE80"`, `"VHT80"`, 1)
		}},
		{"no IR secondary", "unsupported", func(_ *Device, f *radioFixture, _ *wireless.RadioUpdate) {
			f.channels = strings.Replace(f.channels, `[36] (23.0 dBm)`, `[36] (23.0 dBm) (no IR)`, 1)
		}},
		{"disabled secondary", "unsupported", func(_ *Device, f *radioFixture, _ *wireless.RadioUpdate) {
			f.channels = strings.Replace(f.channels, `[36] (23.0 dBm)`, `[36] (disabled)`, 1)
		}},
		{"radar secondary", "unsupported", func(_ *Device, f *radioFixture, _ *wireless.RadioUpdate) {
			f.channels = strings.Replace(f.channels, `[40] (23.0 dBm)`, "[40] (23.0 dBm) (radar detection)\n\t\t DFS state: unavailable", 1)
		}},
		{"secondary power", "unsupported", func(_ *Device, _ *radioFixture, req *wireless.RadioUpdate) {
			req.Channel, req.WidthMHz, req.TxPowerDBm = new(48), new(40), new(21)
		}},
		{"pending UCI", "conflict", func(_ *Device, f *radioFixture, _ *wireless.RadioUpdate) { f.config = "stale" }},
		{"inconsistent operating channel block", "conflict", func(_ *Device, f *radioFixture, _ *wireless.RadioUpdate) {
			f.iw = strings.ReplaceAll(f.iw, "36 (5180 MHz)", "52 (5260 MHz)")
		}},
		{"unreported PHY interface", "conflict", func(_ *Device, f *radioFixture, _ *wireless.RadioUpdate) {
			f.iw = strings.Replace(f.iw, "phy#1", "phy#1\n\tInterface extra\n\t\ttype AP", 1)
		}},
		{"unsafe interface", "conflict", func(_ *Device, f *radioFixture, _ *wireless.RadioUpdate) {
			f.runtime = strings.Replace(f.runtime, "phy1-ap0", "x;bad", 1)
		}},
		{"mesh topology", "conflict", func(_ *Device, f *radioFixture, _ *wireless.RadioUpdate) {
			f.iw = strings.Replace(f.iw, "type AP", "type mesh point", 1)
			f.runtime = strings.Replace(f.runtime, `"ifname":"phy1-ap0","mode":"ap"`, `"ifname":"phy1-ap0","mode":"mesh"`, 1)
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d, f := newRadioFixture(t)
			req := fixtureUpdateRadio(new(40), new(40), nil)
			tt.modify(d, f, req.Radio)
			_, err := d.Mutate(t.Context(), req, true)
			assertMutationCode(t, err, tt.code)
			if f.writeCommand != "" {
				t.Fatal("unqualified request reached the write path")
			}
		})
	}
}

func TestRadioMutationChecksFreshStateAndVerifiesAppliedFields(t *testing.T) {
	d, f := newRadioFixture(t)
	f.saved = strings.ReplaceAll(strings.ReplaceAll(f.config, `"channel":"36"`, `"channel":"40"`), `"HE80"`, `"HE40","txpower":"18"`)
	f.actual = "\ttxpower 18.00 dBm\n"
	f.stations["LC_ALL=C iw dev phy1-ap1 station dump"] = "Station 02:00:00:00:00:01 (on phy1-ap1)"
	change, err := d.Mutate(t.Context(), fixtureUpdateRadio(new(40), new(40), new(18)), true)
	if err != nil || !change.Changed || !change.Applied || change.Verification == "" ||
		change.AssociatedStations == nil || *change.AssociatedStations != 1 || f.stationChecks != 2 {
		t.Fatalf("apply = %+v, %v; station checks = %d", change, err, f.stationChecks)
	}
	syntax := exec.Command("sh", "-n")
	syntax.Stdin = strings.NewReader(f.writeCommand)
	if out, err := syntax.CombinedOutput(); err != nil {
		t.Fatalf("invalid transaction shell: %s, %v", out, err)
	}
	for _, text := range []string{
		"/var/lock/wifictl-wireless", "commit wireless", "/sbin/wifi reload",
		`"radio1", "channel", "40"`, `"radio1", "htmode", "HE40"`, `"radio1", "txpower", "18"`,
	} {
		if !strings.Contains(f.writeCommand, text) {
			t.Fatalf("missing transaction evidence: %s", text)
		}
	}
	if strings.Contains(f.writeCommand, `"radio0",`) {
		t.Fatal("transaction can edit radio0")
	}
}

func TestRadioMutationReportsPreWriteConflictsAndUncertainWrites(t *testing.T) {
	for status, want := range map[string]string{
		"busy": "conflict", "stale": "conflict",
		"reload_failed": "apply_uncertain", "committed": "apply_uncertain", "": "apply_uncertain",
	} {
		t.Run(status, func(t *testing.T) {
			d, f := newRadioFixture(t)
			f.writeStatus = status
			if status == "" {
				f.writeError = errors.New(mutationFixtureKey)
			}
			change, err := d.Mutate(t.Context(), fixtureUpdateRadio(new(40), new(40), nil), true)
			assertMutationCode(t, err, want)
			if f.writeCommand == "" || change.Applied || (want == "apply_uncertain" && change.Verification != "uncertain") {
				t.Fatalf("unexpected apply result: %+v", change)
			}
		})
	}
}

func TestRadioMutationRechecksTopologyInFreshPlan(t *testing.T) {
	d, f := newRadioFixture(t)
	reads := 0
	f.beforeRead = func(f *radioFixture) {
		reads++
		if reads == 2 {
			f.iw = strings.Replace(f.iw, "type AP", "type managed", 1)
		}
	}
	_, err := d.Mutate(t.Context(), fixtureUpdateRadio(new(40), nil, nil), true)
	assertMutationCode(t, err, "conflict")
	if f.writeCommand != "" || reads != 2 {
		t.Fatalf("fresh plan did not stop for a topology change: %d reads", reads)
	}
}

func TestRadioMutationScriptRejectsChangedStateUnderLock(t *testing.T) {
	for _, tt := range []struct {
		name, status, channels, iw, afterStageIW string
	}{
		{name: "channel becomes restricted", status: "stale\n",
			channels: strings.Replace(radioFixtureChannels, "5200 MHz [40] (23.0 dBm)", "5200 MHz [40] (23.0 dBm) (no IR)", 1)},
		{name: "AP mode changed", status: "stale\n", iw: strings.Replace(radioFixtureIW, "type AP", "type managed", 1)},
		{name: "channel changed", status: "stale\n", iw: strings.Replace(radioFixtureIW, "channel 36", "channel 40", 1)},
		{name: "frequency changed", status: "stale\n", iw: strings.Replace(radioFixtureIW, "(5180 MHz)", "(5200 MHz)", 1)},
		{name: "width changed", status: "stale\n", iw: strings.Replace(radioFixtureIW, "width: 80 MHz", "width: 40 MHz", 1)},
		{name: "width changed after staging", afterStageIW: strings.Replace(radioFixtureIW, "width: 80 MHz", "width: 40 MHz", 1)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			testRadioMutationScript(t, tt.status, tt.channels, "", tt.iw, tt.afterStageIW)
		})
	}
}

func TestRadioMutationScriptCommitsWithUnchangedLiveState(t *testing.T) {
	testRadioMutationScript(t, "committed\n", "", "", "", "")
}

func TestRadioMutationScriptCommitsWithAssociatedStations(t *testing.T) {
	testRadioMutationScript(t, "committed\n", "", "Station 02:00:00:00:00:01 (on phy1-ap1)\n\tinactive time:\t0 ms", "", "")
}

func testRadioMutationScript(t *testing.T, status, channels, station, iw, afterStageIW string) {
	t.Helper()
	if channels == "" {
		channels = radioFixtureChannels
	}
	if iw == "" {
		iw = radioFixtureIW
	}
	d, f := newRadioFixture(t)
	f.writeStatus = "stale"
	_, err := d.Mutate(t.Context(), fixtureUpdateRadio(new(40), nil, nil), true)
	assertMutationCode(t, err, "conflict")

	dir := t.TempDir()
	lock := filepath.Join(dir, "lock")
	marker := filepath.Join(dir, "staged")
	commitMarker := filepath.Join(dir, "committed")
	script := strings.NewReplacer(
		"/var/lock/wifictl-wireless", lock,
		wlanPendingCheck, "true",
		wlanBaselineCommand, `printf '%s' "$FIXTURE_BASELINE"`,
		"/sbin/wifi reload", "fixture_reload",
	).Replace(f.writeCommand)
	stubs := `
report() { printf '%s\n' "$1"; }
sha256sum() {
  if command -v shasum >/dev/null 2>&1; then shasum -a 256; else command sha256sum; fi
}
ubus() { :; }
ucode() {
  case "$2" in
    *'c.save("wireless")'*) touch "$FIXTURE_MARKER"; return 0;;
    *) printf '%s' "$FIXTURE_RUNTIME";;
  esac
}
iw() {
  case "$*" in
    'dev') [ -d "$FIXTURE_LOCK" ] || return 1
      if [ -f "$FIXTURE_MARKER" ] && [ -n "$FIXTURE_AFTER_STAGE_IW" ]; then printf '%s\n' "$FIXTURE_AFTER_STAGE_IW"
      else printf '%s\n' "$FIXTURE_IW"; fi;;
    'phy phy1 info') printf '%s\n' "$FIXTURE_CHANNELS";;
    'dev phy1-ap0 station dump') [ -d "$FIXTURE_LOCK" ];;
    'dev phy1-ap1 station dump') [ -d "$FIXTURE_LOCK" ] || return 1
      printf '%s\n' "$FIXTURE_STATION";;
    *) return 1;;
  esac
}
uci() {
  case "$*" in
    *' show wireless') printf '%s\n' 'wireless.radio1=wifi-device';;
    *' commit wireless') [ -d "$FIXTURE_LOCK" ] && touch "$FIXTURE_COMMIT_MARKER";;
    *) return 1;;
  esac
}
fixture_reload() { [ -f "$FIXTURE_COMMIT_MARKER" ]; }
`
	cmd := exec.CommandContext(t.Context(), "sh", "-s")
	cmd.Stdin = strings.NewReader(stubs + script)
	cmd.Env = append(os.Environ(),
		"FIXTURE_LOCK="+lock,
		"FIXTURE_MARKER="+marker,
		"FIXTURE_COMMIT_MARKER="+commitMarker,
		"FIXTURE_BASELINE="+wifiFixtureHash+" "+networkFixtureHash+" "+mutationBootID,
		"FIXTURE_RUNTIME="+radioFixtureRuntime,
		"FIXTURE_IW="+iw,
		"FIXTURE_AFTER_STAGE_IW="+afterStageIW,
		"FIXTURE_CHANNELS="+channels,
		"FIXTURE_STATION="+station,
	)
	output, err := cmd.CombinedOutput()
	_, stagedErr := os.Stat(marker)
	_, committedErr := os.Stat(commitMarker)
	switch {
	case status == "committed\n":
		if err != nil || string(output) != status || stagedErr != nil || committedErr != nil {
			t.Fatalf("expected commit: output %q, exit %v, staged marker %v, committed marker %v", output, err, stagedErr, committedErr)
		}
	case afterStageIW == "":
		if err != nil || string(output) != status || !errors.Is(stagedErr, os.ErrNotExist) {
			t.Fatalf("expected rejection before staging: output %q, exit %v, staged marker %v", output, err, stagedErr)
		}
	default:
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 || len(output) != 0 || stagedErr != nil {
			t.Fatalf("expected rejection after private staging: output %q, exit %v, staged marker %v", output, err, stagedErr)
		}
	}
	if status != "committed\n" && !errors.Is(committedErr, os.ErrNotExist) {
		t.Fatalf("transaction reached commit after the radio state changed: %v", committedErr)
	}
	if _, err := os.Stat(lock); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("transaction did not release the lock: %v", err)
	}
}
