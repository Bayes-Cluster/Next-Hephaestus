package storage

import (
	"errors"
	"os"
	"path/filepath"
)

var (
	errLockHeld   = errors.New("directory is locked by another process")
	errNoDirLocks = errors.New("directory locks are unavailable")
)

func scratchPrefix(target string) string {
	return ".unpack-" + filepath.Base(target) + "-"
}

// sweepScratch removes the scratch directories of attempts whose helper is
// gone. It holds the lock of each directory while removing it, so it never
// touches the scratch of a running helper; finding one stops this attempt.
// Without directory locks a dead attempt cannot be told from a running one,
// so nothing is removed.
func sweepScratch(parent, prefix string) error {
	stale, _ := filepath.Glob(filepath.Join(parent, prefix+"*"))
	for _, dir := range stale {
		unlock, err := lockDir(dir)
		switch {
		case errors.Is(err, errLockHeld):
			return errors.New("another unpack of this version is in progress")
		case errors.Is(err, errNoDirLocks):
			return nil
		case err != nil:
			return err
		}
		err = os.RemoveAll(dir)
		unlock()
		if err != nil {
			return err
		}
	}
	return nil
}

// newScratch creates a scratch directory and holds its lock for the rest of
// this attempt, so that a concurrent attempt cannot sweep it.
func newScratch(parent, prefix string) (scratch string, unlock func(), err error) {
	for range 8 {
		if scratch, err = os.MkdirTemp(parent, prefix); err != nil {
			return "", nil, err
		}
		unlock, err = lockDir(scratch)
		switch {
		case err == nil:
			return scratch, unlock, nil
		case errors.Is(err, errLockHeld):
			// Swept between creation and lock; try another name.
		case errors.Is(err, errNoDirLocks):
			return scratch, func() {}, nil
		default:
			os.RemoveAll(scratch)
			return "", nil, err
		}
	}
	os.RemoveAll(scratch)
	return "", nil, errors.New("scratch directory was removed repeatedly")
}
