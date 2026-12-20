package switchcli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/cavanaug/switchctl/internal/switches"
)

func parseBootCommand(words []string) (switches.Mutation, error) {
	if len(words) != 3 {
		return switches.Mutation{}, errors.New("usage: boot system {image1|image2} or boot startup-config {slot1|slot2}")
	}
	selection := &switches.BootSelection{NextBoot: strings.ToLower(words[2])}
	switch strings.ToLower(words[1]) {
	case "system":
		return switches.Mutation{Resource: "boot_firmware", Action: "update", BootFirmware: selection}, selection.Validate("update", "image")
	case "startup-config":
		return switches.Mutation{Resource: "boot_configuration", Action: "update", BootConfig: selection}, selection.Validate("update", "slot")
	default:
		return switches.Mutation{}, errors.New("expected boot system or boot startup-config")
	}
}

func (c *console) configureBoot(ctx context.Context, words []string) error {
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
	_, err := fmt.Fprintf(out, "Current image: %s\nNext-boot image: %s\n", boot.Current, boot.NextBoot)
	return err
}

func showConfigurationBoot(out io.Writer, boot switches.ConfigurationBoot) error {
	_, err := fmt.Fprintf(out, "Configuration slots: %s\nCurrent slot: %s\nNext-boot slot: %s\n",
		strings.Join(boot.Slots, ", "), boot.Current, boot.NextBoot)
	return err
}
