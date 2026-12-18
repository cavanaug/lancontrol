//go:build unix

package tplinkjetstream

import "syscall"

// Nonblocking avoids waiting on a FIFO that replaced the regular file.
const fixtureOpenFlags = syscall.O_NOFOLLOW | syscall.O_NONBLOCK
