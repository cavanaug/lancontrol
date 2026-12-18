//go:build unix

package shellio

import "golang.org/x/sys/unix"

func terminalKeyReady(fd int) bool {
	// A standalone Esc should take effect promptly. A short wait allows
	// the remaining arrow bytes to arrive over a terminal connection.
	events := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	n, err := unix.Poll(events, 30)
	return err == nil && n > 0 && events[0].Revents&unix.POLLIN != 0
}
