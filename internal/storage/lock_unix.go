//go:build unix

package storage

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// flock is the lock call of the kernel; a test replaces it to model a volume
// that has no advisory locks.
var flock = unix.Flock

// lockDir takes an exclusive non-blocking advisory lock on an existing
// directory and returns what releases it. The lock follows the open
// description, so it conflicts with every other holder, in this or another
// process, and the kernel drops it when the holder exits.
func lockDir(dir string) (func(), error) {
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: dir, Err: err}
	}
	if err = flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		unix.Close(fd)
		if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
			err = errLockHeld
		}
		return nil, &os.PathError{Op: "flock", Path: dir, Err: err}
	}
	file := os.NewFile(uintptr(fd), dir)
	held, err := file.Stat()
	if err == nil {
		var current os.FileInfo
		current, err = os.Lstat(dir)
		if err == nil && !os.SameFile(held, current) {
			err = os.ErrNotExist
		}
	}
	if err != nil {
		file.Close()
		return nil, err
	}
	return func() { file.Close() }, nil
}
