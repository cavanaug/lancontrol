//go:build unix

package lanconfig

import "syscall"

const readFlags = syscall.O_NOFOLLOW | syscall.O_NONBLOCK
