package statefile

import (
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// Replace moves a synced temporary file over a destination in the same
// directory, using a write-through move for the directory update.
func Replace(temp, path string) error {
	from, err := Win32Path(temp)
	if err != nil {
		return err
	}
	to, err := Win32Path(path)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(from, to, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
}

// Win32Path returns a NUL-terminated UTF-16 path for direct Win32 file calls.
func Win32Path(path string) (*uint16, error) {
	name, err := extendedWin32Path(path)
	if err != nil {
		return nil, err
	}
	return windows.UTF16PtrFromString(name)
}

func extendedWin32Path(path string) (string, error) {
	const extended = `\\?\`
	if strings.HasPrefix(path, extended) || strings.HasPrefix(path, `\??\`) || strings.HasPrefix(path, `\\.\`) {
		return path, nil
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	// Like Go's file APIs, leave headroom below MAX_PATH.
	if len(path) < 248 {
		return path, nil
	}
	if unc, ok := strings.CutPrefix(path, `\\`); ok {
		return extended + `UNC\` + unc, nil
	}
	return extended + path, nil
}
