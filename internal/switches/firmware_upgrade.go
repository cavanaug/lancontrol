package switches

import (
	"context"
	"io"

	"github.com/cavanaug/lancontrol/internal/firmware"
)

const (
	FirmwareFile   = "file"
	FirmwareLatest = "latest"

	FirmwareFlashAndReboot = "flash_and_reboot"
	FirmwareSeparateBoot   = "separate_boot"

	MaxFirmwareImage = 128 << 20
)

// FirmwareUpgradePlan identifies the exact reviewed image, target and settings
// policy. A separate-boot driver also reports the bank it will write.
type FirmwareUpgradePlan struct {
	Source       string `json:"source"`
	Activation   string `json:"activation"`
	Model        string `json:"model"`
	Hardware     string `json:"hardware"`
	DeviceID     string `json:"device_id"`
	CurrentBuild string `json:"current_build"`
	TargetBuild  string `json:"target_build"`
	Bank         string `json:"bank,omitempty"`
	SHA256       string `json:"sha256"`
	ImageBytes   int64  `json:"image_bytes"`
	KeepSettings bool   `json:"keep_settings"`
}

type FirmwareUpgradeResult struct {
	Status     string               `json:"status"`
	Plan       *FirmwareUpgradePlan `json:"plan,omitempty"`
	BackupPath string               `json:"backup_path,omitempty"`
}

type FirmwareUpgrader interface {
	// PrepareFirmware checks compatibility without writing flash. For "latest"
	// it supplies the image bytes through image. A nil plan means no update.
	PrepareFirmware(ctx context.Context, source string, keepSettings bool, image io.ReadWriteSeeker) (*FirmwareUpgradePlan, error)
	// DeployFirmware rechecks live prerequisites under the device lock. The
	// callback persists an opaque backup off-device before deployment starts.
	DeployFirmware(ctx context.Context, plan FirmwareUpgradePlan, image io.ReadSeeker, saveBackup func([]byte) error) error
}

type FirmwareAvailability string

const (
	FirmwareNotChecked  FirmwareAvailability = ""
	FirmwareAvailable   FirmwareAvailability = "available"
	FirmwareUpToDate    FirmwareAvailability = "up_to_date"
	FirmwareBlocked     FirmwareAvailability = "blocked"
	FirmwareUnavailable FirmwareAvailability = "unavailable"
)

type FirmwareImageCheck int

const (
	FirmwareImagesInstalled FirmwareImageCheck = iota
	FirmwareImagesCatalog
	FirmwareImagesDetailed
)

type FirmwareImageInventory struct {
	Running      firmware.ImageBuild
	Latest       firmware.ImageBuild
	NewerSeries  firmware.ImageBuild
	Availability FirmwareAvailability
}

// FirmwareImagesReader describes a single-image device and its update sources.
// Availability checks read metadata and never prepare an image.
type FirmwareImagesReader interface {
	FirmwareImages(context.Context, FirmwareImageCheck) (FirmwareImageInventory, error)
}
