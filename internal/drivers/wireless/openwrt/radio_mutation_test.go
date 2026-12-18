package openwrt

import (
	"context"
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
	stations            map[string]string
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
		session:           f,
		identity:          wireless.Device{Board: "glinet,gl-mt6000", Firmware: "25.12.6 r33311-981c978eff"},
		radioWriteCapable: true,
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
	case "radio mutation station check":
		f.stationChecks++
		return f.stations[command], nil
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
	if label != "radio mutation apply" || bootID != mutationBootID {
		f.t.Fatalf("unexpected private operation: %q", label)
	}
	f.writeCommand = command
	if f.writeStatus == "committed" {
		f.iw = strings.ReplaceAll(f.iw, "36 (5180 MHz), width: 80 MHz", "40 (5200 MHz), width: 40 MHz")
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

func TestRadioMutationRejectsUnqualifiedStateAndRequests(t *testing.T) {
	for _, tt := range []struct {
		name, code string
		modify     func(*Device, *radioFixture, *wireless.RadioUpdate)
	}{
		{"firmware", "unsupported", func(d *Device, _ *radioFixture, _ *wireless.RadioUpdate) { d.identity.Firmware += " modified" }},
		{"radio0", "unsupported", func(_ *Device, _ *radioFixture, req *wireless.RadioUpdate) { req.ID = "radio0" }},
		{"auto target", "unsupported", func(_ *Device, _ *radioFixture, req *wireless.RadioUpdate) { req.Channel = new(0) }},
		{"DFS target", "unsupported", func(_ *Device, _ *radioFixture, req *wireless.RadioUpdate) { req.Channel = new(52) }},
		{"160 MHz target", "unsupported", func(_ *Device, _ *radioFixture, req *wireless.RadioUpdate) { req.WidthMHz = new(160) }},
		{"zero-power target", "unsupported", func(_ *Device, _ *radioFixture, req *wireless.RadioUpdate) { req.TxPowerDBm = new(0) }},
		{"country set", "unsupported", func(_ *Device, f *radioFixture, _ *wireless.RadioUpdate) {
			f.config = strings.Replace(f.config, `"band":"5g"`, `"band":"5g","country":"US"`, 1)
		}},
		{"auto saved", "unsupported", func(_ *Device, f *radioFixture, _ *wireless.RadioUpdate) {
			f.config = strings.Replace(f.config, `"channel":"36"`, `"channel":"auto"`, 1)
		}},
		{"VHT mode", "unsupported", func(_ *Device, f *radioFixture, _ *wireless.RadioUpdate) {
			f.config = strings.Replace(f.config, `"HE80"`, `"VHT80"`, 1)
		}},
		{"no IR secondary", "unsupported", func(_ *Device, f *radioFixture, _ *wireless.RadioUpdate) {
			f.channels = strings.Replace(f.channels, `[48] (23.0 dBm)`, `[48] (23.0 dBm) (no IR)`, 1)
		}},
		{"disabled secondary", "unsupported", func(_ *Device, f *radioFixture, _ *wireless.RadioUpdate) {
			f.channels = strings.Replace(f.channels, `[36] (23.0 dBm)`, `[36] (disabled)`, 1)
		}},
		{"radar secondary", "unsupported", func(_ *Device, f *radioFixture, _ *wireless.RadioUpdate) {
			f.channels = strings.Replace(f.channels, `[40] (23.0 dBm)`, `[40] (23.0 dBm) (radar detection)`, 1)
		}},
		{"secondary power", "unsupported", func(_ *Device, _ *radioFixture, req *wireless.RadioUpdate) {
			req.Channel, req.WidthMHz, req.TxPowerDBm = new(48), new(40), new(21)
		}},
		{"pending UCI", "conflict", func(_ *Device, f *radioFixture, _ *wireless.RadioUpdate) { f.config = "stale" }},
		{"operating channel mismatch", "conflict", func(_ *Device, f *radioFixture, _ *wireless.RadioUpdate) {
			f.iw = strings.ReplaceAll(f.iw, "36 (5180 MHz)", "52 (5260 MHz)")
		}},
		{"unreported PHY interface", "conflict", func(_ *Device, f *radioFixture, _ *wireless.RadioUpdate) {
			f.iw = strings.Replace(f.iw, "phy#1", "phy#1\n\tInterface extra\n\t\ttype AP", 1)
		}},
		{"unsafe interface", "conflict", func(_ *Device, f *radioFixture, _ *wireless.RadioUpdate) {
			f.runtime = strings.Replace(f.runtime, "phy1-ap0", "x;bad", 1)
		}},
		{"active station", "conflict", func(_ *Device, f *radioFixture, _ *wireless.RadioUpdate) {
			f.stations["LC_ALL=C iw dev phy1-ap1 station dump"] = "Station 02:00:00:00:00:01 (on phy1-ap1)"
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
	change, err := d.Mutate(t.Context(), fixtureUpdateRadio(new(40), new(40), new(18)), true)
	if err != nil || !change.Changed || !change.Applied || change.Verification == "" || f.stationChecks != 4 {
		t.Fatalf("apply = %+v, %v; station checks = %d", change, err, f.stationChecks)
	}
	syntax := exec.Command("sh", "-n")
	syntax.Stdin = strings.NewReader(f.writeCommand)
	if out, err := syntax.CombinedOutput(); err != nil {
		t.Fatalf("invalid transaction shell: %s, %v", out, err)
	}
	for _, text := range []string{
		"/var/lock/wifictl-wireless", "station dump", "commit wireless", "/sbin/wifi reload",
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

func TestRadioMutationRejectsLastMinuteStationAndReportsUncertainWrite(t *testing.T) {
	for status, want := range map[string]string{
		"busy": "conflict", "stale": "conflict", "stations": "conflict",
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

func TestRadioMutationRechecksStationsInFreshPlan(t *testing.T) {
	d, f := newRadioFixture(t)
	f.beforeRead = func(f *radioFixture) {
		if f.stationChecks == 2 {
			f.stations["LC_ALL=C iw dev phy1-ap1 station dump"] = "Station 02:00:00:00:00:01"
		}
	}
	_, err := d.Mutate(t.Context(), fixtureUpdateRadio(new(40), nil, nil), true)
	assertMutationCode(t, err, "conflict")
	if f.writeCommand != "" || f.stationChecks != 4 {
		t.Fatalf("fresh plan did not check every station dump before apply: %d checks", f.stationChecks)
	}
}

func TestRadioMutationScriptRejectsChangedStateUnderLock(t *testing.T) {
	for _, tt := range []struct {
		name, status, channels, station, iw, afterStageIW string
	}{
		{name: "station appears", status: "stations\n", station: "Station 02:00:00:00:00:01"},
		{name: "channel becomes restricted", status: "stale\n",
			channels: strings.Replace(radioFixtureChannels, "5200 MHz [40] (23.0 dBm)", "5200 MHz [40] (23.0 dBm) (no IR)", 1)},
		{name: "AP mode changed", status: "stale\n", iw: strings.Replace(radioFixtureIW, "type AP", "type managed", 1)},
		{name: "channel changed", status: "stale\n", iw: strings.Replace(radioFixtureIW, "channel 36", "channel 40", 1)},
		{name: "frequency changed", status: "stale\n", iw: strings.Replace(radioFixtureIW, "(5180 MHz)", "(5200 MHz)", 1)},
		{name: "width changed", status: "stale\n", iw: strings.Replace(radioFixtureIW, "width: 80 MHz", "width: 40 MHz", 1)},
		{name: "width changed after staging", afterStageIW: strings.Replace(radioFixtureIW, "width: 80 MHz", "width: 40 MHz", 1)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			testRadioMutationScript(t, tt.status, tt.channels, tt.station, tt.iw, tt.afterStageIW)
		})
	}
}

func TestRadioMutationScriptCommitsWithUnchangedLiveState(t *testing.T) {
	testRadioMutationScript(t, "committed\n", "", "", "", "")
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
	f.writeStatus = "stations"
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
