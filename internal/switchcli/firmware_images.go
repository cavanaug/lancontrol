package switchcli

import (
	"context"
	"io"
	"strings"

	"github.com/cavanaug/lancontrol/internal/firmware"
	"github.com/cavanaug/lancontrol/internal/shellio"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func (c *console) imageCommands() []liveCommand {
	service := c.device.FirmwareImagesRead
	const images, available, detail = "show images", "show images available", "show images available detail"
	if service == nil {
		installed := bindRead(c, images, c.device.FirmwareBootRead, switches.FirmwareBootReader.FirmwareBoot, showInstalledImages)
		if installed.run == nil {
			installed.run = func(context.Context) error {
				table := shellio.NewTable(c.out, "Image", "Version/build", "Build date", "Status")
				table.Row("", c.device.Identity().Firmware, "", "Running")
				return table.Flush()
			}
		}
		return []liveCommand{
			installed,
			{name: available},
			{name: detail},
		}
	}
	command := func(name string, check switches.FirmwareImageCheck) liveCommand {
		return bindRead(c, name, service, func(reader switches.FirmwareImagesReader, ctx context.Context) (switches.FirmwareImageInventory, error) {
			return reader.FirmwareImages(ctx, check)
		}, func(out io.Writer, inventory switches.FirmwareImageInventory) error {
			return showAttendedImages(out, inventory, check)
		})
	}
	return []liveCommand{
		command(images, switches.FirmwareImagesInstalled),
		command(available, switches.FirmwareImagesCatalog),
		command(detail, switches.FirmwareImagesDetailed),
	}
}

func firmwareImageStatus(availability switches.FirmwareAvailability) string {
	switch availability {
	case switches.FirmwareAvailable:
		return "Available (packages checked)"
	case switches.FirmwareUpToDate:
		return "Up to date"
	case switches.FirmwareBlocked:
		return "Blocked (package downgrades)"
	case switches.FirmwareUnavailable:
		return "Unavailable (owut not installed)"
	default:
		return "Not checked"
	}
}

func showInstalledImages(out io.Writer, boot switches.FirmwareBoot) error {
	table := shellio.NewTable(out, "Image", "Version/build", "Build date", "Status")
	for _, image := range boot.Images {
		var status []string
		if image.ID == boot.Current {
			status = append(status, "Running")
		}
		if image.ID == boot.NextBoot {
			status = append(status, "Next boot")
		}
		if image.Version == "" {
			status = append(status, "Empty")
		} else if len(status) == 0 {
			status = append(status, "Installed")
		}
		table.Row(image.ID+":", image.Version, "", strings.Join(status, ", "))
	}
	return table.Flush()
}

func showAttendedImages(out io.Writer, images switches.FirmwareImageInventory, check switches.FirmwareImageCheck) error {
	inventory := firmware.OpenWrtReleaseInventory{
		Running: images.Running, Latest: images.Latest, NewerSeries: images.NewerSeries, SingleImage: true,
	}
	if check == switches.FirmwareImagesCatalog {
		return shellio.ShowOpenWrtReleases(out, inventory)
	}
	return shellio.ShowOpenWrtImages(out, inventory, firmwareImageStatus(images.Availability))
}
