//go:build !unix

package storage

import "errors"

// flock stands in for the lock call of a platform without advisory locks.
var flock = func(int, int) error { return errors.New("advisory locks are unavailable") }

func lockDir(string) (func(), error) { return nil, flock(0, 0) }
