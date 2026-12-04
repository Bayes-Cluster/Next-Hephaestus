package storage

import (
	"bytes"
	"context"
	"encoding/binary"
	"hash/crc32"
	"math"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"
)

func eventField(n protowire.Number, b []byte) []byte {
	return protowire.AppendBytes(protowire.AppendTag(nil, n, protowire.BytesType), b)
}

func eventFixture() []byte {
	simple := protowire.AppendFixed32(protowire.AppendTag(eventField(1, []byte("loss")), 2, protowire.Fixed32Type), math.Float32bits(1.5))
	tensor := append([]byte{8, 2, 18, 0}, eventField(4, binary.LittleEndian.AppendUint64(nil, math.Float64bits(2.5)))...)
	scalar := append(eventField(1, []byte("eval")), eventField(8, tensor)...)
	vector := append(eventField(1, []byte("vector")), eventField(8, append(tensor, 18, 2, 18, 0))...)
	summary := append(eventField(1, simple), eventField(1, scalar)...)
	summary = append(summary, eventField(1, vector)...)
	return append([]byte{16, 7}, eventField(5, summary)...)
}

func recordFixture(data []byte) []byte {
	checksum := func(b []byte) uint32 {
		c := crc32.Checksum(b, crc32.MakeTable(crc32.Castagnoli))
		return (c>>15 | c<<17) + 0xa282ead8
	}
	b := binary.LittleEndian.AppendUint64(nil, uint64(len(data)))
	b = binary.LittleEndian.AppendUint32(b, checksum(b))
	b = append(b, data...)
	return binary.LittleEndian.AppendUint32(b, checksum(data))
}

func TestReadTFEventsResume(t *testing.T) {
	record := recordFixture(eventFixture())
	source := append(bytes.Clone(record), record...)
	for cut := range len(record) {
		var got []TFScalar
		emit := func(s TFScalar) error { got = append(got, s); return nil }
		offset, err := ReadTFEvents(context.Background(), bytes.NewReader(source[:len(record)+cut]), 0, emit)
		if err != nil || offset != int64(len(record)) || len(got) != 2 || got[0].Tag != "loss" || got[0].Step != 7 || got[0].Value != 1.5 || got[1].Tag != "eval" || got[1].Value != 2.5 {
			t.Fatalf("cut %d: offset=%d scalars=%+v err=%v", cut, offset, got, err)
		}
		offset, err = ReadTFEvents(context.Background(), bytes.NewReader(source), offset, emit)
		if err != nil || offset != int64(len(source)) || len(got) != 4 {
			t.Fatalf("resume: offset=%d scalars=%+v err=%v", offset, got, err)
		}
	}
}

func TestReadTFEventsRejectsInvalidFrames(t *testing.T) {
	oversized := binary.LittleEndian.AppendUint64(nil, maxTFRecordSize+1)
	oversized = binary.LittleEndian.AppendUint32(oversized, maskedTFCRC(oversized))
	for _, tc := range []struct {
		data []byte
		want string
	}{
		{recordFixture([]byte{0}), "protobuf"},
		{oversized, "size"},
		{recordFixture(eventFixture()), "payload CRC"},
		{recordFixture(eventFixture()), "length CRC"},
	} {
		switch tc.want {
		case "payload CRC":
			tc.data[len(tc.data)-1] ^= 1
		case "length CRC":
			tc.data[8] ^= 1
		}
		offset, err := ReadTFEvents(context.Background(), bytes.NewReader(tc.data), 0, func(TFScalar) error {
			t.Fatal("emitted from rejected frame")
			return nil
		})
		if offset != 0 || err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("want %q: offset=%d err=%v", tc.want, offset, err)
		}
	}
}

func TestReadTFEventsReusesBuffer(t *testing.T) {
	record := recordFixture(eventField(3, bytes.Repeat([]byte("x"), 4096)))
	data := bytes.Repeat(record, 256)
	allocations := testing.AllocsPerRun(3, func() {
		offset, err := ReadTFEvents(context.Background(), bytes.NewReader(data), 0, func(TFScalar) error {
			t.Fatal("unexpected scalar")
			return nil
		})
		if offset != int64(len(data)) || err != nil {
			t.Fatalf("offset=%d err=%v", offset, err)
		}
	})
	if allocations > 5 {
		t.Fatalf("allocated %.0f times for 256 records", allocations)
	}
}

func TestReadTFEventsTensorEncoding(t *testing.T) {
	packed := eventField(5, binary.LittleEndian.AppendUint32(nil, math.Float32bits(3.25)))
	for _, tc := range []struct {
		name string
		body []byte
		want int
	}{
		{"packed", packed, 1},
		{"unpacked", protowire.AppendFixed32([]byte{45}, math.Float32bits(3.25)), 1},
		{"multiple values", append(bytes.Clone(packed), packed...), 0},
		{"unknown rank", append([]byte{18, 2, 24, 1}, packed...), 0},
		{"empty vector", []byte{18, 2, 18, 0}, 0},
		{"wrong value field", protowire.AppendFixed64([]byte{49}, math.Float64bits(3.25)), 0},
		{"malformed packed float", eventField(5, []byte{1}), 0},
		{"wrong content size", eventField(4, []byte{1}), 0},
		{"nonfinite", protowire.AppendFixed32([]byte{45}, math.Float32bits(float32(math.Inf(1)))), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tensor := eventField(8, append([]byte{8, 1}, tc.body...))
			value := append(eventField(1, []byte("loss")), tensor...)
			record := recordFixture(eventField(5, eventField(1, value)))
			count := 0
			offset, err := ReadTFEvents(context.Background(), bytes.NewReader(record), 0, func(s TFScalar) error {
				count++
				if s.Value != 3.25 {
					t.Fatalf("unexpected scalar: %+v", s)
				}
				return nil
			})
			if err != nil || offset != int64(len(record)) || count != tc.want {
				t.Fatalf("offset=%d count=%d err=%v", offset, count, err)
			}
		})
	}
}
