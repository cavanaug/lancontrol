package engine

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/cavanaug/lancontrol/internal/snmpadapter/internal/statefile"
	"golang.org/x/sys/windows"
)

func lockFile(dir *os.Root, name string) (*os.File, error) {
	// No sharing matches the repository's Windows write lock behavior.
	file, err := openRegularFile(filepath.Join(dir.Name(), name), windows.GENERIC_READ|windows.GENERIC_WRITE, 0, windows.OPEN_ALWAYS)
	if errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		return nil, errors.New("another process is already serving this target")
	}
	return file, err
}

func openStateFile(dir *os.Root, name string) (*os.File, error) {
	return openRegularFile(filepath.Join(dir.Name(), name), windows.GENERIC_READ, windows.FILE_SHARE_READ, windows.OPEN_EXISTING)
}

func openRegularFile(path string, access, share, disposition uint32) (*os.File, error) {
	name, err := statefile.Win32Path(path)
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateFile(name, access, share, nil, disposition, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, err
	}
	var info windows.ByHandleFileInformation
	err = windows.GetFileInformationByHandle(handle, &info)
	if err == nil && (info.NumberOfLinks != 1 ||
		info.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DIRECTORY) != 0) {
		err = fmt.Errorf("%s is not an unaliased regular file", path)
	}
	if err != nil {
		return nil, errors.Join(err, windows.CloseHandle(handle))
	}
	return os.NewFile(uintptr(handle), path), nil
}

func replaceFile(dir *os.Root, temp, name string) error {
	return statefile.Replace(filepath.Join(dir.Name(), temp), filepath.Join(dir.Name(), name))
}

// Ordinary Windows directory handles cannot be synced. replaceFile uses the
// write-through move instead, after the temporary file itself has been synced.
func syncDirectory(_ *os.Root) error { return nil }
