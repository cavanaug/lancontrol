package openwrt

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cavanaug/switchctl/internal/switches"
)

func TestFirmwareUpgradePinsImageAndBacksUpBeforeDeploy(t *testing.T) {
	for _, tc := range []struct {
		name, source string
		changed      bool
		rejected     bool
		lost         bool
		noSpace      bool
		otherDevice  bool
		sameBuild    bool
	}{
		{name: "local", source: switches.FirmwareFile},
		{name: "latest", source: switches.FirmwareLatest},
		{name: "changed bytes", source: switches.FirmwareFile, changed: true},
		{name: "compatibility check", source: switches.FirmwareFile, rejected: true},
		{name: "lost handoff", source: switches.FirmwareFile, lost: true},
		{name: "insufficient staging space", source: switches.FirmwareFile, noSpace: true},
		{name: "different device", source: switches.FirmwareFile, otherDevice: true},
		{name: "package-only update", source: switches.FirmwareLatest, sameBuild: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			image, err := os.CreateTemp(t.TempDir(), "image")
			if err != nil {
				t.Fatal(err)
			}
			defer image.Close()
			if tc.source == switches.FirmwareFile {
				if _, err := image.Write(fixtureImage); err != nil {
					t.Fatal(err)
				}
			}
			link := &firmwareFixture{sameBuild: tc.sameBuild}
			device := firmwareDevice{session: link}
			plan, err := device.PrepareFirmware(t.Context(), tc.source, true, image)
			if err != nil || plan == nil || plan.TargetBuild != link.targetBuild() || plan.ImageBytes != int64(len(fixtureImage)) {
				t.Fatalf("prepare = %+v, %v", plan, err)
			}
			if link.flashes != 0 || link.cleanups != 1 {
				t.Fatalf("prepare flashed or left the staging directory: %+v", link)
			}
			if tc.changed {
				if _, err := image.WriteAt([]byte("Q"), 0); err != nil {
					t.Fatal(err)
				}
			}
			link.reject, link.lost = tc.rejected, tc.lost
			link.noSpace, link.otherDevice = tc.noSpace, tc.otherDevice
			err = device.DeployFirmware(t.Context(), *plan, image, func(backup []byte) error {
				if link.flashes != 0 || !bytes.Equal(backup, []byte{0x1f, 0x8b, 1}) {
					t.Fatalf("backup order or bytes incorrect: %v", backup)
				}
				link.saved = true
				return nil
			})
			switch {
			case tc.changed || tc.rejected || tc.noSpace || tc.otherDevice:
				if err == nil || link.flashes != 0 || link.saved {
					t.Fatalf("unsafe deploy: %+v, %v", link, err)
				}
			case tc.lost:
				if !errors.Is(err, switches.ErrApplyUncertain) || link.flashes != 1 || link.cleanups != 1 {
					t.Fatalf("unconfirmed handoff: %+v, %v", link, err)
				}
			default:
				if err != nil || link.flashes != 1 || !link.saved {
					t.Fatalf("deploy: %+v, %v", link, err)
				}
			}
		})
	}
}

func TestFirmwareImagesOnlyChecksAttendedMetadataOnRequest(t *testing.T) {
	link := &firmwareFixture{checkReport: `Version-from   25.12.6 r33311-981c978eff (kernel 6.12.112)
Version-to     25.12.7 r33999-abcdef0123 (kernel 6.12.122)
Build-at       2026-12-18T16:48:45Z (~39 hours ago)
It is safe to proceed with an upgrade

owut-status 0`}
	device := firmwareDevice{session: link}
	images, err := device.FirmwareImages(t.Context(), switches.FirmwareImagesInstalled)
	if err != nil || images.Running.Version != "25.12.6" ||
		images.Running.Revision != "r33311-981c978eff" || images.Running.Kernel != "6.12.112" ||
		images.Running.BuiltAt.Format(time.DateOnly) != "2026-10-17" ||
		images.Latest.Version != "" || link.checks != 0 {
		t.Fatalf("running image inventory = %+v, %v; checks %d", images, err, link.checks)
	}
	images, err = device.FirmwareImages(t.Context(), switches.FirmwareImagesDetailed)
	if err != nil || images.Availability != switches.FirmwareAvailable ||
		images.Latest.Version != "25.12.7" ||
		images.Latest.Revision != "r33999-abcdef0123" || images.Latest.Kernel != "6.12.122" ||
		images.Latest.BuiltAt.Format(time.DateOnly) != "2026-12-18" ||
		link.checks != 1 || link.flashes != 0 || link.cleanups != 0 {
		t.Fatalf("checked image inventory = %+v, %v; calls %+v", images, err, link)
	}
}

func TestAttendedFirmwareCheckStatus(t *testing.T) {
	const target = "Version-to     25.12.6 r33311-981c978eff (kernel 6.12.112)\n"
	for _, tc := range []struct {
		report string
		want   switches.FirmwareAvailability
		fail   bool
	}{
		{"owut-missing", switches.FirmwareUnavailable, false},
		{target + "There are no changes, upgrade not necessary\nowut-status 0", switches.FirmwareUpToDate, false},
		{target + "WARNING: Checks reveal package downgrades, upgrade still possible with '--force'\nowut-status 0", switches.FirmwareBlocked, false},
		{target + "It is safe to proceed with an upgrade\nowut-status 0", switches.FirmwareAvailable, false},
		{target + "owut-status 0", switches.FirmwareNotChecked, true},
		{"owut-status 1", switches.FirmwareNotChecked, true},
	} {
		build, status, err := parseAttendedFirmwareCheck(tc.report)
		if (err != nil) != tc.fail || status != tc.want || !build.BuiltAt.IsZero() {
			t.Errorf("check %q = %+v, %s, %v", tc.report, build, status, err)
		}
	}
}

var fixtureImage = []byte("synthetic firmware fixture")

type firmwareFixture struct {
	reject, lost, saved, noSpace, otherDevice, sameBuild, installing bool
	flashes, cleanups, checks                                        int
	checkReport                                                      string
}

func (f *firmwareFixture) targetBuild() string {
	if f.sameBuild {
		return "25.12.6 r33311-981c978eff"
	}
	return "25.12.7 r33999-abcdef0123"
}

func (f *firmwareFixture) Read(_ context.Context, _, _ string) (string, error) {
	mac := "02:00:00:00:00:ab"
	if f.otherDevice {
		mac = "02:00:00:00:00:cd"
	}
	return `12345678-1234-4321-abcd-0123456789ab
` + mac + `
{"model":"GL.iNet GL-MT6000","board_name":"glinet,gl-mt6000","kernel":"6.12.112","release":{"distribution":"OpenWrt","version":"25.12.6","revision":"r33311-981c978eff","builddate":"1792273538"}}`, nil
}

func (f *firmwareFixture) Transfer(_ context.Context, label, boot, script string, input io.Reader, output io.Writer) error {
	if boot != "12345678-1234-4321-abcd-0123456789ab" {
		return errors.New("missing boot guard")
	}
	var response string
	switch label {
	case "attended firmware check":
		if !strings.Contains(script, "owut check --verbose") || strings.Contains(script, "owut download") ||
			strings.Contains(script, "sysupgrade") || input != nil {
			return errors.New("not a metadata-only check")
		}
		f.checks++
		response = f.checkReport
	case "firmware staging lock":
		response = "locked"
	case "firmware staging cleanup":
		if !f.installing {
			f.cleanups++
		}
	case "firmware upload capacity", "attended firmware readiness":
		response = "ready"
		if f.noSpace {
			response = "space"
		}
	case "firmware upload":
		if f.noSpace {
			panic("upload started without sufficient staging space")
		}
		data, err := io.ReadAll(input)
		if err != nil || !bytes.Equal(data, fixtureImage) || !strings.Contains(script, "MemAvailable") {
			return errors.New("unexpected upload")
		}
	case "attended firmware download":
		if !strings.Contains(script, "owut download") {
			return errors.New("not a prepare-only download")
		}
		response = string(fixtureImage)
	case "firmware validation":
		if f.reject || !strings.Contains(script, "/sbin/sysupgrade --test") ||
			!strings.Contains(script, "sha256sum") {
			return errors.New("unvalidated firmware")
		}
		version, revision, _ := strings.Cut(f.targetBuild(), " ")
		response = `{"supported_devices":["glinet,gl-mt6000"],"version":{"dist":"OpenWrt","version":"` +
			version + `","revision":"` + revision + `"}}`
	case "firmware configuration backup":
		response = string([]byte{0x1f, 0x8b, 1})
	case "firmware install":
		if !f.saved || !strings.Contains(script, `/sbin/sysupgrade "$@" </dev/null >/dev/null 2>&1 &`) ||
			!strings.Contains(script, `switchctl "$image" </dev/null`) || !strings.Contains(script, "sha256sum") {
			return errors.New("invalid flash command")
		}
		f.installing = true
		f.flashes++
		if f.lost {
			return io.EOF
		}
		response = "submitted"
	default:
		return errors.New("unexpected firmware command")
	}
	if output != nil {
		_, err := io.WriteString(output, response)
		return err
	}
	return nil
}
