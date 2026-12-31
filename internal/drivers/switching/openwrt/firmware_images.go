package openwrt

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"time"

	"github.com/cavanaug/lancontrol/internal/firmware"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func (d firmwareDevice) FirmwareImages(ctx context.Context, check switches.FirmwareImageCheck) (switches.FirmwareImageInventory, error) {
	state, err := d.state(ctx)
	if err != nil {
		return switches.FirmwareImageInventory{}, err
	}
	if !matchesGLMT6000(state.identity) || !openWrtBuild.MatchString(state.identity.Firmware) {
		return switches.FirmwareImageInventory{}, switches.ErrUnsupported
	}
	images := switches.FirmwareImageInventory{
		Running: state.release.Running,
	}
	switch check {
	case switches.FirmwareImagesInstalled:
		return images, nil
	case switches.FirmwareImagesCatalog:
		releases, err := state.release.OpenWrtReleases(ctx)
		if err == nil {
			images.Latest, images.NewerSeries = releases.Latest, releases.NewerSeries
			images.Availability = switches.FirmwareUpToDate
			if images.Latest.Version != "" {
				images.Availability = switches.FirmwareAvailable
			}
		}
		return images, err
	case switches.FirmwareImagesDetailed:
		images.Latest, images.Availability, err = d.checkAttendedFirmware(ctx, state.boot)
		return images, err
	default:
		return switches.FirmwareImageInventory{}, switches.ErrInvalidRequest
	}
}

func (d firmwareDevice) checkAttendedFirmware(ctx context.Context, boot string) (firmware.ImageBuild, switches.FirmwareAvailability, error) {
	var report bytes.Buffer
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	const script = `command -v owut >/dev/null || { printf 'owut-missing\n'; exit 0; }
LC_ALL=C TERM=dumb owut check --verbose 2>&1
printf '\nowut-status %s\n' "$?"`
	err := d.session.Transfer(ctx, "Check attended firmware", boot, script, nil,
		&boundedFirmwareOutput{dst: &report, left: 256 << 10})
	if err != nil {
		return firmware.ImageBuild{}, switches.FirmwareNotChecked, err
	}
	return parseAttendedFirmwareCheck(report.String())
}

func parseAttendedFirmwareCheck(report string) (firmware.ImageBuild, switches.FirmwareAvailability, error) {
	report = strings.TrimSpace(report)
	if report == "owut-missing" {
		return firmware.ImageBuild{}, switches.FirmwareUnavailable, nil
	}
	text, exit, ok := strings.Cut(report, "\nowut-status ")
	if !ok || exit != "0" {
		return firmware.ImageBuild{}, switches.FirmwareNotChecked, errors.New("OpenWrt Attended Sysupgrade could not check for updates")
	}
	var build firmware.ImageBuild
	var status switches.FirmwareAvailability
	for line := range strings.SplitSeq(text, "\n") {
		label, values, _ := strings.Cut(line, " ")
		switch {
		case label == "Version-to":
			fields := strings.Fields(values)
			if len(fields) < 2 || build.Version != "" {
				return firmware.ImageBuild{}, switches.FirmwareNotChecked, errors.New("OpenWrt returned invalid target firmware metadata")
			}
			build.Version, build.Revision = fields[0], fields[1]
			if len(fields) >= 4 && fields[2] == "(kernel" {
				build.Kernel, _ = strings.CutSuffix(fields[3], ")")
			}
		case label == "Build-at":
			if date, _, _ := strings.Cut(strings.TrimSpace(values), " "); date != "" {
				build.BuiltAt, _ = time.Parse(time.RFC3339, date)
			}
		case strings.HasPrefix(line, "It is safe to proceed with an upgrade"):
			status = switches.FirmwareAvailable
		case strings.HasPrefix(line, "There are no changes, upgrade not necessary"):
			status = switches.FirmwareUpToDate
		case strings.Contains(line, "Checks reveal package downgrades"):
			status = switches.FirmwareBlocked
		}
	}
	if !openWrtBuild.MatchString(build.Version+" "+build.Revision) || status == switches.FirmwareNotChecked {
		return firmware.ImageBuild{}, switches.FirmwareNotChecked, errors.New("OpenWrt returned incomplete update metadata")
	}
	return build, status, nil
}
