package switchcli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/cavanaug/lancontrol/internal/shellio"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func parseBootCommand(words []string) (switches.Mutation, error) {
	const usage = "usage: boot system {image1:|image2:} or boot startup-config {config1:|config2:}"
	if len(words) != 3 {
		return switches.Mutation{}, errors.New(usage)
	}
	slot, hasColon := strings.CutSuffix(strings.ToLower(words[2]), ":")
	if !hasColon {
		return switches.Mutation{}, errors.New(usage)
	}
	selection := &switches.BootSelection{NextBoot: slot}
	request := switches.Mutation{Action: "update"}
	var prefix string
	switch strings.ToLower(words[1]) {
	case "system":
		request.Resource, request.BootFirmware, prefix = "boot_firmware", selection, "image"
	case "startup-config":
		request.Resource, request.BootConfig, prefix = "boot_configuration", selection, "config"
	default:
		return switches.Mutation{}, errors.New("expected boot system or boot startup-config")
	}
	if slot == prefix {
		return switches.Mutation{}, fmt.Errorf("%w: %s: names single-slot storage and cannot select a next-boot slot",
			switches.ErrInvalidRequest, prefix)
	}
	if err := selection.Validate(request.Action, prefix); err != nil {
		return switches.Mutation{}, fmt.Errorf("%w: expected %s1: or %s2:", switches.ErrInvalidRequest, prefix, prefix)
	}
	return request, nil
}

func (c *console) configureBoot(ctx context.Context, words []string) error {
	if err := shellio.CheckApply(ctx); err != nil {
		return err
	}
	if !c.liveConfig || c.configMode != "" {
		return errors.New("boot selection requires global configure terminal mode")
	}
	request, err := parseBootCommand(words)
	if err != nil {
		return err
	}
	result, err := c.device.Mutate(ctx, request, true)
	if errors.Is(err, switches.ErrApplyUncertain) {
		c.closeConfigSession()
	}
	if err != nil {
		return err
	}
	if result.Changed {
		_, err = fmt.Fprintln(c.out, "Next-boot selection changed and verified.")
	} else {
		_, err = fmt.Fprintln(c.out, "No changes.")
	}
	return err
}

func showFirmwareBoot(out io.Writer, boot switches.FirmwareBoot) error {
	for _, image := range boot.Images {
		version := image.Version
		if version == "" {
			version = "(empty)"
		}
		if _, err := fmt.Fprintf(out, "%s: %s\n", image.ID, version); err != nil {
			return err
		}
	}
	_, err := fmt.Fprintf(out, "Current image: %s:\nNext-boot image: %s:\n", boot.Current, boot.NextBoot)
	return err
}

func showConfigurationBoot(out io.Writer, boot switches.ConfigurationBoot) error {
	_, err := fmt.Fprintf(out, "Configuration slots: %s:\nCurrent slot: %s:\nNext-boot slot: %s:\n",
		strings.Join(boot.Slots, ":, "), boot.Current, boot.NextBoot)
	return err
}
