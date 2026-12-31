package switchclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/cavanaug/lancontrol/internal/drivers/switching/openwrt"
	"github.com/cavanaug/lancontrol/internal/switches"
)

const (
	preparedImage = "firmware.bin"
	preparedPlan  = "plan.json"
	upgradeBackup = "config.tar.gz"
)

type FirmwarePrepareRequest struct {
	Directory    string `json:"directory"`
	Image        string `json:"image,omitempty"`
	Latest       bool   `json:"latest,omitempty"`
	KeepSettings *bool  `json:"keep_settings,omitempty"`
}

func (r FirmwarePrepareRequest) Validate() error {
	if strings.TrimSpace(r.Directory) == "" || r.Latest == (strings.TrimSpace(r.Image) != "") ||
		r.Image != "" && strings.TrimSpace(r.Image) == "" {
		return fmt.Errorf("%w: provide a new directory and exactly one of image or latest", ErrInvalidRequest)
	}
	return nil
}

// OpenFirmwareUpgrade resolves firmware service independently of switch port
// inventory on OpenWrt. Web drivers use the normal profile dispatcher.
func OpenFirmwareUpgrade(ctx context.Context, config Config) (switches.FirmwareUpgrader, func(), error) {
	if strings.HasPrefix(config.Host, "ssh://") {
		if config.VerifiedOnly {
			return nil, nil, ErrUnsupported
		}
		return openwrt.ConnectFirmwareUpgrade(ctx, config.Host, config.Username)
	}
	client, err := Connect(ctx, config)
	if err != nil {
		return nil, nil, err
	}
	service := client.connection.FirmwareUpgrade
	if service == nil {
		client.Close()
		return nil, nil, ErrUnsupported
	}
	return service, client.Close, nil
}

func PrepareFirmware(ctx context.Context, service switches.FirmwareUpgrader, request FirmwarePrepareRequest) (switches.FirmwareUpgradeResult, error) {
	if err := request.Validate(); err != nil {
		return switches.FirmwareUpgradeResult{}, err
	}
	if err := os.Mkdir(request.Directory, 0700); err != nil {
		return switches.FirmwareUpgradeResult{}, fmt.Errorf("create a new prepared firmware directory: %w", err)
	}
	keep := request.KeepSettings == nil || *request.KeepSettings
	source := switches.FirmwareFile
	if request.Latest {
		source = switches.FirmwareLatest
	}
	root, err := openPreparedDirectory(request.Directory)
	if err != nil {
		return switches.FirmwareUpgradeResult{}, err
	}
	defer root.Close()
	prepared := false
	defer func() {
		if !prepared {
			_ = root.Remove(preparedPlan)
			_ = root.Remove(preparedImage)
			_ = os.Remove(request.Directory)
		}
	}()
	image, err := root.OpenFile(preparedImage, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return switches.FirmwareUpgradeResult{}, err
	}
	defer image.Close()
	if source == switches.FirmwareFile {
		if err := copyFirmwareImage(request.Image, image); err != nil {
			return switches.FirmwareUpgradeResult{}, err
		}
	}
	plan, err := service.PrepareFirmware(ctx, source, keep, image)
	if err != nil {
		return switches.FirmwareUpgradeResult{}, err
	}
	if plan == nil {
		return switches.FirmwareUpgradeResult{Status: "up_to_date"}, nil
	}
	if err := image.Sync(); err != nil {
		return switches.FirmwareUpgradeResult{}, err
	}
	data, err := json.MarshalIndent(plan, "", "  ")
	if err != nil {
		return switches.FirmwareUpgradeResult{}, err
	}
	if err := writeFirmwareArtifact(root, preparedPlan, append(data, '\n')); err != nil {
		return switches.FirmwareUpgradeResult{}, err
	}
	if err := syncFirmwareDirectory(os.Open(filepath.Dir(request.Directory))); err != nil {
		return switches.FirmwareUpgradeResult{}, err
	}
	prepared = true
	return switches.FirmwareUpgradeResult{Status: "prepared", Plan: plan}, nil
}

func DeployFirmware(ctx context.Context, service switches.FirmwareUpgrader, directory string) (switches.FirmwareUpgradeResult, error) {
	return deployFirmware(ctx, service, directory, nil)
}

// DeployReviewedFirmware requires the manifest to match the plan shown to an
// operator before confirmation. The driver still verifies the image bytes.
func DeployReviewedFirmware(ctx context.Context, service switches.FirmwareUpgrader, directory string, plan switches.FirmwareUpgradePlan) (switches.FirmwareUpgradeResult, error) {
	return deployFirmware(ctx, service, directory, &plan)
}

func deployFirmware(ctx context.Context, service switches.FirmwareUpgrader, directory string, reviewed *switches.FirmwareUpgradePlan) (switches.FirmwareUpgradeResult, error) {
	root, err := openPreparedDirectory(directory)
	if err != nil {
		return switches.FirmwareUpgradeResult{}, err
	}
	defer root.Close()
	manifest, err := openFirmwareArtifact(root, preparedPlan)
	if err != nil {
		return switches.FirmwareUpgradeResult{}, err
	}
	defer manifest.Close()
	var manifestData struct {
		switches.FirmwareUpgradePlan
		KeepSettings *bool `json:"keep_settings"`
	}
	decoder := json.NewDecoder(io.LimitReader(manifest, 16<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&manifestData); err != nil || decoder.Decode(new(any)) != io.EOF || manifestData.KeepSettings == nil {
		return switches.FirmwareUpgradeResult{}, fmt.Errorf("%w: invalid prepared firmware manifest", ErrInvalidRequest)
	}
	plan := manifestData.FirmwareUpgradePlan
	plan.KeepSettings = *manifestData.KeepSettings
	if plan.TargetBuild == "" || plan.ImageBytes <= 0 || plan.ImageBytes > switches.MaxFirmwareImage {
		return switches.FirmwareUpgradeResult{}, fmt.Errorf("%w: invalid prepared firmware manifest", ErrInvalidRequest)
	}
	if reviewed != nil && plan != *reviewed {
		return switches.FirmwareUpgradeResult{}, fmt.Errorf("%w: prepared firmware manifest differs from the reviewed plan", ErrConflict)
	}
	image, err := openFirmwareArtifact(root, preparedImage)
	if err != nil {
		return switches.FirmwareUpgradeResult{}, err
	}
	defer image.Close()
	// A backup is written exclusively, before calling the native installer.
	// A previous attempt cannot be replayed from this prepared directory.
	if _, err := root.Lstat(upgradeBackup); err == nil {
		return switches.FirmwareUpgradeResult{}, fmt.Errorf("%w: this directory already has a deployment backup", ErrConflict)
	} else if !errors.Is(err, os.ErrNotExist) {
		return switches.FirmwareUpgradeResult{}, err
	}
	err = service.DeployFirmware(ctx, plan, image, func(data []byte) error {
		return writeFirmwareArtifact(root, upgradeBackup, data)
	})
	if err != nil {
		return switches.FirmwareUpgradeResult{}, err
	}
	status := "deployed"
	if plan.Activation == switches.FirmwareFlashAndReboot {
		status = "submitted"
	}
	return switches.FirmwareUpgradeResult{
		Status: status, Plan: &plan, BackupPath: filepath.Join(directory, upgradeBackup),
	}, nil
}

func openPreparedDirectory(path string) (*os.Root, error) {
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	info, err := root.Stat(".")
	if err != nil || info.Mode().Perm()&0077 != 0 {
		root.Close()
		return nil, fmt.Errorf("%w: firmware directory must be private to its owner", ErrInvalidRequest)
	}
	return root, nil
}

func openFirmwareArtifact(root *os.Root, name string) (*os.File, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return nil, fmt.Errorf("%w: firmware artifacts must be private regular files", ErrInvalidRequest)
	}
	return root.Open(name)
}

func writeFirmwareArtifact(root *os.Root, name string, data []byte) error {
	file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if errors.Is(err, os.ErrExist) {
		return fmt.Errorf("%w: firmware artifact already exists", ErrConflict)
	}
	if err != nil {
		return err
	}
	_, writeErr := file.Write(data)
	err = errors.Join(writeErr, file.Sync(), file.Close(), syncFirmwareDirectory(root.Open(".")))
	if err != nil {
		_ = root.Remove(name)
	}
	return err
}

func syncFirmwareDirectory(dir *os.File, err error) error {
	if err != nil {
		return err
	}
	defer dir.Close()
	if runtime.GOOS == "windows" {
		return nil // Windows does not support flushing a directory handle.
	}
	return dir.Sync()
}

func copyFirmwareImage(path string, output io.Writer) error {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > switches.MaxFirmwareImage {
		return fmt.Errorf("%w: expected a readable regular firmware image within the size limit", ErrInvalidRequest)
	}
	input, err := os.Open(path)
	if err != nil {
		return err
	}
	defer input.Close()
	n, err := io.Copy(output, io.LimitReader(input, switches.MaxFirmwareImage+1))
	if err != nil {
		return err
	}
	if n != info.Size() {
		return fmt.Errorf("%w: firmware image size changed while copying", ErrConflict)
	}
	return nil
}
