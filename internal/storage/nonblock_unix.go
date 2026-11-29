//go:build unix

package storage

import "syscall"

const nonblocking = syscall.O_NONBLOCK
