package wificli

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/cavanaug/lancontrol/internal/display"
	"github.com/cavanaug/lancontrol/internal/lanconfig"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

type configCopyRequest struct {
	path, profile  string
	restore, apply bool
}

func parseConfigCopy(words []string) (configCopyRequest, error) {
	const usage = "usage: copy running-config client:PATH [--key-profile ALIAS], or copy client:PATH running-config {--dry-run|--apply} [--key-profile ALIAS]"
	var req configCopyRequest
	if len(words) < 3 || words[0] != "copy" {
		return req, invalid(usage)
	}
	var path, fixed string
	if words[1] == "running-config" {
		path, fixed = words[2], words[1]
	} else {
		path, fixed, req.restore = words[1], words[2], true
	}
	var ok bool
	req.path, ok = strings.CutPrefix(path, "client:")
	if !ok || req.path == "" || req.path == "-" || fixed != "running-config" {
		return req, invalid(usage)
	}
	mode := ""
	for i := 3; i < len(words); i++ {
		switch words[i] {
		case "--dry-run", "--apply":
			if mode != "" || !req.restore {
				return req, invalid(usage)
			}
			mode = words[i]
		case "--key-profile":
			if req.profile != "" || i+1 == len(words) || strings.TrimSpace(words[i+1]) == "" || strings.HasPrefix(words[i+1], "-") {
				return req, invalid(usage)
			}
			i++
			req.profile = words[i]
		default:
			return req, invalid(usage)
		}
	}
	if req.restore && mode == "" {
		return req, invalid(usage)
	}
	req.apply = mode == "--apply"
	return req, nil
}

func (s *console) copyConfig(ctx context.Context, words []string) error {
	req, err := parseConfigCopy(words)
	if err != nil {
		return err
	}
	if _, ok := s.runningConfigReader(); !ok {
		return wireless.Unsupported("running configuration copy is not available on this access point")
	}
	if req.restore && (s.configuring || s.draft != nil) {
		return invalid("finish or abort the configuration session before merging a backup")
	}
	cipher, err := resolveConfigCipher(ctx, req.profile)
	if err != nil {
		return err
	}
	defer cipher.close()
	if req.restore {
		return s.restoreConfig(ctx, req, cipher)
	}
	readBackup, ok := s.runningConfigBackupReader()
	if !ok {
		return wireless.Unsupported("running configuration backup is not available on this access point")
	}
	plaintext := cipher == nil
	if plaintext {
		if err := lanconfig.CheckPlaintextBackup(); err != nil {
			return wireless.OperationFailed(err.Error())
		}
	}
	config, err := readBackup(ctx)
	if err != nil {
		return err
	}
	body, err := renderRunningConfig(config, cipher, false, true)
	if err != nil {
		return err
	}
	if plaintext {
		if _, err := fmt.Fprintf(s.stderr, "Warning: no backup key configured. Writing plaintext Wi-Fi credentials to %s.\n", display.Value(req.path)); err != nil {
			return wireless.OperationFailed("could not warn before writing plaintext backup")
		}
	}
	if err := writePrivateConfig(ctx, req.path, body); err != nil {
		return err
	}
	_, err = fmt.Fprintf(s.out, "Wrote wireless configuration backup to %s.\n", display.Value(req.path))
	return err
}

func writePrivateConfig(ctx context.Context, path, body string) error {
	// Never open/truncate the destination: use a private temp file beside it
	// and replace it only after all validation and a complete write.
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() || err != nil && !os.IsNotExist(err) {
		return invalid("backup destination must be a regular file or a new file")
	}
	unavailable := wireless.OperationFailed("could not write local wireless configuration backup")
	file, err := os.CreateTemp(filepath.Dir(path), ".lanctl-backup-*")
	if err != nil {
		return unavailable
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if _, err := io.WriteString(file, body); err != nil || file.Sync() != nil || file.Close() != nil {
		return unavailable
	}
	if ctx.Err() != nil || os.Rename(file.Name(), path) != nil {
		return unavailable
	}
	return nil
}
