package storage

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// CopyArtifact stages an immutable version and commits it with a directory
// rename. An existing destination means an earlier attempt already committed:
// a publication retried after its Job vanished, or an import of a version that
// already holds its copy.
func CopyArtifact(sourceRoot, sourcePath, target, previous string) error {
	if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	root, err := os.OpenRoot(sourceRoot)
	if err != nil {
		return err
	}
	defer root.Close()
	source, err := root.OpenRoot(sourcePath)
	if err != nil {
		return err
	}
	defer source.Close()
	parent := filepath.Dir(target)
	if err := os.MkdirAll(parent, 0755); err != nil {
		return err
	}
	staging, err := os.MkdirTemp(parent, ".copy-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(staging)
	err = fs.WalkDir(source.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || name == "." {
			return err
		}
		dst := filepath.Join(staging, name)
		if entry.IsDir() {
			return os.Mkdir(dst, 0755)
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("artifact entry %q is not a regular file or directory", name)
		}
		f, err := source.Open(name)
		if err != nil {
			return err
		}
		defer f.Close()
		if previous != "" {
			if old := filepath.Join(previous, name); sameFileContent(f, old) && os.Link(old, dst) == nil {
				return nil
			}
			if _, err := f.Seek(0, io.SeekStart); err != nil {
				return err
			}
		}
		out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
		if err != nil {
			return err
		}
		_, err = io.Copy(out, f)
		return errors.Join(err, out.Close())
	})
	if err != nil {
		return err
	}
	if err := os.Chmod(staging, 0755); err != nil {
		return err
	}
	if err := os.Rename(staging, target); err != nil {
		if info, lookup := os.Stat(target); lookup == nil && info.IsDir() {
			return nil
		}
		return err
	}
	return nil
}

func sameFileContent(file *os.File, previous string) bool {
	old, err := os.Open(previous)
	if err != nil {
		return false
	}
	defer old.Close()
	a, err := file.Stat()
	if err != nil {
		return false
	}
	b, err := old.Stat()
	if err != nil || !b.Mode().IsRegular() || a.Size() != b.Size() {
		return false
	}
	left, right := sha256.New(), sha256.New()
	_, err = io.Copy(left, file)
	if err != nil {
		return false
	}
	_, err = io.Copy(right, old)
	return err == nil && string(left.Sum(nil)) == string(right.Sum(nil))
}
