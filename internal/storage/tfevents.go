package storage

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"math"
	"math/bits"
	"unicode/utf8"

	"google.golang.org/protobuf/encoding/protowire"
)

const maxTFRecordSize = 16 << 20

var tfRecordCRC = crc32.MakeTable(crc32.Castagnoli)

type TFScalar struct {
	Tag      string  `json:"tag"`
	Step     int64   `json:"step"`
	WallTime float64 `json:"wall_time"`
	Value    float64 `json:"value"`
}

// MetricsPage is one page of a job's collected training scalars, the shape the REST route, the
// client and the MCP tool all share. Next carries the encoded cursor of the following page.
type MetricsPage struct {
	Points     []TFScalar `json:"points"`
	Next       string     `json:"next,omitempty"`
	Collection string     `json:"collection"`
}

func maskedTFCRC(b []byte) uint32 {
	return bits.RotateLeft32(crc32.Checksum(b, tfRecordCRC), -15) + 0xa282ead8
}

// ReadTFEvents returns the byte offset after the last processed frame. An
// incomplete final frame is retried from its starting offset on the next call.
func ReadTFEvents(ctx context.Context, src io.ReadSeeker, offset int64, emit func(TFScalar) error) (int64, error) {
	return readTFEvents(ctx, src, offset, nil, func(payload []byte) (bool, error) {
		return true, decodeTFEvent(payload, emit)
	})
}

func readTFEvents(ctx context.Context, src io.ReadSeeker, offset int64, allowFrame func(int64) bool, consume func([]byte) (bool, error)) (int64, error) {
	if offset < 0 {
		return offset, errors.New("negative TFRecord offset")
	}
	end, err := src.Seek(0, io.SeekEnd)
	if err != nil {
		return offset, err
	}
	if offset > end {
		return offset, fmt.Errorf("TFRecord offset %d exceeds file size %d", offset, end)
	}
	if _, err := src.Seek(offset, io.SeekStart); err != nil {
		return offset, err
	}
	var header [12]byte
	var footer [4]byte
	var payload []byte
	for offset < end {
		if err := ctx.Err(); err != nil {
			return offset, err
		}
		if end-offset < int64(len(header)) {
			break
		}
		if _, err := io.ReadFull(src, header[:]); err != nil {
			return offset, err
		}
		if maskedTFCRC(header[:8]) != binary.LittleEndian.Uint32(header[8:]) {
			return offset, fmt.Errorf("TFRecord at %d: length CRC mismatch", offset)
		}
		size := binary.LittleEndian.Uint64(header[:8])
		if size > maxTFRecordSize {
			return offset, fmt.Errorf("TFRecord at %d: size %d exceeds %d bytes", offset, size, maxTFRecordSize)
		}
		frameSize := int64(size) + 16
		if frameSize > end-offset || allowFrame != nil && !allowFrame(frameSize) {
			break
		}
		if int(size) > cap(payload) {
			payload = make([]byte, int(size))
		}
		payload = payload[:int(size)]
		if _, err := io.ReadFull(src, payload); err != nil {
			return offset, err
		}
		if _, err := io.ReadFull(src, footer[:]); err != nil {
			return offset, err
		}
		if maskedTFCRC(payload) != binary.LittleEndian.Uint32(footer[:]) {
			return offset, fmt.Errorf("TFRecord at %d: payload CRC mismatch", offset)
		}
		complete, err := consume(payload)
		if err != nil {
			return offset, fmt.Errorf("TFRecord at %d: %w", offset, err)
		}
		if !complete {
			break
		}
		offset += frameSize
	}
	return offset, nil
}

type tfField struct {
	number protowire.Number
	kind   protowire.Type
	data   []byte
	value  uint64
}

func walkTFFields(data []byte, visit func(tfField) error) error {
	for len(data) > 0 {
		number, kind, n := protowire.ConsumeTag(data)
		if n < 0 {
			return fmt.Errorf("invalid protobuf tag: %w", protowire.ParseError(n))
		}
		data = data[n:]
		f := tfField{number: number, kind: kind}
		switch kind {
		case protowire.BytesType:
			f.data, n = protowire.ConsumeBytes(data)
		case protowire.VarintType:
			f.value, n = protowire.ConsumeVarint(data)
		case protowire.Fixed32Type:
			var value uint32
			value, n = protowire.ConsumeFixed32(data)
			f.value = uint64(value)
		case protowire.Fixed64Type:
			f.value, n = protowire.ConsumeFixed64(data)
		default:
			n = protowire.ConsumeFieldValue(number, kind, data)
		}
		if n < 0 {
			return fmt.Errorf("invalid protobuf field %d: %w", number, protowire.ParseError(n))
		}
		if err := visit(f); err != nil {
			return err
		}
		data = data[n:]
	}
	return nil
}

func decodeTFEvent(data []byte, emit func(TFScalar) error) error {
	var scalar TFScalar
	var summary []byte
	if err := walkTFFields(data, func(f tfField) error {
		switch {
		case f.number == 1 && f.kind == protowire.Fixed64Type:
			scalar.WallTime = math.Float64frombits(f.value)
		case f.number == 2 && f.kind == protowire.VarintType:
			scalar.Step = int64(f.value)
		case f.number == 5 && f.kind == protowire.BytesType:
			summary = f.data
		}
		return nil
	}); err != nil {
		return err
	}
	if !finiteTFScalar(scalar.WallTime) {
		return nil
	}
	return walkTFFields(summary, func(f tfField) error {
		if f.number != 1 || f.kind != protowire.BytesType {
			return nil
		}
		var tag, tensor []byte
		var simple, valid bool
		var value float64
		err := walkTFFields(f.data, func(v tfField) error {
			switch {
			case v.number == 1 && v.kind == protowire.BytesType:
				tag = v.data
			case v.number == 2 && v.kind == protowire.Fixed32Type:
				value = float64(math.Float32frombits(uint32(v.value)))
				simple, valid = true, true
			case v.number == 8 && v.kind == protowire.BytesType:
				tensor, simple = v.data, false
			case (v.number == 3 || v.number == 4 || v.number == 5 || v.number == 6) && v.kind == protowire.BytesType:
				tensor, simple = nil, false
			}
			return nil
		})
		if err != nil {
			return err
		}
		if !simple {
			value, valid = decodeTFTensor(tensor)
		}
		if valid && len(tag) > 0 && utf8.Valid(tag) && finiteTFScalar(value) {
			point := scalar
			point.Tag, point.Value = string(tag), value
			return emit(point)
		}
		return nil
	})
}

func finiteTFScalar(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

// TensorProto stores scalar numbers either in tensor_content (little endian)
// or in a dtype-specific repeated field, packed or unpacked.
func decodeTFTensor(data []byte) (float64, bool) {
	var dtype uint64
	var content []byte
	scalarShape := true
	err := walkTFFields(data, func(f tfField) error {
		switch {
		case f.number == 1 && f.kind == protowire.VarintType:
			dtype = f.value
		case f.number == 2 && f.kind == protowire.BytesType:
			return walkTFFields(f.data, func(d tfField) error {
				if d.number == 2 || (d.number == 3 && d.value != 0) {
					scalarShape = false
				}
				return nil
			})
		case f.number == 4 && f.kind == protowire.BytesType:
			content = f.data
		}
		return nil
	})
	if err != nil || !scalarShape {
		return 0, false
	}

	var field protowire.Number
	kind, width := protowire.VarintType, 4
	switch dtype {
	case 1: // DT_FLOAT
		field, kind = 5, protowire.Fixed32Type
	case 2: // DT_DOUBLE
		field, kind, width = 6, protowire.Fixed64Type, 8
	case 3: // DT_INT32
		field = 7
	case 4, 6: // DT_UINT8, DT_INT8
		field, width = 7, 1
	case 5, 17: // DT_INT16, DT_UINT16
		field, width = 7, 2
	case 9: // DT_INT64
		field, width = 10, 8
	case 10: // DT_BOOL
		field, width = 11, 1
	case 14, 19: // DT_BFLOAT16, DT_HALF
		field, width = 13, 2
	case 22: // DT_UINT32
		field = 16
	case 23: // DT_UINT64
		field, width = 17, 8
	default:
		return 0, false
	}
	var raw uint64
	if len(content) > 0 {
		if len(content) != width {
			return 0, false
		}
		for i, b := range content {
			raw |= uint64(b) << (8 * i)
		}
	} else {
		found, valid, otherValues := false, true, false
		err = walkTFFields(data, func(f tfField) error {
			if f.number != field {
				if f.number >= 5 && f.number <= 18 {
					otherValues = true
				}
				return nil
			}
			if f.kind == protowire.BytesType && len(f.data) == 0 {
				return nil
			}
			if found {
				valid = false
				return nil
			}
			found = true
			switch f.kind {
			case kind:
				raw = f.value
			case protowire.BytesType:
				var n int
				switch kind {
				case protowire.Fixed32Type:
					var v uint32
					v, n = protowire.ConsumeFixed32(f.data)
					raw = uint64(v)
				case protowire.Fixed64Type:
					raw, n = protowire.ConsumeFixed64(f.data)
				default:
					raw, n = protowire.ConsumeVarint(f.data)
				}
				valid = n == len(f.data)
			default:
				valid = false
			}
			return nil
		})
		if err != nil || !valid {
			return 0, false
		}
		if !found {
			// TensorFlow zero-fills an empty float_val.
			return 0, dtype == 1 && !otherValues
		}
	}
	switch dtype {
	case 1:
		return float64(math.Float32frombits(uint32(raw))), true
	case 2:
		return math.Float64frombits(raw), true
	case 3:
		return float64(int32(raw)), true
	case 4:
		return float64(uint8(raw)), true
	case 5:
		return float64(int16(raw)), true
	case 6:
		return float64(int8(raw)), true
	case 9:
		return float64(int64(raw)), true
	case 10:
		return float64(raw), raw <= 1
	case 14:
		return float64(math.Float32frombits(uint32(uint16(raw)) << 16)), true
	case 17:
		return float64(uint16(raw)), true
	case 19:
		exponent := int(raw>>10) & 31
		fraction := int(raw) & 1023
		if exponent == 31 {
			return 0, false
		}
		value := math.Ldexp(float64(fraction), -24)
		if exponent != 0 {
			value = math.Ldexp(float64(1024+fraction), exponent-25)
		}
		if raw&0x8000 != 0 {
			value = -value
		}
		return value, true
	case 22:
		return float64(uint32(raw)), true
	default: // DT_UINT64
		return float64(raw), true
	}
}
