package storage

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// errLockHeld marks a lock that another holder keeps.
var errLockHeld = errors.New("locked by another process")

// workDir is the directory that serves one version alone. It carries the lock
// of the running attempt, its staging tree and download, and the previous
// destination while a swap is under way. Its name is the exact directory name
// of the version, and nothing ever looks it up by pattern, so the work of two
// versions such as v1 and v1-debug cannot be mistaken for each other.
func workDir(target string) string {
	return filepath.Join(filepath.Dir(target), ".unpack-"+filepath.Base(target))
}

// lockWork locks the work directory of target and holds the lock until the
// returned function runs. The lock is taken before anything in the directory
// is inspected and outlives the publication, so two attempts for the same
// version never both get to extract, and whatever an earlier attempt left in
// the directory is no longer in use once the lock is held.
func lockWork(dir string) (unlock func(), err error) {
	for range 8 {
		unlock, err = lockDir(dir)
		if err == nil || !errors.Is(err, fs.ErrNotExist) {
			return unlock, err
		}
		// No earlier attempt left one, or a finishing attempt removed it.
		if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
	}
	return nil, errors.New("work directory kept being removed")
}

// resetWork runs under the lock, where no other attempt is alive for the
// version: it settles a swap that an earlier attempt did not finish and
// removes the staging tree and download it left behind.
func resetWork(work, target string) error {
	if err := settlePrevious(target, filepath.Join(work, "previous")); err != nil {
		return err
	}
	if err := os.RemoveAll(filepath.Join(work, "data")); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(work, "archive")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// settlePrevious settles a swap that its attempt did not finish. The previous
// destination left its place only for the new tree: while that tree is absent
// it returns, and once the tree is in place it is dropped.
func settlePrevious(target, previous string) error {
	if _, err := os.Lstat(previous); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	if _, err := os.Lstat(target); errors.Is(err, fs.ErrNotExist) {
		return os.Rename(previous, target)
	} else if err != nil {
		return err
	}
	return os.Remove(previous)
}

// swap publishes on a volume that does not replace a directory in place. The
// empty destination steps aside to previous, outside the scratch of this
// attempt, and the tree takes its place.
func swap(staging, target, previous string) error {
	if err := os.Rename(target, previous); err != nil {
		return err
	}
	if err := os.Rename(staging, target); err != nil {
		return errors.Join(err, undoSwap(previous, target))
	}
	return nil
}

// undoSwap puts the previous destination back. When that fails too it stays at
// previous, where the next attempt of the version finds and settles it.
func undoSwap(previous, target string) error {
	if err := os.Rename(previous, target); err != nil {
		return fmt.Errorf("the previous destination is kept at %s: %w", previous, err)
	}
	return nil
}
