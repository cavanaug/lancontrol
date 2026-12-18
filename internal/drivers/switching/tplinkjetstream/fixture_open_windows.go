package tplinkjetstream

import "syscall"

// Open a reparse point as the named entry so Stat can reject it as non-regular.
const fixtureOpenFlags = syscall.FILE_FLAG_OPEN_REPARSE_POINT
