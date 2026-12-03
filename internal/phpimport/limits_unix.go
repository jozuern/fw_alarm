//go:build !windows

package phpimport

import "syscall"

// openFlags: nie über einen Verweis öffnen (ELOOP), nie an einer Pipe warten.
const openFlags = syscall.O_NOFOLLOW | syscall.O_NONBLOCK
