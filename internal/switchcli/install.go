package switchcli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/cavanaug/lancontrol/internal/inventory"
	"github.com/cavanaug/lancontrol/internal/shellio"
	"github.com/cavanaug/lancontrol/internal/switchclient"
	"github.com/cavanaug/lancontrol/internal/switches"
)

const installUsage = `OpenWrt firmware installation:
  install source SOURCE [destination image:] [reset-settings] [now] reload

  client:PATH    Firmware file on the machine running lanctl
  image-latest:  Latest compatible build offered by Attended Sysupgrade
  image:         The connected device's firmware destination

Installation flashes and reboots the device. Review the prepared build
and checksum before confirming, or use now to skip confirmation. Backups
are grouped by hostname and timestamp under firmware_backup_directory in
lancontrol config.yaml, or under $XDG_DATA_HOME/lanctl/backups/ by
default (~/.local/share/lanctl/backups/ if XDG_DATA_HOME is unset).
Settings are kept unless you specify reset-settings.
`

func parseInstall(args []string) (request switchclient.FirmwarePrepareRequest, now bool, err error) {
	if len(args) < 3 || !strings.EqualFold(args[0], "source") {
		return request, false, errors.New("expected install source SOURCE; enter install ?")
	}
	source, path, hasColon := strings.Cut(args[1], ":")
	switch {
	case strings.EqualFold(args[1], "image-latest:"):
		request.Latest = true
	case hasColon && strings.EqualFold(source, "client") && strings.TrimSpace(path) != "":
		request.Image = path
	case hasColon && strings.EqualFold(source, "flash"):
		return request, false, errors.New("flash: is not a supported OpenWrt install source")
	default:
		return request, false, errors.New("expected client:PATH or image-latest: as the firmware source")
	}
	args = args[2:]
	if strings.EqualFold(args[0], "destination") {
		if len(args) < 2 || !strings.EqualFold(args[1], "image:") {
			return request, false, errors.New("OpenWrt firmware installation requires destination image:")
		}
		args = args[2:]
	}
	if len(args) > 0 && strings.EqualFold(args[0], "reset-settings") {
		request.KeepSettings = new(false)
		args = args[1:]
	}
	if len(args) > 0 && strings.EqualFold(args[0], "now") {
		now = true
		args = args[1:]
	}
	if len(args) != 1 || !strings.EqualFold(args[0], "reload") {
		return request, false, errors.New("OpenWrt firmware installation requires an explicit reload; enter install ?")
	}
	return request, now, nil
}

func (c *console) installFirmware(ctx context.Context, args []string) error {
	if len(args) == 0 || asksForHelp(args) || args[len(args)-1] == "?" {
		_, err := io.WriteString(c.out, installUsage)
		return err
	}
	if err := shellio.CheckApply(ctx); err != nil {
		return err
	}
	service := c.device.FirmwareUpgrade
	if service == nil {
		return c.unsupported("install source")
	}
	if c.configuring {
		return errors.New("exit configuration mode with end before installing firmware")
	}
	if c.pending() {
		return errors.New("pending changes; commit or abort before installing firmware")
	}
	request, now, err := parseInstall(args)
	if err != nil {
		return err
	}
	prepared, directory, err := prepareShellFirmware(ctx, service, request, c.promptHost)
	if err != nil {
		return err
	}
	if prepared.Status == "up_to_date" {
		_, err = fmt.Fprintln(c.out, "Attended Sysupgrade did not produce an update.")
		return err
	}
	keepArtifacts := false
	defer func() {
		if !keepArtifacts {
			_ = os.RemoveAll(directory)
		}
	}()
	plan := *prepared.Plan
	if plan.Activation != switches.FirmwareFlashAndReboot {
		return errors.New("this install command requires a device that flashes and reboots in one operation")
	}
	if _, err := fmt.Fprintf(c.out, "Prepared %s → %s\nSHA-256: %s\nKeep settings: %t\n"+
		"Warning: The connection will drop when the device reboots.\n",
		plan.CurrentBuild, plan.TargetBuild, plan.SHA256, plan.KeepSettings); err != nil {
		return err
	}
	if !now {
		if c.editor == nil && c.in == nil {
			return errors.New("firmware installation requires confirmation or now reload")
		}
		reply, err := c.readLine(ctx, "Install firmware and reboot [y/N]? ")
		switch {
		case errors.Is(err, io.EOF), errors.Is(err, shellio.ErrInterrupt):
		case err != nil:
			return err
		case strings.EqualFold(strings.TrimSpace(reply), "y"), strings.EqualFold(strings.TrimSpace(reply), "yes"):
			now = true
		}
		if !now {
			_, err := fmt.Fprintln(c.out, "Firmware installation canceled.")
			return err
		}
	}
	keepArtifacts = true
	result, err := switchclient.DeployReviewedFirmware(ctx, service, directory, plan)
	if result.Status == "submitted" || errors.Is(err, switches.ErrApplyUncertain) {
		c.disconnect()
	}
	if err != nil {
		return fmt.Errorf("installation from %s: %w", directory, err)
	}
	_, err = fmt.Fprintf(c.out, "Firmware submitted to OpenWrt.\nConfiguration backup directory:\n  %s\n", filepath.Dir(result.BackupPath))
	return err
}

func prepareShellFirmware(ctx context.Context, service switches.FirmwareUpgrader, request switchclient.FirmwarePrepareRequest, endpoint string) (switches.FirmwareUpgradeResult, string, error) {
	host := (&url.URL{Host: endpoint}).Hostname()
	host = strings.Trim(strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_' {
			return r
		}
		return '-'
	}, host), ".-")
	if host == "" {
		host = "device"
	}
	backupRoot, err := firmwareBackupRoot()
	if err != nil {
		return switches.FirmwareUpgradeResult{}, "", err
	}
	if err := os.MkdirAll(backupRoot, 0700); err != nil {
		return switches.FirmwareUpgradeResult{}, "", fmt.Errorf("create backup directory %s: %w", backupRoot, err)
	}
	parent := filepath.Join(backupRoot, "lanctl-upgrade-"+host)
	if err := os.Mkdir(parent, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return switches.FirmwareUpgradeResult{}, "", fmt.Errorf("create upgrade directory %s: %w", parent, err)
	}
	info, err := os.Lstat(parent)
	if err != nil {
		return switches.FirmwareUpgradeResult{}, "", fmt.Errorf("inspect upgrade directory %s: %w", parent, err)
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return switches.FirmwareUpgradeResult{}, "", fmt.Errorf("upgrade directory %s must be a private directory", parent)
	}

	base := filepath.Join(parent, time.Now().Format("2006-01-02-15-04"))
	for attempt := 1; ; attempt++ {
		request.Directory = base
		if attempt > 1 {
			request.Directory += "-" + strconv.Itoa(attempt)
		}
		prepared, err := switchclient.PrepareFirmware(ctx, service, request)
		var pathErr *os.PathError
		// PrepareFirmware claims the directory with mkdir. Retry only a
		// collision at that step, before preparation touches the device.
		if errors.Is(err, os.ErrExist) && errors.As(err, &pathErr) &&
			pathErr.Op == "mkdir" && pathErr.Path == request.Directory {
			continue
		}
		return prepared, request.Directory, err
	}
}

func firmwareBackupRoot() (string, error) {
	configured, err := inventory.FirmwareBackupDirectory()
	if err != nil || configured != "" {
		return configured, err
	}
	dataHome := os.Getenv("XDG_DATA_HOME")
	if !filepath.IsAbs(dataHome) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("locate the client backup directory: %w", err)
		}
		dataHome = filepath.Join(home, ".local", "share")
	}
	return filepath.Join(dataHome, "lanctl", "backups"), nil
}
