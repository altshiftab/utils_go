// Package snappy decodes the Snappy block format: what Parquet, LevelDB and others store a compressed block as. It does not read the framing format (the `.sz` stream with its chunk headers and checksums), and it does not compress.
//
// The format is small enough to be written here rather than taken as a dependency: a length, then literals and copies of what was already written.
package snappy

import (
	"fmt"
	"math"

	altshiftErrors "github.com/altshiftab/utils_go/pkg/errors"
)

// ErrMalformed is a parse error in the terms the rest of the module goes by.
var (
	ErrMalformed = fmt.Errorf("malformed data: %w", altshiftErrors.ErrParseError)
)

// maxExpansion is more than a block can grow by: its densest element is a copy of 64 bytes told in three.
const maxExpansion = 22

const (
	tagLiteral = 0
	tagCopy1   = 1
	tagCopy2   = 2
	tagCopy4   = 3
)

// DecodedLength tells how long a block is once decoded, as the block itself says.
func DecodedLength(source []byte) (int, error) {
	length, _, err := decodedLength(source)
	return length, err
}

func decodedLength(source []byte) (int, int, error) {
	var value uint64
	for index := 0; index < len(source) && index < 5; index++ {
		value |= uint64(source[index]&0x7f) << (7 * index)
		if source[index]&0x80 != 0 {
			continue
		}
		if value > math.MaxUint32 || value > math.MaxInt {
			return 0, 0, fmt.Errorf("%w: a length of %d", ErrMalformed, value)
		}
		return int(value), index + 1, nil
	}
	return 0, 0, fmt.Errorf("%w: no length", ErrMalformed)
}

// Decode decodes a block. The result is written to destination where it has the capacity, and to a new slice otherwise.
//
// A block that claims a length it cannot reach is refused before anything is allocated for it.
func Decode(destination, source []byte) ([]byte, error) {
	length, read, err := decodedLength(source)
	if err != nil {
		return nil, err
	}

	body := source[read:]
	if length/maxExpansion > len(body) {
		return nil, fmt.Errorf("%w: %d bytes cannot decode to %d", ErrMalformed, len(body), length)
	}

	if destination == nil || cap(destination) < length {
		destination = make([]byte, length)
	}
	destination = destination[:length]

	written := 0
	position := 0
	for position < len(body) {
		tag := body[position]
		position++

		var count, offset int
		switch tag & 3 {
		case tagLiteral:
			count = int(tag >> 2)
			if count >= 60 {
				extra := count - 59
				if len(body)-position < extra {
					return nil, fmt.Errorf("%w: a literal's length is cut short", ErrMalformed)
				}
				value := uint32(0)
				for index := range extra {
					value |= uint32(body[position+index]) << (8 * index)
				}
				position += extra
				if uint64(value) >= uint64(length) { //nolint:gosec // A length is not negative.
					return nil, fmt.Errorf("%w: a literal longer than the block", ErrMalformed)
				}
				count = int(value)
			}
			count++
			if count > len(body)-position || count > length-written {
				return nil, fmt.Errorf("%w: a literal of %d bytes does not fit", ErrMalformed, count)
			}
			copy(destination[written:], body[position:position+count])
			position += count
			written += count
			continue
		case tagCopy1:
			if len(body)-position < 1 {
				return nil, fmt.Errorf("%w: a copy is cut short", ErrMalformed)
			}
			count = 4 + int(tag>>2&7)
			offset = int(tag>>5)<<8 | int(body[position])
			position++
		case tagCopy2:
			if len(body)-position < 2 {
				return nil, fmt.Errorf("%w: a copy is cut short", ErrMalformed)
			}
			count = 1 + int(tag>>2)
			offset = int(body[position]) | int(body[position+1])<<8
			position += 2
		case tagCopy4:
			if len(body)-position < 4 {
				return nil, fmt.Errorf("%w: a copy is cut short", ErrMalformed)
			}
			count = 1 + int(tag>>2)
			wide := uint32(body[position]) | uint32(body[position+1])<<8 | uint32(body[position+2])<<16 | uint32(body[position+3])<<24
			position += 4
			if uint64(wide) > uint64(written) {
				return nil, fmt.Errorf("%w: a copy from before the block", ErrMalformed)
			}
			offset = int(wide)
		}

		if offset == 0 || offset > written {
			return nil, fmt.Errorf("%w: a copy from %d back with %d written", ErrMalformed, offset, written)
		}
		if count > length-written {
			return nil, fmt.Errorf("%w: a copy of %d bytes does not fit", ErrMalformed, count)
		}

		if offset >= count {
			copy(destination[written:written+count], destination[written-offset:])
		} else {
			// The copy reads what it writes: a run.
			for index := range count {
				destination[written+index] = destination[written-offset+index]
			}
		}
		written += count
	}

	if written != length {
		return nil, fmt.Errorf("%w: %d bytes where the block says %d", ErrMalformed, written, length)
	}

	return destination, nil
}
