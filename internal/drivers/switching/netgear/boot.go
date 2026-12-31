package netgear

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"regexp"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const (
	firmwareStatusCommand = "file_dualStatus"
	firmwareConfigCommand = "file_dualConf"
)

var netgearImageVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$`)

func (d *device) FirmwareBoot(ctx context.Context) (switches.FirmwareBoot, error) {
	if d.verifiedOnly {
		return switches.FirmwareBoot{}, switches.ErrUnsupported
	}
	var data struct {
		Status []struct{ Img1Ver, Img2Ver, CurAct, NextAct string }
	}
	if err := d.get(ctx, firmwareStatusCommand, &data); err != nil {
		return switches.FirmwareBoot{}, err
	}
	if len(data.Status) != 1 {
		return switches.FirmwareBoot{}, errors.New("unrecognized NETGEAR firmware inventory")
	}
	row := data.Status[0]
	current, next := netgearImageID(row.CurAct), netgearImageID(row.NextAct)
	if current == "" || next == "" {
		return switches.FirmwareBoot{}, errors.New("unrecognized NETGEAR current or next-boot image")
	}
	images := []switches.FirmwareImage{{ID: "image1", Version: strings.TrimSpace(row.Img1Ver)}, {ID: "image2", Version: strings.TrimSpace(row.Img2Ver)}}
	for i := range images {
		version := strings.TrimPrefix(images[i].Version, "V")
		switch version {
		case "", "-", "--", "N/A", "0.0.0.0":
			images[i].Version = ""
		default:
			if !netgearImageVersion.MatchString(version) {
				return switches.FirmwareBoot{}, errors.New("unrecognized NETGEAR image version")
			}
		}
		if (images[i].ID == current || images[i].ID == next) && images[i].Version == "" {
			return switches.FirmwareBoot{}, errors.New("NETGEAR reports an empty active firmware image")
		}
	}
	return switches.FirmwareBoot{Images: images, Current: current, NextBoot: next}, nil
}

func netgearImageID(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "image1":
		return "image1"
	case "image2":
		return "image2"
	}
	return ""
}

func (d *device) readFirmwareForm(ctx context.Context, index string) (current, description string, err error) {
	var form struct {
		ActImg        string
		ImgDescriptor *string
	}
	if err := d.get(ctx, firmwareConfigCommand+"&imgName="+index, &form); err != nil {
		return "", "", err
	}
	current = netgearImageID(form.ActImg)
	if current == "" || form.ImgDescriptor == nil {
		return "", "", errors.New("unrecognized NETGEAR firmware activation form")
	}
	return current, *form.ImgDescriptor, nil
}

func (d *device) mutateFirmwareBoot(ctx context.Context, request switches.Mutation, apply bool, token string) (switches.Result, error) {
	if err := request.BootFirmware.Validate(request.Action, "image"); err != nil {
		return switches.Result{}, err
	}
	before, err := d.FirmwareBoot(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	desired := before
	desired.NextBoot = request.BootFirmware.NextBoot
	result := switches.Result{Before: before, After: desired, Changed: before.NextBoot != desired.NextBoot}
	if !result.Changed {
		return result, nil
	}
	index, target := "0", before.Images[0]
	if desired.NextBoot == "image2" {
		index, target = "1", before.Images[1]
	}
	if target.Version == "" {
		return switches.Result{}, fmt.Errorf("%w: %s has no installed firmware", switches.ErrConflict, target.ID)
	}
	current, description, err := d.readFirmwareForm(ctx, index)
	if err != nil {
		return switches.Result{}, err
	}
	if current != before.Current {
		return switches.Result{}, fmt.Errorf("%w: NETGEAR current image changed", switches.ErrConflict)
	}
	if !validFormToken(token) {
		return switches.Result{}, errors.New("NETGEAR did not issue a firmware activation form token")
	}
	if !apply {
		return result, nil
	}
	if err := ctx.Err(); err != nil {
		return switches.Result{}, err
	}
	// The stock activation form includes the image's editable description.
	// Resubmit its current value and omit the delete control.
	fields := url.Values{"imgName": {index}, "imgActive": {"on"}, "imgDescriptor": {description}}
	var reply struct{ Status string }
	if err := d.postForm(ctx, firmwareConfigCommand, fields.Encode(), token, &reply); err != nil || reply.Status != "ok" {
		return switches.Result{}, fmt.Errorf("%w: NETGEAR did not acknowledge firmware activation", switches.ErrApplyUncertain)
	}
	actual, err := d.FirmwareBoot(ctx)
	if err != nil || !reflect.DeepEqual(actual, desired) {
		return switches.Result{}, fmt.Errorf("%w: could not verify NETGEAR firmware selection", switches.ErrApplyUncertain)
	}
	actualCurrent, actualDescription, err := d.readFirmwareForm(ctx, index)
	if err != nil || actualCurrent != desired.Current || actualDescription != description {
		return switches.Result{}, fmt.Errorf("%w: could not verify the NETGEAR image description was preserved", switches.ErrApplyUncertain)
	}
	result.After = actual
	return result, nil
}
