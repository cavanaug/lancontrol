package lanconfig

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
)

// CheckPlaintextBackup rejects file exports where CreateTemp's mode 0600
// cannot provide owner-only access. It does not govern interactive display.
func CheckPlaintextBackup() error {
	if runtime.GOOS == "windows" {
		return errors.New("plaintext Wi-Fi backups are disabled on Windows because owner-only file access cannot be guaranteed; configure backup_key or pass --key-profile ALIAS")
	}
	return nil
}

func writeBackup(ctx context.Context, path, body string) error {
	if path == "" || path == "-" {
		return errors.New("backup destination must be a regular file or a new file")
	}
	info, err := os.Lstat(path)
	if (err == nil && !info.Mode().IsRegular()) || (err != nil && !os.IsNotExist(err)) {
		return errors.New("backup destination must be a regular file or a new file")
	}
	failure := errors.New("could not write local configuration backup")
	file, err := os.CreateTemp(filepath.Dir(path), ".lanctl-backup-*")
	if err != nil {
		return failure
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if _, err := io.WriteString(file, body); err != nil || file.Sync() != nil || file.Close() != nil {
		return failure
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), path); err != nil {
		return failure
	}
	return nil
}

func readBackup(path string) ([]byte, error) {
	failure := errors.New("could not read local configuration backup; provide a regular file no larger than 1 MiB")
	if path == "" || path == "-" {
		return nil, failure
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxBytes {
		return nil, failure
	}
	file, err := os.OpenFile(path, os.O_RDONLY|readFlags, 0)
	if err != nil {
		return nil, failure
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return nil, failure
	}
	body, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil || len(body) > maxBytes {
		clear(body)
		return nil, failure
	}
	return body, nil
}
