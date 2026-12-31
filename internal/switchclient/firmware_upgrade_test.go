package switchclient

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestPreparedFirmwareDirectoryKeepsImageAndSingleBackup(t *testing.T) {
	parent := t.TempDir()
	source := filepath.Join(parent, "supplied.bin")
	if err := os.WriteFile(source, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(parent, "prepared")
	service := &preparedFirmwareFixture{}
	prepared, err := PrepareFirmware(t.Context(), service, FirmwarePrepareRequest{Directory: dir, Image: source})
	if err != nil || prepared.Status != "prepared" || !prepared.Plan.KeepSettings {
		t.Fatalf("prepare = %+v, %v", prepared, err)
	}
	if err := os.WriteFile(source, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	deployed, err := DeployFirmware(t.Context(), service, dir)
	if err != nil || deployed.Status != "submitted" || service.deployments != 1 {
		t.Fatalf("deploy = %+v, %v; submissions %d", deployed, err, service.deployments)
	}
	if data, err := os.ReadFile(deployed.BackupPath); err != nil || string(data) != "opaque backup" {
		t.Fatalf("backup = %q, %v", data, err)
	}
	for _, name := range []string{preparedImage, preparedPlan, upgradeBackup} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("expected a private artifact: %s, %v", name, err)
		}
	}
	if _, err := DeployFirmware(t.Context(), service, dir); !errors.Is(err, ErrConflict) || service.deployments != 1 {
		t.Fatalf("duplicate deploy = %v; submissions %d", err, service.deployments)
	}
}

func TestDeployRejectsMissingFirmwareSettingsPolicy(t *testing.T) {
	for _, policy := range []string{"", `,"keep_settings":null`} {
		dir := t.TempDir()
		manifest := `{"target_build":"new","image_bytes":8` + policy + `}`
		if err := os.WriteFile(filepath.Join(dir, preparedPlan), []byte(manifest), 0600); err != nil {
			t.Fatal(err)
		}
		service := &preparedFirmwareFixture{}
		if _, err := DeployFirmware(t.Context(), service, dir); !errors.Is(err, ErrInvalidRequest) || service.deployments != 0 {
			t.Fatalf("missing explicit settings policy was accepted: %v", err)
		}
	}
}

func TestDeployReviewedFirmwareRejectsChangedManifest(t *testing.T) {
	parent := t.TempDir()
	source := filepath.Join(parent, "supplied.bin")
	if err := os.WriteFile(source, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(parent, "prepared")
	service := &preparedFirmwareFixture{}
	prepared, err := PrepareFirmware(t.Context(), service, FirmwarePrepareRequest{Directory: dir, Image: source})
	if err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(dir, preparedPlan)
	manifest, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	modified := strings.Replace(string(manifest), `"keep_settings": true`, `"keep_settings": false`, 1)
	if modified == string(manifest) {
		t.Fatal("did not change settings policy")
	}
	if err := os.WriteFile(manifestPath, []byte(modified), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := DeployReviewedFirmware(t.Context(), service, dir, *prepared.Plan); !errors.Is(err, ErrConflict) || service.deployments != 0 {
		t.Fatalf("changed review was accepted: %v; submissions %d", err, service.deployments)
	}
}

type preparedFirmwareFixture struct{ deployments int }

func (*preparedFirmwareFixture) PrepareFirmware(_ context.Context, source string, keep bool, image io.ReadWriteSeeker) (*switches.FirmwareUpgradePlan, error) {
	size, err := image.Seek(0, io.SeekEnd)
	plan := &switches.FirmwareUpgradePlan{
		Source: source, Activation: switches.FirmwareFlashAndReboot, TargetBuild: "new", ImageBytes: size, KeepSettings: keep,
	}
	return plan, err
}

func (f *preparedFirmwareFixture) DeployFirmware(_ context.Context, _ switches.FirmwareUpgradePlan, image io.ReadSeeker, saveBackup func([]byte) error) error {
	data, err := io.ReadAll(image)
	if err != nil || string(data) != "original" {
		return errors.New("deployment did not use prepared image")
	}
	if err := saveBackup([]byte("opaque backup")); err != nil {
		return err
	}
	f.deployments++
	return nil
}
