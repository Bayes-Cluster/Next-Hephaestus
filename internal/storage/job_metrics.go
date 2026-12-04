package storage

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
)

const MetricOutputLimit = 1 << 20

type MetricCursor struct {
	Offset int64  `json:"offset"`
	Stamp  string `json:"stamp"`
}

type MetricBatch struct {
	Cursors map[string]MetricCursor `json:"cursors"`
	Points  []TFScalar              `json:"points"`
}

func ScanJobMetrics(ctx context.Context, mount, base string, cursors map[string]MetricCursor) (MetricBatch, error) {
	out := MetricBatch{Cursors: make(map[string]MetricCursor)}
	root, err := os.Open(mount)
	if err != nil {
		return out, err
	}
	defer root.Close()
	run, err := openBrowsePath(root, base, unix.O_DIRECTORY)
	if errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	defer run.Close()
	remaining := 2000
	var walk func(*os.File, string, int) error
	walk = func(dir *os.File, prefix string, depth int) error {
		names, err := dir.Readdirnames(remaining + 1)
		if err != nil && err != io.EOF {
			return err
		}
		if len(names) > remaining {
			return fmt.Errorf("metrics directory exceeds scan limit")
		}
		remaining -= len(names)
		slices.Sort(names)
		for _, name := range names {
			if err := ctx.Err(); err != nil {
				return err
			}
			rel := path.Join(prefix, name)
			if ValidateBrowse(rel, false, 0) != nil {
				continue
			}
			var stat unix.Stat_t
			if unix.Fstatat(int(dir.Fd()), name, &stat, unix.AT_SYMLINK_NOFOLLOW) != nil {
				continue
			}
			switch stat.Mode & unix.S_IFMT {
			case unix.S_IFDIR:
				if depth < 8 {
					child, err := openBrowsePath(dir, name, unix.O_DIRECTORY)
					if err == nil {
						err = walk(child, rel, depth+1)
						child.Close()
						if err != nil {
							return err
						}
					}
				}
			case unix.S_IFREG:
				if !strings.HasPrefix(name, "events.out.tfevents.") || len(out.Cursors) >= 64 {
					continue
				}
				file, err := openBrowsePath(dir, name, 0)
				if err == nil {
					cursor, err := scanMetricFile(ctx, file, cursors[rel], &out.Points)
					file.Close()
					if err == nil {
						out.Cursors[rel] = cursor
					}
				}
			}
		}
		return nil
	}
	return out, walk(run, "", 0)
}

func scanMetricFile(ctx context.Context, file *os.File, cursor MetricCursor, points *[]TFScalar) (MetricCursor, error) {
	var stat unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &stat); err != nil {
		return cursor, err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Nlink != 1 {
		return cursor, fs.ErrInvalid
	}
	stamp := func(offset int64) string {
		size := min(offset, 128)
		var tail [128]byte
		if _, err := file.ReadAt(tail[:size], offset-size); err != nil {
			return ""
		}
		return fmt.Sprintf("%d:%x", stat.Ino, sha256.Sum256(tail[:size]))
	}
	if cursor.Offset < 0 || cursor.Offset > stat.Size || cursor.Stamp != stamp(cursor.Offset) {
		cursor.Offset = 0
	}
	start := len(*points)
	next, _ := readTFEvents(ctx, file, cursor.Offset, 256<<10, func() bool {
		return len(*points)-start >= 16
	}, func(point TFScalar) error {
		if len(point.Tag) <= 128 && !strings.ContainsRune(point.Tag, 0) && len(*points)-start < 16 {
			*points = append(*points, point)
		}
		return nil
	})
	return MetricCursor{Offset: next, Stamp: stamp(next)}, nil
}
