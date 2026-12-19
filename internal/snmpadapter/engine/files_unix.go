//go:build (linux && !android) || (darwin && !ios)

package engine

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"syscall"
)

func lockFile(dir *os.Root, name string) (*os.File, error) {
	file, err := openRegularFile(dir, name, os.O_CREATE|os.O_RDWR)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			err = errors.New("another process is already serving this target")
		}
		return nil, errors.Join(err, file.Close())
	}
	return file, nil
}

func openStateFile(dir *os.Root, name string) (*os.File, error) {
	return openRegularFile(dir, name, os.O_RDONLY)
}

func openRegularFile(dir *os.Root, name string, flags int) (*os.File, error) {
	info, err := dir.Lstat(name)
	if err != nil && (!errors.Is(err, os.ErrNotExist) || flags&os.O_CREATE == 0) {
		return nil, err
	}
	if info != nil && !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", name)
	}
	file, err := dir.OpenFile(name, flags|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, err
	}
	opened, statErr := file.Stat()
	current, statPathErr := dir.Lstat(name)
	err = errors.Join(statErr, statPathErr)
	if err == nil && (!current.Mode().IsRegular() || !os.SameFile(current, opened) ||
		(info != nil && !os.SameFile(info, opened)) || opened.Sys().(*syscall.Stat_t).Nlink != 1) {
		err = fmt.Errorf("%s is not an unaliased regular file", name)
	}
	if err != nil {
		return nil, errors.Join(err, file.Close())
	}
	return file, nil
}

func replaceFile(dir *os.Root, temp, name string) error { return dir.Rename(temp, name) }

func syncDirectory(dir *os.Root) error {
	file, err := dir.Open(".")
	if err != nil {
		return err
	}
	err = file.Sync()
	if runtime.GOOS == "darwin" && (errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.ENOTTY)) {
		// Go tries F_FULLFSYNC on macOS; some filesystems only support fsync
		// on directory descriptors.
		err = syscall.Fsync(int(file.Fd()))
	}
	return errors.Join(err, file.Close())
}
