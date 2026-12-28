package parquet

import (
	"fmt"
	"math"
)

// Thrift's compact protocol, as far as Parquet's metadata needs it read.

const (
	thriftStop   = 0
	thriftTrue   = 1
	thriftFalse  = 2
	thriftByte   = 3
	thriftI16    = 4
	thriftI32    = 5
	thriftI64    = 6
	thriftDouble = 7
	thriftBinary = 8
	thriftList   = 9
	thriftSet    = 10
	thriftMap    = 11
	thriftStruct = 12
	thriftUUID   = 13
)

// maxThriftDepth bounds how deep structures nest. Parquet's own go a handful of levels.
const maxThriftDepth = 32

type thriftReader struct {
	data     []byte
	position int
	depth    int
}

func (r *thriftReader) remaining() int {
	return len(r.data) - r.position
}

func (r *thriftReader) take(count int) ([]byte, error) {
	if count < 0 || count > r.remaining() {
		return nil, fmt.Errorf("%w: the metadata is cut short", ErrMalformed)
	}
	taken := r.data[r.position : r.position+count]
	r.position += count
	return taken, nil
}

func (r *thriftReader) varint() (uint64, error) {
	var value uint64
	for shift := uint(0); shift < 64; shift += 7 {
		if r.remaining() == 0 {
			return 0, fmt.Errorf("%w: the metadata is cut short", ErrMalformed)
		}
		current := r.data[r.position]
		r.position++
		if shift == 63 && current > 1 {
			// The tenth byte has room for one bit more.
			break
		}
		value |= uint64(current&0x7f) << shift
		if current&0x80 == 0 {
			return value, nil
		}
	}
	return 0, fmt.Errorf("%w: a number of more than 64 bits", ErrMalformed)
}

func (r *thriftReader) zigzag() (int64, error) {
	value, err := r.varint()
	if err != nil {
		return 0, err
	}
	return int64(value>>1) ^ -int64(value&1), nil
}

// readStruct walks a structure's fields. field reads the value of a field it knows and says so; any other is skipped.
func (r *thriftReader) readStruct(field func(id int16, kind byte) (bool, error)) error {
	if r.depth >= maxThriftDepth {
		return fmt.Errorf("%w: metadata nested more than %d deep", ErrMalformed, maxThriftDepth)
	}
	r.depth++
	defer func() { r.depth-- }()

	var last int16
	for {
		header, err := r.take(1)
		if err != nil {
			return err
		}
		kind := header[0] & 0x0f
		if header[0] == thriftStop {
			return nil
		}

		if int(last)+int(header[0]>>4) > math.MaxInt16 {
			return fmt.Errorf("%w: a field numbered past %d", ErrMalformed, math.MaxInt16)
		}
		id := last + int16(header[0]>>4)
		if header[0]>>4 == 0 {
			value, err := r.zigzag()
			if err != nil {
				return err
			}
			if value < math.MinInt16 || value > math.MaxInt16 {
				return fmt.Errorf("%w: a field numbered %d", ErrMalformed, value)
			}
			id = int16(value)
		}
		last = id

		handled := false
		if field != nil {
			if handled, err = field(id, kind); err != nil {
				return err
			}
		}
		if !handled {
			if err := r.skip(kind, false); err != nil {
				return err
			}
		}
	}
}

// skip passes over a value. A boolean is in its field's header, but takes a byte as an element of a list.
func (r *thriftReader) skip(kind byte, element bool) error {
	if kind == thriftList || kind == thriftSet || kind == thriftMap {
		// Lists within lists nest as structures do, a byte a level.
		if r.depth >= maxThriftDepth {
			return fmt.Errorf("%w: metadata nested more than %d deep", ErrMalformed, maxThriftDepth)
		}
		r.depth++
		defer func() { r.depth-- }()
	}

	switch kind {
	case thriftTrue, thriftFalse:
		if element {
			_, err := r.take(1)
			return err
		}
		return nil
	case thriftByte:
		_, err := r.take(1)
		return err
	case thriftI16, thriftI32, thriftI64:
		_, err := r.varint()
		return err
	case thriftDouble:
		_, err := r.take(8)
		return err
	case thriftUUID:
		_, err := r.take(16)
		return err
	case thriftBinary:
		_, err := r.binary(kind)
		return err
	case thriftList, thriftSet:
		inner, count, err := r.list(kind)
		if err != nil {
			return err
		}
		for range count {
			if err := r.skip(inner, true); err != nil {
				return err
			}
		}
		return nil
	case thriftMap:
		count, err := r.varint()
		if err != nil {
			return err
		}
		if count == 0 {
			return nil
		}
		kinds, err := r.take(1)
		if err != nil {
			return err
		}
		if count > uint64(r.remaining()) { //nolint:gosec // What remains is not negative.
			return fmt.Errorf("%w: a map of %d entries in %d bytes", ErrMalformed, count, r.remaining())
		}
		for range count {
			if err := r.skip(kinds[0]>>4, true); err != nil {
				return err
			}
			if err := r.skip(kinds[0]&0x0f, true); err != nil {
				return err
			}
		}
		return nil
	case thriftStruct:
		return r.readStruct(nil)
	default:
		return fmt.Errorf("%w: a value of kind %d", ErrMalformed, kind)
	}
}

func (r *thriftReader) integer(kind byte) (int64, error) {
	switch kind {
	case thriftByte:
		taken, err := r.take(1)
		if err != nil {
			return 0, err
		}
		return int64(int8(taken[0])), nil //nolint:gosec // A byte is signed in Thrift.
	case thriftI16, thriftI32, thriftI64:
		return r.zigzag()
	default:
		return 0, fmt.Errorf("%w: a value of kind %d where a number belongs", ErrMalformed, kind)
	}
}

func (r *thriftReader) int32(kind byte) (int32, error) {
	value, err := r.integer(kind)
	if err != nil {
		return 0, err
	}
	if value < math.MinInt32 || value > math.MaxInt32 {
		return 0, fmt.Errorf("%w: %d where 32 bits belong", ErrMalformed, value)
	}
	return int32(value), nil
}

func (r *thriftReader) boolean(kind byte) (bool, error) {
	switch kind {
	case thriftTrue:
		return true, nil
	case thriftFalse:
		return false, nil
	default:
		return false, fmt.Errorf("%w: a value of kind %d where a boolean belongs", ErrMalformed, kind)
	}
}

func (r *thriftReader) binary(kind byte) ([]byte, error) {
	if kind != thriftBinary {
		return nil, fmt.Errorf("%w: a value of kind %d where a string belongs", ErrMalformed, kind)
	}
	length, err := r.varint()
	if err != nil {
		return nil, err
	}
	if length > uint64(r.remaining()) { //nolint:gosec // What remains is not negative.
		return nil, fmt.Errorf("%w: a string of %d bytes in %d", ErrMalformed, length, r.remaining())
	}
	return r.take(int(length)) //nolint:gosec // No more than remains, which is an int.
}

func (r *thriftReader) text(kind byte) (string, error) {
	value, err := r.binary(kind)
	return string(value), err
}

// list reads a list's header. No element takes less than a byte, so a count beyond what is left is refused before anything is made for it.
func (r *thriftReader) list(kind byte) (byte, int, error) {
	if kind != thriftList && kind != thriftSet {
		return 0, 0, fmt.Errorf("%w: a value of kind %d where a list belongs", ErrMalformed, kind)
	}
	header, err := r.take(1)
	if err != nil {
		return 0, 0, err
	}
	count := uint64(header[0] >> 4)
	if count == 15 {
		if count, err = r.varint(); err != nil {
			return 0, 0, err
		}
	}
	if count > uint64(r.remaining()) { //nolint:gosec // What remains is not negative.
		return 0, 0, fmt.Errorf("%w: a list of %d elements in %d bytes", ErrMalformed, count, r.remaining())
	}
	return header[0] & 0x0f, int(count), nil
}

// structs reads a list of structures, one call of each per element. None of them is written in fewer bytes than the given minimum, so a list that says it has more of them than its bytes allow is refused before anything is made of it: what is kept of a structure is many times what it may take of the file.
func (r *thriftReader) structs(kind byte, minimum int, each func() error) error {
	inner, count, err := r.list(kind)
	if err != nil {
		return err
	}
	if count > r.remaining()/minimum {
		return fmt.Errorf("%w: a list of %d structures in %d bytes", ErrMalformed, count, r.remaining())
	}
	if count != 0 && inner != thriftStruct {
		return fmt.Errorf("%w: a list of kind %d where structures belong", ErrMalformed, inner)
	}
	for range count {
		if err := each(); err != nil {
			return err
		}
	}
	return nil
}
