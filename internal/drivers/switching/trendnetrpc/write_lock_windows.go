package trendnetrpc

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

func lockDeviceFile(dir, address string) (*os.File, error) {
	// A colon denotes an alternate data stream on Windows. Preserve the
	// IPv4 filename and escape only the separators of canonical IPv6 addresses.
	path := filepath.Join(dir, strings.ReplaceAll(address, ":", "-")+".lock")
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, errors.New("could not open the TRENDnet write lock")
	}
	// No sharing: Windows rejects a second opener until this handle closes.
	// Open the final entry itself, then reject links without following them.
	handle, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil,
		windows.OPEN_ALWAYS, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		return nil, fmt.Errorf("%w: another local TRENDnet apply is in progress", ErrConflict)
	}
	if err != nil {
		return nil, errors.New("could not open the TRENDnet write lock")
	}

	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil ||
		info.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DIRECTORY) != 0 {
		windows.CloseHandle(handle)
		return nil, errors.New("could not open the TRENDnet write lock as a regular file")
	}
	return os.NewFile(uintptr(handle), path), nil
}
