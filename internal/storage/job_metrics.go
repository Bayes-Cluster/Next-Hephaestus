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
	// More reports that files of this run still hold data no scan has collected, so
	// another scan can collect points this one left behind.
	More bool `json:"more,omitempty"`
	// Stalled reports a scan that found such data but collected no points and moved no
	// cursor, so rescanning the same state cannot make progress either.
	Stalled bool `json:"stalled,omitempty"`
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
	// Terminal scans fill the batch with the full allowance, and their status must not
	// lie about completeness: anything beyond the walk depth fails them. A live scan
	// keeps collecting what it can from the files within the limit.
	terminal := allowance >= 256
	remaining := 2000
	files := make(map[string]string)
	sizes := make(map[string]int64)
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
			if err := unix.Fstatat(int(dir.Fd()), name, &stat, unix.AT_SYMLINK_NOFOLLOW); err != nil {
				// A directory that can be listed but not searched hides every entry below
				// it; a terminal scan fails on it, a live scan keeps what it can read.
				if !terminal {
					continue
				}
				return fmt.Errorf("metrics entry %s: %w", rel, err)
			}
			switch stat.Mode & unix.S_IFMT {
			case unix.S_IFDIR:
				if depth < 8 {
					child, err := openBrowsePath(dir, name, unix.O_DIRECTORY)
					if err != nil {
						if !terminal {
							// A live scan keeps collecting what it can from the files it can
							// read.
							continue
						}
						// A subdirectory the scanner cannot open is out of reach entirely;
						// whatever it holds would be silently unlisted.
						return fmt.Errorf("metrics subdirectory %s: %w", rel, err)
					}
					if err := walk(child, rel, depth+1); err != nil {
						child.Close()
						return err
					}
					child.Close()
				} else if terminal {
					// Whatever a directory beyond the walk depth holds is out of reach, so
					// its presence fails a terminal scan like the entry limit does.
					return fmt.Errorf("metrics directory nesting exceeds scan limit")
				}
			case unix.S_IFREG:
				if strings.HasPrefix(name, "events.out.tfevents.") {
					files[rel] = metricFileKey(rel)
					sizes[rel] = int64(stat.Size)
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
	readOut := make(map[string]bool)
	progress := false
	for range min(64, len(names)) {
		name := names[first%len(names)]
		key := files[name]
		file, err := openBrowsePath(run, name, 0)
		if err == nil {
			cursor, skipped, err := scanMetricFile(ctx, file, cursors[key], allowance, &budget, &out.Points)
			file.Close()
			if err != nil {
				return out, err
			}
			if skipped {
				// A file deliberately left unread counts as read out.
				readOut[key] = true
			} else {
				if out.Cursors[key] != cursor {
					progress = true
				}
				out.Cursors[key] = cursor
			}
		}
		out.Cursors[""] = MetricCursor{Stamp: name}
		first = (first + 1) % len(names)
		if budget <= 0 || len(out.Points) >= 256 {
			break
		}
	}
	// More means files of this run still hold data no scan has collected: any events file
	// whose saved cursor does not sit at the recorded end of file. Twelve bytes are the
	// smallest record, so a torn tail of fewer bytes counts as read out. A cursor past
	// the size is invalid (the file was replaced by a shorter one) and restarts from
	// zero, so it counts as unread; files the scan could not open keep their old cursor
	// and count as unread too, which reports pending — or, for a terminal scan with no
	// other progress, the stalled flag the server turns into failed.
	for name, key := range files {
		if readOut[key] {
			continue
		}
		if offset := out.Cursors[key].Offset; offset+12 <= sizes[name] || offset > sizes[name] {
			out.More = true
			break
		}
	}
	// Data is left but neither points were appended nor a cursor moved: rescanning the
	// same state cannot make progress either.
	out.Stalled = out.More && !progress
	return out, ctx.Err()
}

func metricFileKey(name string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(name)))
}

// scanMetricFile reads one events file forward from its cursor. skipped reports a file
// that is deliberately not read (more than one link), which counts as read out. A parse
// error is returned so the scan fails instead of reporting the file read out.
func scanMetricFile(ctx context.Context, file *os.File, cursor MetricCursor, allowance int, budget *int64, points *[]TFScalar) (MetricCursor, bool, error) {
	var stat unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &stat); err != nil {
		return cursor, false, err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Nlink != 1 {
		return cursor, true, nil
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
	next, err := readTFEvents(ctx, file, cursor.Offset, func(size int64) bool {
		// Allow one oversized first frame for progress, subject to the parser's
		// 16 MiB payload limit. Subsequent frames must fit before reading.
		if len(*points) >= limit {
			return false
		}
		if size > *budget && *budget != 256<<10 {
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
			return false, nil
		}
		cursor.Frame, cursor.Skip = "", 0
		return true, nil
	})
	if ctx.Err() != nil {
		return cursor, false, ctx.Err()
	}
	if err != nil && next != cursor.Offset {
		cursor.Frame, cursor.Skip = "", 0
	}
	cursor.Offset, cursor.Stamp = next, stamp(next)
	return cursor, false, err
}
