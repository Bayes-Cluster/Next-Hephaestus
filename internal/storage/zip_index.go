package storage

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"io"
)

// ZIP APPNOTE sections 4.3.12-4.3.16 and 4.5.3 define the offsets
// below. archive/zip parses and extracts entries; this cursor only locates
// their local headers, which archive/zip does not expose.
type zipDirectoryIndex struct {
	source                       io.ReaderAt
	base, start, nextOffset, end int64
}

func openZIPDirectoryIndex(source io.ReaderAt, size int64, commentLength int) (*zipDirectoryIndex, error) {
	le := binary.LittleEndian
	tailSize := min(size, 22+65535)
	tail := make([]byte, tailSize)
	if _, err := source.ReadAt(tail, size-tailSize); err != nil {
		return nil, err
	}
	for i := len(tail) - 22; i >= 0; i-- {
		record := tail[i:]
		if le.Uint32(record) != 0x06054b50 || int(le.Uint16(record[20:])) != commentLength || len(record) < 22+commentLength {
			continue
		}
		end := size - tailSize + int64(i)
		length, relative := uint64(le.Uint32(record[12:])), uint64(le.Uint32(record[16:]))
		if le.Uint16(record[10:]) == 0xffff || length == 0xffffffff || relative == 0xffffffff {
			var locator [20]byte
			if end >= 20 {
				if _, err := source.ReadAt(locator[:], end-20); err != nil {
					return nil, err
				}
			}
			if le.Uint32(locator[:]) == 0x07064b50 {
				offset := le.Uint64(locator[8:])
				if end < 76 || offset > uint64(end-76) {
					return nil, zip.ErrFormat
				}
				var extended [56]byte
				if _, err := source.ReadAt(extended[:], int64(offset)); err != nil {
					return nil, err
				}
				if le.Uint32(extended[:]) != 0x06064b50 {
					return nil, zip.ErrFormat
				}
				end = int64(offset)
				length, relative = le.Uint64(extended[40:]), le.Uint64(extended[48:])
			}
		}
		if length > uint64(end) || relative > uint64(end)-length {
			return nil, zip.ErrFormat
		}
		start := end - int64(length)
		base := start - int64(relative)
		// archive/zip accepts a directory at its recorded offset when
		// padding before the end record makes the inferred base positive.
		if base > 0 {
			var header [46]byte
			if _, err := source.ReadAt(header[:], int64(relative)); err == nil && le.Uint32(header[:]) == 0x02014b50 {
				recordSize := uint64(len(header)) + uint64(le.Uint16(header[28:])) +
					uint64(le.Uint16(header[30:])) + uint64(le.Uint16(header[32:]))
				if recordSize <= length {
					base, start = 0, int64(relative)
					end = start + int64(length)
				}
			}
		}
		return &zipDirectoryIndex{source: source, base: base, start: start, nextOffset: start, end: end}, nil
	}
	return nil, zip.ErrFormat
}

func (index *zipDirectoryIndex) next(entry *zip.File) (int64, error) {
	le := binary.LittleEndian
	var header [46]byte
	if index.end-index.nextOffset < int64(len(header)) {
		return 0, zip.ErrFormat
	}
	if _, err := index.source.ReadAt(header[:], index.nextOffset); err != nil {
		return 0, err
	}
	nameLength, extraLength, commentLength := int(le.Uint16(header[28:])), int(le.Uint16(header[30:])), int(le.Uint16(header[32:]))
	fieldsOffset := index.nextOffset + int64(len(header))
	index.nextOffset = fieldsOffset + int64(nameLength+extraLength+commentLength)
	if le.Uint32(header[:]) != 0x02014b50 || index.nextOffset > index.end || nameLength != len(entry.Name) {
		return 0, zip.ErrFormat
	}
	if !entry.FileInfo().IsDir() {
		return 0, nil
	}
	fields := make([]byte, nameLength+extraLength)
	if _, err := index.source.ReadAt(fields, fieldsOffset); err != nil {
		return 0, err
	}
	if string(fields[:nameLength]) != entry.Name || !bytes.Equal(fields[nameLength:], entry.Extra) {
		return 0, zip.ErrFormat
	}
	offset := uint64(le.Uint32(header[42:]))
	if offset == 0xffffffff {
		extra := fields[nameLength:]
		found := false
		for len(extra) >= 4 {
			length := int(le.Uint16(extra[2:]))
			if length > len(extra)-4 {
				return 0, zip.ErrFormat
			}
			if le.Uint16(extra) == 1 {
				skip := 0
				if le.Uint32(header[24:]) == 0xffffffff {
					skip += 8
				}
				if le.Uint32(header[20:]) == 0xffffffff {
					skip += 8
				}
				if length < skip+8 {
					return 0, zip.ErrFormat
				}
				offset = le.Uint64(extra[4+skip:])
				found = true
				break
			}
			extra = extra[4+length:]
		}
		if !found {
			return 0, zip.ErrFormat
		}
	}
	if offset >= uint64(index.start-index.base) {
		return 0, zip.ErrFormat
	}
	return index.base + int64(offset), nil
}
