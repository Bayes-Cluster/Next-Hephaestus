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
	Frame  string `json:"frame,omitempty"`
	Skip   int    `json:"skip,omitempty"`
}

type MetricBatch struct {
	Cursors map[string]MetricCursor `json:"cursors"`
	Points  []TFScalar              `json:"points"`
	// More reports that the scan stopped before it reached the end of every file,
	// so another scan can collect points this one left behind.
	More bool `json:"more,omitempty"`
}

// ScanJobMetrics walks a run directory and collects new scalar points into one batch. The
// allowance caps how many points a single file adds to the batch: live scans spread the
// batch across files with 16, terminal scans fill the batch from one file with 256.
func ScanJobMetrics(ctx context.Context, mount, base string, cursors map[string]MetricCursor, allowance int) (MetricBatch, error) {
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
	files := make(map[string]string)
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
				if strings.HasPrefix(name, "events.out.tfevents.") {
					files[rel] = metricFileKey(rel)
				}
			}
		}
		return nil
	}
	if err := walk(run, "", 0); err != nil {
		return out, err
	}
	names := make([]string, 0, len(files))
	for name, key := range files {
		names = append(names, name)
		if cursor, ok := cursors[key]; ok {
			out.Cursors[key] = cursor
		}
	}
	slices.Sort(names)
	after := cursors[""].Stamp
	first, _ := slices.BinarySearch(names, after)
	if first < len(names) && names[first] == after {
		first++
	}
	budget := int64(256 << 10)
	for i := range min(64, len(names)) {
		name := names[(first+i)%len(names)]
		key := files[name]
		file, err := openBrowsePath(run, name, 0)
		if err == nil {
			cursor, more, stop, err := scanMetricFile(ctx, file, cursors[key], allowance, &budget, &out.Points)
			file.Close()
			if err != nil {
				return out, err
			}
			out.Cursors[key] = cursor
			if more {
				out.More = true
			}
			if stop {
				break
			}
		}
		out.Cursors[""] = MetricCursor{Stamp: name}
		if budget <= 0 || len(out.Points) >= 256 {
			// Data left in unvisited files needs a later scan; anything left in this file
			// already set More above.
			if i+1 < min(64, len(names)) {
				out.More = true
			}
			break
		}
	}
	// The rotation visits at most 64 files per scan, so a larger directory leaves files
	// for the next scan.
	if len(names) > 64 {
		out.More = true
	}
	return out, ctx.Err()
}

func metricFileKey(name string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(name)))
}

// scanMetricFile reads one events file forward from its cursor. The returned more flag
// marks data the batch left behind for a later scan; the stop flag reports a frame the
// byte budget refused, which ends the whole scan because no later frame would fit either.
func scanMetricFile(ctx context.Context, file *os.File, cursor MetricCursor, allowance int, budget *int64, points *[]TFScalar) (MetricCursor, bool, bool, error) {
	var stat unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &stat); err != nil {
		return cursor, false, false, err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Nlink != 1 {
		return cursor, false, false, nil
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
		cursor = MetricCursor{}
	}
	limit := min(len(*points)+allowance, 256)
	more, stop := false, false
	next, err := readTFEvents(ctx, file, cursor.Offset, func(size int64) bool {
		// Allow one oversized first frame for progress, subject to the parser's
		// 16 MiB payload limit. Subsequent frames must fit before reading.
		if len(*points) >= limit {
			more = true
			return false
		}
		if size > *budget && *budget != 256<<10 {
			more, stop = true, true
			return false
		}
		*budget -= size
		return true
	}, func(payload []byte) (bool, error) {
		frame := fmt.Sprintf("%x", sha256.Sum256(payload))
		skip := 0
		if cursor.Frame == frame {
			skip = cursor.Skip
		}
		count, start := 0, len(*points)
		err := decodeTFEvent(payload, func(point TFScalar) error {
			if len(point.Tag) > 128 || strings.ContainsRune(point.Tag, 0) {
				return nil
			}
			count++
			if count > skip && len(*points) < limit {
				*points = append(*points, point)
			}
			return nil
		})
		if err != nil {
			*points = (*points)[:start]
			return false, err
		}
		written := skip + len(*points) - start
		if count > written {
			cursor.Frame, cursor.Skip = frame, written
			more = true
			return false, nil
		}
		cursor.Frame, cursor.Skip = "", 0
		return true, nil
	})
	if ctx.Err() != nil {
		return cursor, false, false, ctx.Err()
	}
	if err != nil && next != cursor.Offset {
		cursor.Frame, cursor.Skip = "", 0
	}
	cursor.Offset, cursor.Stamp = next, stamp(next)
	return cursor, more, stop, nil
}
