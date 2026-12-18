//go:build unix

package trendnetrpc

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

func lockDeviceFile(dir, address string) (*os.File, error) {
	lock, err := os.OpenFile(filepath.Join(dir, address+".lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, errors.New("could not open the TRENDnet write lock")
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("%w: another local TRENDnet apply is in progress", ErrConflict)
		}
		return nil, errors.New("could not acquire the TRENDnet write lock")
	}
	return lock, nil
}
