package parquet

import (
	"fmt"
)

// decodeHybrid reads count numbers of the given width from runs that are either one value repeated or values packed bit by bit, the encoding of levels and of indexes into a dictionary. They are appended to destination.
//
// A run may tell of more values than are asked for: the last packed run is padded to a multiple of eight.
func decodeHybrid(destination []uint32, data []byte, width int, count int) ([]uint32, error) {
	if width < 0 || width > 32 {
		return nil, fmt.Errorf("%w: numbers of %d bits", ErrMalformed, width)
	}

	if width == 0 {
		// Nothing is written of numbers that can only be zero.
		for range count {
			destination = append(destination, 0)
		}
		return destination, nil
	}

	position := 0
	remaining := count
	mask := uint64(1)<<width - 1

	for remaining > 0 {
		var header uint64
		for shift := uint(0); ; shift += 7 {
			if position >= len(data) || shift > 63 {
				return nil, fmt.Errorf("%w: %d values short in a run of levels or indexes", ErrMalformed, remaining)
			}
			current := data[position]
			position++
			if shift == 63 && current > 1 {
				return nil, fmt.Errorf("%w: a run of more than 64 bits of length", ErrMalformed)
			}
			header |= uint64(current&0x7f) << shift
			if current&0x80 == 0 {
				break
			}
		}

		if header&1 == 0 {
			size := (width + 7) / 8
			if len(data)-position < size {
				return nil, fmt.Errorf("%w: a repeated value is cut short", ErrMalformed)
			}
			var value uint64
			for index := range size {
				value |= uint64(data[position+index]) << (8 * index)
			}
			position += size
			if value > mask {
				return nil, fmt.Errorf("%w: %d in %d bits", ErrMalformed, value, width)
			}

			take := remaining
			if run := header >> 1; run < uint64(take) {
				take = int(run)
			}
			for range take {
				destination = append(destination, uint32(value))
			}
			remaining -= take
			continue
		}

		// Groups of eight values. What a writer cut off the last group's padding is not missed.
		take := remaining
		if packed := header >> 1; packed < (uint64(take)+7)/8 { //nolint:gosec // What remains is not negative.
			take = int(packed) * 8 //nolint:gosec // Less than what remains, which is an int.
		}
		// In 64 bits: the bits of many wide values are more than an int of 32 holds.
		if size := (uint64(take)*uint64(width) + 7) / 8; uint64(len(data)-position) < size { //nolint:gosec // None of them is negative.
			return nil, fmt.Errorf("%w: packed values are cut short", ErrMalformed)
		}

		var buffer uint64
		var bits int
		source := data[position:]
		read := 0
		for range take {
			for bits < width {
				buffer |= uint64(source[read]) << bits
				read++
				bits += 8
			}
			destination = append(destination, uint32(buffer&mask)) //nolint:gosec // The mask is of 32 bits at most.
			buffer >>= width
			bits -= width
		}
		remaining -= take

		// The run is as long as it says, whatever was taken of it.
		left := uint64(len(data) - position) //nolint:gosec // The position is within the data.
		if packed := header >> 1; packed > left || packed*uint64(width) > left {
			position = len(data)
		} else {
			position += int(packed) * width
		}
	}

	return destination, nil
}
