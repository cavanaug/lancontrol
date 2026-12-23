package switchcli

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cavanaug/switchctl/internal/firmware"
	"github.com/cavanaug/switchctl/internal/switches"
)

func TestFirmwareUpgradeRoutes(t *testing.T) {
	var out bytes.Buffer
	if err := runAPI(t.Context(), []string{"openapi"}, nil, &out); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/firmware/prepare", "/firmware/deploy", "/firmware/upgrade"} {
		if !strings.Contains(out.String(), `"`+path+`"`) {
			t.Errorf("OpenAPI is missing %s", path)
		}
		route, _, err := findAPIRoute("POST", path)
		if err != nil || canStageSessionRoute(route.apiOperation) {
			t.Errorf("expected a standalone POST route for %s: %v", path, err)
		}
	}
	out.Reset()
	_ = runAPI(t.Context(), []string{"POST", "/firmware/deploy", "--host", "invalid.example", "-d", `{"directory":"upgrade"}`}, nil, &out)
	if !strings.Contains(out.String(), "requires --apply") {
		t.Fatalf("deploy accepted without authorization: %s", &out)
	}
}

func TestFirmwareIsNotATopLevelSubcommand(t *testing.T) {
	var out bytes.Buffer
	err := runWithVersion(t.Context(), []string{"firmware", "--help"}, nil, &out, &out, "test")
	if err == nil || !strings.Contains(err.Error(), "unknown subcommand") {
		t.Fatalf("top-level firmware command = %v, output: %s", err, &out)
	}
}

func TestConsoleInstallReviewsFirmwareBeforeConfirmation(t *testing.T) {
	input, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	xdgHome := t.TempDir()
	for _, tc := range []struct {
		name, source, reply string
		apply               bool
		dataHome            string
		configured          bool
	}{
		{name: "decline latest", source: "image-latest:", reply: "no\n"},
		{name: "confirm latest", source: "image-latest:", reply: "yes\n", apply: true, dataHome: xdgHome},
		{name: "confirmed client file", source: strconv.Quote("client:./local image.bin"), reply: "yes\n", apply: true},
		{name: "ignore relative XDG data home", source: "image-latest:", reply: "yes\n", apply: true, dataHome: "relative-data"},
		{name: "inventory overrides XDG data home", source: "image-latest:", reply: "yes\n", apply: true, dataHome: xdgHome, configured: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			configHome := t.TempDir()
			t.Setenv("XDG_CONFIG_HOME", configHome)
			wantDataHome := filepath.Join(home, ".local", "share")
			if tc.dataHome == xdgHome {
				wantDataHome = xdgHome
			}
			t.Setenv("XDG_DATA_HOME", tc.dataHome)
			backupRoot := filepath.Join(wantDataHome, "switchctl", "backups")
			if tc.configured {
				backupRoot = filepath.Join(t.TempDir(), "firmware backups")
				configDir := filepath.Join(configHome, "lancontrol")
				if err := os.Mkdir(configDir, 0700); err != nil {
					t.Fatal(err)
				}
				contents := "firmware_backup_directory: " + strconv.Quote(backupRoot) + "\ndevices: {}\n"
				if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte(contents), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile("local image.bin", []byte("image"), 0600); err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			service := &consoleFirmwareFixture{}
			c := console{out: &out, stdin: input, promptHost: "openwrt-family:2222",
				in: bufio.NewScanner(strings.NewReader("install source " + tc.source + " destination image: reload\n" + tc.reply)),
				device: &switches.Connection{
					Session: testReadOnlySwitch{}, Services: switches.Services{FirmwareUpgrade: service},
				},
			}
			if err := c.loop(t.Context()); err != nil {
				t.Fatal(err)
			}
			review := strings.Index(out.String(), "SHA-256: fixture-checksum")
			warning := strings.Index(out.String(), "The connection will drop when the device reboots.")
			confirm := strings.Index(out.String(), "[y/N]")
			if review < 0 || warning < review || confirm < warning || (c.device == nil) != tc.apply || (service.deployments == 1) != tc.apply {
				t.Fatalf("expected review before permission to deploy; deployments=%d, output=%q", service.deployments, &out)
			}
			parent := filepath.Join(backupRoot, "switchctl-upgrade-openwrt-family")
			backups, err := filepath.Glob(filepath.Join(parent, "*", "config.tar.gz"))
			if err != nil || (len(backups) == 1) != tc.apply {
				t.Fatalf("local backups = %v, %v", backups, err)
			}
			if tc.apply {
				directory := filepath.Dir(backups[0])
				want := "Firmware submitted to OpenWrt.\nConfiguration backup directory:\n  " + directory + "\n"
				if !strings.Contains(out.String(), want) || strings.Count(out.String(), directory) != 1 {
					t.Fatalf("expected the backup directory once on its own line:\n%s", &out)
				}
				stamp := filepath.Base(filepath.Dir(backups[0]))
				if _, err := time.Parse("2006-01-02-15-04", stamp); err != nil {
					t.Fatalf("unexpected backup directory timestamp: %q", stamp)
				}
				if backup, err := os.ReadFile(backups[0]); err != nil || string(backup) != "fixture backup" {
					t.Fatalf("local backup = %q, %v", backup, err)
				}
			}
		})
	}
}

func TestConsoleInstallPreservesBackupsFromTheSameMinute(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	dataHome := t.TempDir()
	t.Setenv("XDG_DATA_HOME", dataHome)
	parent := filepath.Join(dataHome, "switchctl", "backups", "switchctl-upgrade-openwrt-family")
	minute := time.Now().Truncate(time.Minute)
	for _, stamp := range []time.Time{minute, minute.Add(time.Minute)} {
		directory := filepath.Join(parent, stamp.Format("2006-01-02-15-04"))
		if err := os.MkdirAll(directory, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, "config.tar.gz"), []byte("previous backup"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	c := console{out: &out, promptHost: "openwrt-family",
		device: &switches.Connection{
			Session: testReadOnlySwitch{}, Services: switches.Services{FirmwareUpgrade: &consoleFirmwareFixture{}},
		},
	}
	if err := c.execute(t.Context(), strings.Fields("install source image-latest: now reload")); err != nil {
		t.Fatal(err)
	}
	backups, err := filepath.Glob(filepath.Join(parent, "*-2", "config.tar.gz"))
	if err != nil || len(backups) != 1 || !strings.Contains(out.String(), "\n  "+filepath.Dir(backups[0])+"\n") {
		t.Fatalf("expected a separate backup in a suffixed directory; got %v, %v\n%s", backups, err, &out)
	}
	original := strings.TrimSuffix(filepath.Dir(backups[0]), "-2")
	if data, err := os.ReadFile(filepath.Join(original, "config.tar.gz")); err != nil || string(data) != "previous backup" {
		t.Fatalf("original backup changed: %q, %v", data, err)
	}
}

func TestConsoleInstallNowRequiresExplicitReloadAndKnownSource(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	var out bytes.Buffer
	service := &consoleFirmwareFixture{}
	c := console{out: &out,
		device: &switches.Connection{
			Session: testReadOnlySwitch{}, Services: switches.Services{FirmwareUpgrade: service},
		},
	}
	for _, command := range []string{
		"install source image-latest: destination image: now",
		"install source image-latest: destination image1: now reload",
		"install source image-latest:/image.bin destination image: now reload",
		"install source ./image.bin destination image: now reload",
		"install source flash:/image.bin destination image: now reload",
		"install source image-latest: destination image: now reload --host other.example",
	} {
		if err := c.execute(t.Context(), strings.Fields(command)); err == nil || service.preparations != 0 {
			t.Fatalf("%q: expected rejection before prepare, got %v", command, err)
		}
	}
	if err := c.execute(t.Context(), strings.Fields("install source image-latest: destination image: now reload")); err != nil ||
		service.deployments != 1 || strings.Contains(out.String(), "[y/N]") {
		t.Fatalf("explicit now reload: %v (%s)", err, &out)
	}
	warning := strings.Index(out.String(), "The connection will drop when the device reboots.")
	if handoff := strings.Index(out.String(), "Firmware submitted"); warning < 0 || handoff < warning {
		t.Fatalf("expected a disconnect warning before handoff: %s", &out)
	}
}

func TestConsoleFirmwareAuthorization(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, tc := range []struct {
		name        string
		configuring bool
		pending     bool
		want        string
	}{
		{name: "configuration mode", configuring: true, want: "configuration mode"},
		{name: "pending edit", pending: true, want: "pending changes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service := &consoleFirmwareFixture{}
			c := console{out: io.Discard, configuring: tc.configuring, device: &switches.Connection{
				Session: testReadOnlySwitch{}, Services: switches.Services{FirmwareUpgrade: service},
			}}
			if tc.pending {
				c.plan = &managementIPv4Draft{intent: switches.ManagementIPv4Intent{Mode: new("dhcp")}}
			}
			args := strings.Fields("install source image-latest: destination image: now reload")
			if err := c.execute(t.Context(), args); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("%v: expected %q, got %v", args, tc.want, err)
			}
			if service.preparations != 0 {
				t.Fatal("rejected command began preparing firmware")
			}
		})
	}
}

func TestConsoleFirmwareDiscovery(t *testing.T) {
	var out bytes.Buffer
	c := console{out: &out, device: &switches.Connection{Session: testReadOnlySwitch{}}}
	for _, supported := range []bool{false, true} {
		if supported {
			c.device.Services.FirmwareUpgrade = &consoleFirmwareFixture{}
		}
		out.Reset()
		if err := c.execute(t.Context(), []string{"?"}); err != nil {
			t.Fatal(err)
		}
		line := []rune("install source image-l")
		completions, _ := c.complete(line, len(line))
		if strings.Contains(out.String(), "install source") != supported || (len(completions) == 1) != supported {
			t.Errorf("help and completion should expose install only on supported devices; got %q", completions)
		}
	}
}

func TestConsoleShowsInstalledImagesOnDualSlotSwitch(t *testing.T) {
	var out bytes.Buffer
	c := console{out: &out, device: &switches.Connection{
		Session: testReadOnlySwitch{}, Services: switches.Services{FirmwareBootRead: dualFirmwareFixture{}},
	}}
	if err := c.execute(t.Context(), strings.Fields("show images")); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"image1:", "image2:", "1.00.003", "Running", "Next boot", "Build date"} {
		if !strings.Contains(out.String(), text) {
			t.Errorf("image inventory did not include %q: %s", text, &out)
		}
	}
	if strings.Contains(out.String(), "image-latest:") {
		t.Fatalf("dual-slot switch had an unqualified update source: %s", &out)
	}
}

func TestConsoleDistinguishesUnsupportedImageChecks(t *testing.T) {
	c := console{out: io.Discard, device: &switches.Connection{
		Session: testReadOnlySwitch{}, Services: switches.Services{FirmwareBootRead: dualFirmwareFixture{}},
	}}
	if err := c.execute(t.Context(), strings.Fields("show images available detail")); err == nil || !strings.Contains(err.Error(), "not implemented") {
		t.Fatalf("detail check on unsupported device: %v", err)
	}
}

func TestConsoleFirmwareImageCheckModes(t *testing.T) {
	var out bytes.Buffer
	reader := &firmwareImagesFixture{}
	c := console{out: &out, device: &switches.Connection{Session: testReadOnlySwitch{},
		Services: switches.Services{FirmwareImagesRead: reader}}}
	for _, tc := range []struct {
		command string
		mode    switches.FirmwareImageCheck
		want    []string
	}{
		{"show images", switches.FirmwareImagesInstalled, []string{"Not checked"}},
		{"show images available", switches.FirmwareImagesCatalog, []string{"Release available", "Newer series (separate upgrade)", "26.06.1", "6.12.122"}},
		{"show images available detail", switches.FirmwareImagesDetailed, []string{"Available (packages checked)", "6.12.122"}},
	} {
		out.Reset()
		if err := c.execute(t.Context(), strings.Fields(tc.command)); err != nil || reader.check != tc.mode {
			t.Fatalf("%s used check %v: %v", tc.command, reader.check, err)
		}
		for _, text := range tc.want {
			if !strings.Contains(out.String(), text) {
				t.Errorf("%s: missing %q in %q", tc.command, text, &out)
			}
		}
	}
}

type firmwareImagesFixture struct{ check switches.FirmwareImageCheck }

func (f *firmwareImagesFixture) FirmwareImages(_ context.Context, check switches.FirmwareImageCheck) (switches.FirmwareImageInventory, error) {
	f.check = check
	inventory := switches.FirmwareImageInventory{Running: firmware.ImageBuild{Version: "25.12.6"}}
	if check != switches.FirmwareImagesInstalled {
		inventory.Latest = firmware.ImageBuild{Version: "25.12.7", Kernel: "6.12.122"}
		inventory.Availability = switches.FirmwareAvailable
	}
	if check == switches.FirmwareImagesCatalog {
		inventory.NewerSeries = firmware.ImageBuild{Version: "26.06.1"}
	}
	return inventory, nil
}

type dualFirmwareFixture struct{}

func (dualFirmwareFixture) FirmwareBoot(context.Context) (switches.FirmwareBoot, error) {
	return switches.FirmwareBoot{
		Images:  []switches.FirmwareImage{{ID: "image1", Version: "1.00.003"}, {ID: "image2", Version: "1.00.002"}},
		Current: "image1", NextBoot: "image2",
	}, nil
}

type consoleFirmwareFixture struct {
	preparations, deployments int
}

func (f *consoleFirmwareFixture) PrepareFirmware(_ context.Context, source string, keep bool, image io.ReadWriteSeeker) (*switches.FirmwareUpgradePlan, error) {
	f.preparations++
	if source == switches.FirmwareLatest {
		if _, err := io.WriteString(image, "image"); err != nil {
			return nil, err
		}
	}
	return &switches.FirmwareUpgradePlan{Source: source, Activation: switches.FirmwareFlashAndReboot,
		CurrentBuild: "old", TargetBuild: "new", SHA256: "fixture-checksum", ImageBytes: 5, KeepSettings: keep}, nil
}

func (f *consoleFirmwareFixture) DeployFirmware(_ context.Context, _ switches.FirmwareUpgradePlan, _ io.ReadSeeker, backup func([]byte) error) error {
	f.deployments++
	return backup([]byte("fixture backup"))
}
