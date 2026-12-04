//go:build !unix

package storage

func lockDir(string) (func(), error) { return nil, errNoDirLocks }
