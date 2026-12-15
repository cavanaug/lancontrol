package switches

import (
	"errors"
	"fmt"
	"os/user"
	"path/filepath"
)

// ApplyLockDir uses the account's home so processes coordinate even when
// invoked with different HOME values.
func ApplyLockDir() (string, error) {
	current, err := user.Current()
	if err != nil {
		return "", fmt.Errorf("identify current user for apply lock: %w", err)
	}
	account, err := user.LookupId(current.Uid)
	if err != nil {
		return "", fmt.Errorf("look up current user for apply lock: %w", err)
	}
	if !filepath.IsAbs(account.HomeDir) {
		return "", errors.New("cannot locate the current account's home for the apply lock")
	}
	return filepath.Join(account.HomeDir, ".cache", "switchctl"), nil
}
